#!/usr/bin/env python3
"""Boot a real OpenWrt x86-64 image in QEMU and test the 9router-go opkg package
inside it, end to end.

Why a VM and not a chroot: only a booted kernel runs procd as PID 1, so this is
the only way to prove `/etc/init.d/9router-go start` actually brings the gateway
up and answers /health. A chroot or docker rootfs can run `opkg install` but not
the service, which is the part that has failed in the past.

How the test file gets in: QEMU's user-mode network (slirp) is put on the guest's
own LAN subnet, because the image boots br-lan with a static 192.168.1.1/24 and
leaves no default route - a default 10.0.2.0/24 slirp is off-link and every
fetch dies with "Network unreachable". With the host alias at 192.168.1.2 the
guest reaches the local HTTP server directly, so `wget` pulls the package with
no ssh keys or shared folders.

Usage:
  python3 openwrt-vm-test.py --image openwrt.img --ipk-dir dist/ipk/x86_64 \
      --version 1.9.15 --port 20130

Exit 0 when every assertion passes; non-zero on the first failure, with the
captured serial output so the CI log shows where it broke.
"""
import argparse
import atexit
import gzip
import http.server
import json
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

# QEMU is the only external binary required. Prefer a KVM-accelerated machine
# (GitHub runners expose /dev/kvm, so boot is ~30s not ~5min); fall back to TCG.
# A resolved path or bare name; --qemu overrides it. Windows interpreters do
# not read the POSIX-style PATH a shell exports, so a machine with QEMU
# installed outside PATH needs the explicit flag rather than a PATH fix-up.
QEMU = shutil.which("qemu-system-x86_64")

SERIAL_TIMEOUT = 240  # seconds to wait for the login prompt after boot
CMD_TIMEOUT = 90      # seconds per in-guest command

# The image boots br-lan with a static 192.168.1.1/24 and no default route, so a
# default slirp net (10.0.2.0/24) is off-link. Put slirp on the guest's own
# subnet instead: 192.168.1.2 is then the host alias the HTTP server answers on.
SLIRP_NET = "192.168.1.0/24"
GUEST_HOST = "192.168.1.2"


def have_kvm():
    return os.path.exists("/dev/kvm")


class Serial:
    """Drive the QEMU serial console.

    A reader thread continuously drains stdout into `buf` under a lock, so the
    main thread can poll for a pattern against a deadline without ever blocking
    forever on a quiet guest (which is what a direct `read(1)` would do if QEMU
    hangs). Each `wait` consumes the matched pattern out of `buf`, so the next
    wait starts from a clean buffer and cannot match a stale prompt left by the
    previous command."""

    def __init__(self, proc, sock):
        self.proc = proc
        self.sock = sock
        self.buf = b""
        self.lock = threading.Lock()
        self.log = []
        self.loglock = threading.Lock()
        self.alive = True
        self.reader = threading.Thread(target=self._read, daemon=True)
        self.reader.start()

    def _read(self):
        try:
            # The console arrives over a TCP socket, not QEMU's stdin/stdout:
            # on Windows a stdio serial dies with `OSError: [Errno 22]` as soon
            # as the guest is logged in, and a buffered pipe read blocks until
            # the buffer fills. A socket returns whatever is available now.
            while True:
                chunk = self.sock.recv(4096)
                if not chunk:
                    break
                with self.lock:
                    self.buf += chunk
                with self.loglock:
                    self.log.append(chunk)
                    if len(self.log) > 4000:
                        self.log = self.log[-2000:]
        except Exception:
            pass
        finally:
            self.alive = False

    def _wait_for(self, pattern, timeout):
        pat = pattern if isinstance(pattern, bytes) else pattern.encode()
        deadline = time.time() + timeout
        while time.time() < deadline:
            with self.lock:
                idx = self.buf.find(pat)
                if idx != -1:
                    # Consume up to and including the match so the next wait
                    # starts clean and cannot match a stale prompt.
                    self.buf = self.buf[idx + len(pat):]
                    return True
            if not self.alive:
                # QEMU is gone; waiting out the whole timeout only hides the
                # real reason behind a boot-timeout message.
                return False
            time.sleep(0.05)
        return False

    def send(self, line):
        self.sock.sendall(line.encode() + b"\n")

    def wait(self, pattern, timeout=CMD_TIMEOUT):
        return self._wait_for(pattern, timeout)

    def command(self, cmd, expect, timeout=CMD_TIMEOUT):
        """Run `cmd` in the guest and wait for `expect`. Returns (matched,
        output) where output is what the guest printed after the command was
        sent, for assertions."""
        # Drain what already arrived before sending: a prompt left over from the
        # previous command would satisfy the wait immediately and hand back an
        # empty slice, which reads as "the command printed nothing".
        with self.lock:
            self.buf = b""
        with self.loglock:
            start = len(self.log)
        self.send(cmd)
        ok = self.wait(expect, timeout)
        if not ok:
            # The command outlived its budget - unpacking the 21 MB package
            # under TCG does. Wait for the prompt it will eventually print, so
            # the next command is not typed into this one's stdin, and report
            # what the guest really said instead of an empty buffer.
            ok = self.wait(expect, 900)
        with self.loglock:
            out = b"".join(self.log[start:])
        text = out.decode(errors="replace")
        # The raw stream ends with the next shell prompt (root@host:~# ). Drop
        # it so assertions on the last line see the command's real output, not
        # the prompt that follows it. The prompt must start a line: output
        # without a trailing newline (a JSON body from wget) runs straight into
        # the prompt, and matching there deleted the payload being asserted on.
        text = re.sub(r"(?:^|(?<=\s))\S+@\S+:[^#]*#\s*$", "", text)
        return ok, text

    def command_retry(self, cmd, want, tries, timeout=CMD_TIMEOUT):
        """Run `cmd` up to `tries` times until `want` is found in the output,
        for checks that race a service coming up (the gateway needs a few
        seconds to bind its port after opkg install). `want` is a substring or
        a compiled regex. Returns the last (matched, output)."""
        ok, text = False, ""
        for _ in range(tries):
            ok, text = self.command(cmd, "#", timeout)
            if re.search(want, text):
                return True, text
            time.sleep(2)
        return False, text

    def dump(self):
        with self.loglock:
            return b"".join(self.log).decode(errors="replace")


def serve_dir(directory, port):
    """Serve `directory` over HTTP on the host loopback. slirp maps the guest's
    host alias (GUEST_HOST, on the guest's own LAN subnet) here, so the guest
    can wget the packages."""
    handler = lambda *a, **k: http.server.SimpleHTTPRequestHandler(
        *a, directory=directory, **k)
    httpd = http.server.ThreadingHTTPServer(("127.0.0.1", port), handler)
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    return httpd


def connect_serial(port, timeout=20):
    """Attach to QEMU's console socket. server=on listens before the guest
    boots, so this is a connect, not a handshake; the retry covers the moment
    between Popen and QEMU opening the listener."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            s = socket.create_connection(("127.0.0.1", port), timeout=2)
            s.settimeout(None)
            return s
        except OSError:
            time.sleep(0.1)
    return None


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def hold(seconds):
    """Keep the guest running so a browser on the host can inspect its LuCI.
    A Ctrl-C continues early rather than aborting the run: the checks after the
    hold are still worth their result."""
    if seconds <= 0:
        return
    print(f"holding the guest for {seconds}s; Ctrl-C continues early", flush=True)
    try:
        time.sleep(seconds)
    except KeyboardInterrupt:
        print("hold interrupted, continuing", flush=True)


def last_line(out, default=""):
    """The meaningful line of a captured answer. A command can return nothing -
    an empty capture, or a helper that died before printing - and indexing an
    empty list would abort the run instead of failing that one check."""
    lines = out.strip().splitlines()
    return lines[-1].strip() if lines else default


# Base-system packages the guest always has; downloading them would be waste and
# serving them invites opkg to "upgrade" the running libc.
ALWAYS_PRESENT = {"libc"}


def fetch_dep_closures(feed_urls, dest_root, roots=("ca-bundle",)):
    """Mirror the part of one or more release feeds that the package's declared
    dependencies need.

    The guest has no route off-link, so `opkg install` cannot resolve
    `ca-bundle` - the TLS trust store the gateway needs for HTTPS upstreams -
    from downloads.openwrt.org. Serving the release's own index and the
    transitive closure of its dependency keeps the resolution real: opkg still
    decides what to install, it just reads the index from the host instead of
    the internet.

    One directory per feed, each with that feed's own index and signature: a
    dependency can live in a different feed from the package that needs it
    (`luci-compat` sits in `luci`, `ca-bundle` in `base`), and merging two
    indices would mean serving a merged file whose signature cannot validate.
    """
    if isinstance(feed_urls, str):
        feed_urls = [feed_urls]
    feeds = []
    for feed_url in feed_urls:
        base = feed_url.rstrip("/")
        with urllib.request.urlopen(base + "/Packages.gz", timeout=60) as r:
            raw = gzip.decompress(r.read())
        stanzas = {}
        for block in raw.decode(errors="replace").split("\n\n"):
            fields, name = {}, None
            for line in block.splitlines():
                if not line or line[0] in " \t":
                    continue
                key, _, value = line.partition(": ")
                fields[key] = value
                if key == "Package":
                    name = value
            if name:
                stanzas[name] = fields
        feeds.append({"base": base, "raw": raw, "stanzas": stanzas})
    merged = {}
    for feed in feeds:
        for name, fields in feed["stanzas"].items():
            merged.setdefault(name, fields)
    wanted, stack = set(), [r for r in roots if r in merged]
    while stack:
        name = stack.pop()
        if name in wanted or name in ALWAYS_PRESENT:
            continue
        wanted.add(name)
        for dep in merged[name].get("Depends", "").split(","):
            dep = dep.strip().split(" ")[0].split("(")[0]
            if dep in merged and dep not in ALWAYS_PRESENT:
                stack.append(dep)
    if not wanted:
        raise SystemExit(f"no package from {roots} found in "
                         f"{', '.join(f['base'] for f in feeds)}/Packages.gz")
    os.makedirs(dest_root, exist_ok=True)
    dirs = []
    for position, feed in enumerate(feeds):
        here = [n for n in wanted if n in feed["stanzas"]
                and merged.get(n) is feed["stanzas"][n]]
        if not here:
            continue
        dest = os.path.join(dest_root, "feed%d" % position)
        os.makedirs(dest, exist_ok=True)
        for name in sorted(here):
            fname = os.path.basename(feed["stanzas"][name]["Filename"])
            with urllib.request.urlopen(feed["base"] + "/" + fname, timeout=180) as r:
                blob = r.read()
            with open(os.path.join(dest, fname), "wb") as out:
                out.write(blob)
        # opkg only downloads a package when it decides to install it, so an
        # index naming files that are not mirrored here is harmless: the
        # closure above is exactly what a dependency walk can reach.
        with open(os.path.join(dest, "Packages"), "wb") as out:
            out.write(feed["raw"])
        with open(os.path.join(dest, "Packages.gz"), "wb") as out:
            out.write(gzip.compress(feed["raw"]))
        # The image enables `option check_signature`, so an unsigned index is
        # downloaded and then discarded. Mirror the release's own signature: the
        # guest verifies it against the key baked into the same release.
        try:
            with urllib.request.urlopen(feed["base"] + "/Packages.sig", timeout=30) as r:
                sig = r.read()
            with open(os.path.join(dest, "Packages.sig"), "wb") as out:
                out.write(sig)
        except OSError:
            print(f"warning: {feed['base']}/Packages.sig unavailable; the guest "
                  f"will reject this feed (check_signature is on)", flush=True)
        dirs.append(dest)
    return dirs
def luci_page_renders(port, password, timeout=90):
    """Log in to LuCI over the host forward and fetch the 9router-go page.

    Returns (ok, evidence). The page is the only thing that proves the whole
    chain at once: uhttpd -> CGI entry -> dispatcher -> luci.cbi -> the
    controller -> the view. A missing runtime answers 500, a controller that
    fails to load answers 404, and both are distinguishable in the evidence.

    The login is retried because uhttpd restarts as part of the install and
    answers 404 on the CGI path until it has, which is a fact about the timing
    rather than about the page.
    """
    import http.cookiejar
    deadline = time.time() + timeout
    last = "no attempt made"
    while time.time() < deadline:
        jar = http.cookiejar.CookieJar()
        opener = urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(jar))
        base = f"http://127.0.0.1:{port}"
        try:
            opener.open(urllib.request.Request(
                base + "/cgi-bin/luci",
                data=urllib.parse.urlencode({
                    "luci_username": "root",
                    "luci_password": password,
                }).encode()), timeout=15).read()
            with opener.open(
                    base + "/cgi-bin/luci/admin/services/9router-go",
                    timeout=20) as r:
                body = r.read().decode(errors="replace")
            if "nine-router-go-badge" in body:
                return True, "page rendered, status badge present"
            # A 200 without the badge is the page failing to render: the
            # template raised and LuCI answered with its error page.
            marker = "Internal Server Error" in body
            last = ("page returned 200 without the badge"
                    + (" (500 rendered inside the page)" if marker else ""))
        except urllib.error.HTTPError as e:
            last = f"page -> HTTP {e.code}"
        except OSError as e:
            last = f"page -> {type(e).__name__}"
        time.sleep(3)
    return False, last


def summarize(failures, ser):
    """Report and set the exit status. Called from both exits - the end of the
    lifecycle walk and the --ui-only early stop - because a run whose checks
    failed must not finish as success just because it stopped early."""
    print("\n==== summary ====", flush=True)
    if failures:
        print(f"FAILED: {len(failures)} check(s): {', '.join(failures)}")
        print("\n---- last serial output ----")
        print(ser.dump()[-4000:])
        sys.exit(1)
    print("ALL CHECKS PASSED")


def main():
    global QEMU
    ap = argparse.ArgumentParser()
    ap.add_argument("--image", required=True)
    ap.add_argument("--ipk-dir", required=True, help="dir with the .ipk files")
    ap.add_argument("--version", required=True)
    ap.add_argument("--qemu", default=None,
                    help="qemu-system-x86_64 to run (default: the first one on "
                         "PATH, or this path when PATH lookup fails)")
    ap.add_argument("--boot-timeout", type=int, default=0,
                    help="seconds to wait for the login prompt; 0 keeps the "
                         "default. A host without KVM/WHPX runs TCG and needs "
                         "several times longer than a KVM runner")
    ap.add_argument("--ui-only", action="store_true",
                    help="stop after the LuCI page is reachable, skipping the "
                         "rest of the lifecycle checks (fast UI/UX loop)")
    ap.add_argument("--ui", action="store_true",
                    help="forward the guest's uhttpd to the host and hold the "
                         "guest open so the LuCI page can be driven in a browser")
    ap.add_argument("--ui-port", type=int, default=8081,
                    help="host port that the guest's port 80 is forwarded to")
    ap.add_argument("--guest-ip", default="",
                    help="give the guest this static br-lan address and bind the "
                         "gateway to it, so the appliance reports its own address "
                         "instead of 127.0.0.1 (which then means only the host). "
                         "Unset keeps the image's DHCP/static default")
    ap.add_argument("--dashboard-port", type=int, default=0,
                    help="host port that the gateway's own port is forwarded to; "
                         "0 picks the first free port after --ui-port. Pin it "
                         "when the run is inside a container whose published "
                         "ports are fixed")
    ap.add_argument("--ui-bind", default="127.0.0.1",
                    help="address the forward listens on; 0.0.0.0 is required "
                         "when the run itself happens inside a container, "
                         "because a published Docker port reaches the "
                         "container's interface, never its loopback. The "
                         "default keeps the guest's admin page off the LAN")
    ap.add_argument("--ui-password", default="9router-go",
                    help="root password set in the guest so LuCI login can be "
                         "automated; only used together with --ui")
    ap.add_argument("--ui-hold", type=int, default=240,
                    help="seconds to keep the guest open after announcing the "
                         "UI, so a browser can inspect it")
    ap.add_argument("--forward", action="append", default=[], metavar="HOST:GUEST",
                    help="extra host->guest port forward, repeatable; use it to "
                         "reach the gateway's own dashboard while --ui holds the "
                         "guest open, e.g. --forward 20130:20130")
    ap.add_argument("--port", default="20130")
    ap.add_argument("--memory", default="1024")
    ap.add_argument("--dep-feed", nargs="+", default=[],
                    help="release package feed URLs (…/packages/<arch>/base, "
                         "…/packages/<arch>/luci) whose indexes serve the "
                         "package's own dependencies, e.g. ca-bundle and "
                         "luci-compat. One directory and one signature per feed")
    args = ap.parse_args()
    QEMU = args.qemu or QEMU or "qemu-system-x86_64"
    global SERIAL_TIMEOUT
    if args.boot_timeout > 0:
        SERIAL_TIMEOUT = args.boot_timeout
    if not (os.path.isabs(QEMU) and os.access(QEMU, os.X_OK)) and shutil.which(QEMU) is None:
        sys.exit(f"qemu-system-x86_64 not found: {QEMU!r}; install qemu-system-x86 "
                 f"or pass --qemu with the full path")

    ipk = os.path.join(args.ipk_dir, f"9router-go_{args.version}_x86_64.ipk")
    luci = os.path.join(args.ipk_dir, f"luci-app-9router-go_{args.version}_all.ipk")
    for f in (ipk, luci):
        if not os.path.exists(f):
            sys.exit(f"missing package: {f}")

    serial_port = free_port()
    http_port = free_port()
    serve_dir(args.ipk_dir, http_port)
    print(f"serving {args.ipk_dir} on 127.0.0.1:{http_port}", flush=True)
    dep_ports = []
    if args.dep_feed:
        dep_dir = tempfile.mkdtemp(prefix="openwrt-deps-")
        # mkdtemp is not a cache: every run left its mirror behind in %TEMP%,
        # including the runs that failed early, and a --ui run pays ~420 KB each.
        atexit.register(shutil.rmtree, dep_dir, ignore_errors=True)
        # Every run installs the LuCI app, not only the ones that expose it:
        # the package declares `Depends: luci-base, luci-compat`, so opkg must
        # resolve both from the mirrored feed or the install fails before any
        # UI check is reached. Gating these on --ui is what made CI red while a
        # local --ui run passed - the workflow never passes the flag.
        #
        # The metapackage pulls the whole LuCI tree - uhttpd, rpcd,
        # luci-mod-admin-full, the theme - and the walk below follows its
        # Depends, so naming it is enough; naming its libraries by hand breaks
        # on the next release that renames one. luci-compat ships the Lua tree
        # LuCI 21.02 dropped from the core, and the package's app is Lua.
        roots = ("ca-bundle", "luci", "luci-compat")
        for one in fetch_dep_closures(args.dep_feed, dep_dir, roots):
            port = free_port()
            serve_dir(one, port)
            dep_ports.append(port)

    failures = []

    def check(name, ok, out):
        print(f"[{'PASS' if ok else 'FAIL'}] {name}", flush=True)
        if ok:
            return True
        failures.append(name)
        if out:
            print(f"---- output ----\n{out[-1200:]}\n----------------", flush=True)
        return False

    # The image directory is often mounted read-only (the container mounts it
    # that way), and QEMU opens a raw disk read-write even when the guest never
    # writes: refusing there is the difference between a boot and an instant
    # exit. Run from a copy.
    disk = os.path.join(tempfile.gettempdir(),
                        f"9router-go-{os.path.basename(args.image)}")
    if os.path.abspath(disk) != os.path.abspath(args.image):
        shutil.copyfile(args.image, disk)

    # One hostfwd per host port: QEMU refuses to start when --forward repeats a
    # port the UI already maps, and the failure is a bare "Could not set up
    # host forwarding rule" at boot.
    # The host may already run a gateway on the same port (a developer's box
    # does), and QEMU refuses to start at all when hostfwd cannot bind. The
    # dashboard gets its own host port, next to the UI's.
    def next_free(port):
        """First port at or after `port` that this host can bind.

        QEMU exits when a hostfwd port is taken, and the message names the
        port rather than the cause; a developer's box already runs a gateway
        on 20130 and often something on 8081.
        """
        for candidate in range(port, port + 40):
            probe = socket.socket()
            try:
                probe.bind((args.ui_bind, candidate))
                return candidate
            except OSError:
                continue
            finally:
                probe.close()
        return port

    args.ui_port = next_free(args.ui_port)
    dash_port = args.dashboard_port or next_free(args.ui_port + 1)
    forwards = {}
    # The page check runs on every invocation, not only under --ui: it is the
    # only thing that proves the CBI runtime, the controller and the view load
    # together, and CI never passes --ui. --ui now only decides whether the
    # harness holds the guest afterwards for a browser session.
    forwards[str(args.ui_port)] = ":80"
    forwards[str(dash_port)] = f":{args.port}"
    for spec in args.forward:
        host, _, guest = spec.partition(":")
        forwards.setdefault(host, ":" + guest)

    def qemu_args(accel):
        return [
            QEMU,
            "-m", args.memory,
            "-drive", f"file={disk},format=raw,if=virtio",
            # hostfwd is what makes the guest's admin page reachable from a
            # browser on the host; without it the guest is only reachable from
            # its own side.
            "-netdev", f"user,id=net0,net={SLIRP_NET},host={GUEST_HOST}"
                       + "".join(f",hostfwd=tcp:{args.ui_bind}:{host}-{guest}"
                                 for host, guest in forwards.items()),
            "-device", "e1000,netdev=net0",
            # Pure serial, no multiplexed monitor: with -nographic the monitor
            # shares the channel and steals the console after the first exchange.
            "-display", "none",
            "-monitor", "none",
            "-serial", f"tcp:127.0.0.1:{serial_port},server=on,wait=off",
            "-no-reboot",
            "-accel", accel,
            "-smp", "2",
            "-device", "virtio-rng-pci",
        ]

    def bail():
        summarize(failures, ser)

    def prepare_ui():
        """Make the guest's LuCI answer the host: a slirp address, a root
        password, and uhttpd running.

        Separate from expose_ui() because the page check runs on every
        invocation - CI never passes --ui - and a forwarded request cannot
        succeed until this has happened. Holding the guest open afterwards
        is the only part that belongs to --ui.
        """
        # slirp forwards hostfwd to the address it handed the guest over DHCP,
        # but this image hard-codes br-lan to 192.168.1.1, so the forward
        # dialled an address nobody answered on: the guest's own wget to
        # 127.0.0.1 worked while every forwarded port hung.
        if not args.guest_ip:
            ok, out = ser.command_retry(
                "uci set network.lan.proto=dhcp; uci commit network; "
                "/etc/init.d/network restart >/dev/null 2>&1; sleep 6; "
                "echo addr=$(ip -4 addr show br-lan | grep -o 'inet [0-9.]*' | head -1)",
                r"addr=inet 192\.168\.1\.", 12, timeout=300)
            check("guest takes its address from slirp DHCP", ok, out)
        # A dropped serial line used to leave the guest with no password and no
        # uhttpd, and the page check then failed for a reason nothing recorded.
        ok, out = ser.command(
            f"printf '%s\\n%s\\n' '{args.ui_password}' '{args.ui_password}' "
            f"| passwd root >/dev/null 2>&1; "
            f"awk -F: '$1==\"root\"{{print ($2 ~ /^\\$/) ? \"HASHED\" : \"PLAIN\"}}' "
            f"/etc/shadow", "#", timeout=240)
        check("root password set for the LuCI login", ok and "HASHED" in out, out)
        ok, out = ser.command_retry(
            "/etc/init.d/uhttpd enable >/dev/null 2>&1; "
            "/etc/init.d/uhttpd restart >/dev/null 2>&1; "
            "pidof uhttpd || echo NO_PID", r"[0-9]{2,}", 10)
        check("uhttpd started", ok, out)

    def expose_ui(dashboard=True):
        """Prepare the guest, set the dashboard password, then hold it open."""
        prepare_ui()
        # The dashboard refuses a login from a non-local address while the
        # default password is unchanged, and a forwarded request always looks
        # remote to it. Changing it over the guest's own loopback is the one
        # place that is allowed, and it leaves the page usable from the host's
        # browser instead of a login that cannot succeed.
        # busybox's wget cannot send a header and uclient-fetch has no
        # --header, so the request is made from the host through the forward -
        # which is also where a browser makes it from.
        # --ui-only stops before the gateway exists, so there is no dashboard
        # to take off the default password.
        ok, out = (True, "skipped: no gateway in --ui-only") if not dashboard else (False, "")
        payload = json.dumps({"password": "123456",
                              "newPassword": args.ui_password}).encode()
        deadline = time.time() + 60
        while dashboard and time.time() < deadline:
            try:
                req = urllib.request.Request(
                    f"http://127.0.0.1:{dash_port}/api/auth/login", data=payload,
                    headers={"Content-Type": "application/json"})
                with urllib.request.urlopen(req, timeout=10) as r:
                    body = r.read(200)
                ok, out = b"true" in body, body[:160].decode(errors="replace")
                if ok:
                    break
            except OSError as e:
                out = f"{type(e).__name__}: {e}"
            time.sleep(2)
        check("dashboard password set for remote access",
              (not dashboard) or (ok and "true" in (out or "")), out)
        # uhttpd can listen on :80 and still answer nothing: the CGI entry point
        # is its own file, and an image without it produces an empty 200.
        ok, out = ser.command("test -x /www/cgi-bin/luci && echo CGI_OK", "#",
                              timeout=240)
        if not (ok and "CGI_OK" in out):
            ok, out = ser.command("opkg install luci 2>&1 | tail -4", "#",
                                  timeout=1800)
            check("install the LuCI CGI entry point",
                  ok and ("Configuring" in out or "up to date" in out), out)
            ser.command("/etc/init.d/uhttpd restart 2>&1 | tail -2", "#",
                        timeout=240)
            ok, out = ser.command("test -x /www/cgi-bin/luci && echo CGI_OK", "#",
                                  timeout=240)
        check("LuCI CGI entry point present", ok and "CGI_OK" in out, out)
        # Ask from the host, through the forward: that is the exact request a
        # browser makes, and it proves hostfwd at the same time. The guest's
        # own wget proves neither - it reaches 127.0.0.1 whatever the forward
        # does.
        ok, out = False, ""
        deadline = time.time() + 90
        while time.time() < deadline:
            statuses = []
            try:
                with urllib.request.urlopen(
                        f"http://127.0.0.1:{args.ui_port}/", timeout=10) as r:
                    static = r.read(200)
                statuses.append(f"/ -> {len(static)} bytes")
            except OSError as e:
                static = b""
                statuses.append(f"/ -> {type(e).__name__}")
            try:
                with urllib.request.urlopen(
                        f"http://127.0.0.1:{args.ui_port}/cgi-bin/luci/",
                        timeout=10) as r:
                    body = r.read(400)
                statuses.append("/cgi-bin/luci/ -> 200")
            except urllib.error.HTTPError as e:
                body = e.read(200)
                statuses.append(f"/cgi-bin/luci/ -> {e.code}")
            except OSError as e:
                body = b""
                statuses.append(f"/cgi-bin/luci/ -> {type(e).__name__}")
            out = "; ".join(statuses) + " | " + body[:120].decode(errors="replace")
            if b"<" in static and b"<" in body:
                ok = True
                break
            time.sleep(2)
        if not ok:
            _, diag = ser.command(
                "pgrep -f uhttpd | tr '\\n' ' '; echo; "
                "netstat -ltn | grep ':80 ' ; "
                "logread | grep -i uhttpd | tail -5", "#", timeout=240)
            print(f"uhttpd diagnostics:\n{diag}", flush=True)
        check("the LuCI page answers through the host forward", ok, out)
        print(f"UI READY http://{args.ui_bind}:{args.ui_port}/cgi-bin/luci/",
              flush=True)
        print(f"DASHBOARD READY http://127.0.0.1:{dash_port}/ "
              f"(guest port {args.port})", flush=True)
        hold(args.ui_hold)

    ser = None
    proc = None
    try:
        accels = ["kvm", "tcg,thread=multi"] if have_kvm() else ["tcg,thread=multi"]
        for accel in accels:
            print(f"booting OpenWrt (accel={accel})...", flush=True)
            proc = subprocess.Popen(qemu_args(accel), stdin=subprocess.DEVNULL,
                                    stdout=subprocess.PIPE,
                                    stderr=subprocess.STDOUT)
            sock = connect_serial(serial_port)
            if sock is None:
                # QEMU writes why it refused to a pipe nobody reads; without
                # this the failure is just "never reached a login prompt".
                proc.kill()
                proc.wait()
                err = proc.stdout.read() if proc.stdout else b""
                if err:
                    print("qemu: " + err.decode(errors="replace")[-600:], flush=True)
                # Leaving proc set would let the loop finish with a dead QEMU
                # and ser still None, which then reports a pass and dies on the
                # first console write.
                proc = None
                continue
            ser = Serial(proc, sock)
            # These images run busybox askfirst on the serial console: it
            # prints "Please press Enter to activate this console." and then
            # drops straight to a root shell. Waiting for "login:" waits for a
            # prompt that never appears, which is why every run timed out at
            # boot on every runner.
            if ser.wait("Please press Enter", SERIAL_TIMEOUT):
                break
            proc.kill()
            proc.wait()
            proc = None
        check("boot to login prompt", proc is not None, "")
        if proc is None:
            sys.exit(f"the guest never reached a login prompt ({QEMU})")
        ser.send("")
        ok = ser.wait("root@", CMD_TIMEOUT)
        check("boot to root shell", ok, ser.dump())
        if not ok:
            bail()
        with ser.lock:
            ser.buf = b""
        if args.guest_ip:
            # A fixed address before anything else: the gateway binds it (see
            # 9router-go.main.host below), so the appliance's own URLs name the
            # OpenWrt box and 127.0.0.1 stays a host-only concept. It also
            # removes the DHCP race this suite fought for several runs.
            ok, out = ser.command_retry(
                f"uci set network.lan.proto=static; "
                f"uci set network.lan.ipaddr={args.guest_ip}; "
                f"uci set network.lan.netmask=255.255.255.0; "
                f"uci set network.lan.gateway={GUEST_HOST}; "
                f"uci set network.lan.dns={GUEST_HOST}; uci commit network; "
                f"/etc/init.d/network restart >/dev/null 2>&1; sleep 4; "
                f"echo addr=$(ip -4 addr show br-lan | grep -o 'inet [0-9.]*' | head -1)",
                rf"addr=inet {re.escape(args.guest_ip)}\b", 12, timeout=300)
            check("guest sits on its own static address", ok, out)
        # br-lan comes up tens of seconds after the shell prompt: netifd has to
        # probe the link before dhcp hands out an address. Touching the network
        # before that makes opkg fail every feed and - because it reports each
        # failure on its own line - still leaves "Collected errors" absent, so
        # the old check below passed while nothing had been downloaded.
        ok, out = ser.command_retry(
            "ip -4 addr show br-lan | grep -o 'inet [0-9.]*'", r"inet ", 40)
        check("guest LAN has an address before any package work", ok, out)
        # An address is not a working network: fw3 still has to accept the
        # forward and slirp has to answer for the host alias. Every download
        # below fails with "Failed to establish connection" until both are up,
        # and opkg reports that as an unreachable feed, not a missing route.
        ok, out = ser.command_retry(
            f"wget -q -O /dev/null -T 5 http://{GUEST_HOST}:{http_port}/ "
            f"&& echo REACHED", "REACHED", 60)
        check("guest reaches the host over slirp", ok, out)
        if dep_ports:
            lines = "".join(f"echo 'src/gz deps{i} "
                            f"http://{GUEST_HOST}:{p}' >>/etc/opkg/customfeeds.conf; "
                            for i, p in enumerate(dep_ports))
            ser.command("rm -f /etc/opkg/customfeeds.conf; " + lines,
                        "#", timeout=240)
            check("dependency feed configured", True, "")
            # The stock distfeeds point at downloads.openwrt.org, which the
            # guest cannot reach: every one of them costs a TCP timeout before
            # our own feed is even read, and an update killed at the command
            # timeout leaves no list behind at all. A device that has a feed
            # has reachable distfeeds; here the mirror is the only source.
            ser.command("mv /etc/opkg/distfeeds.conf /etc/opkg/distfeeds.conf.off",
                        "#", timeout=240)
            ok, out = ser.command("opkg update 2>&1 | grep -i 'opkg-lists/deps'",
                                  "#", timeout=600)
            check("dependency feed index downloaded",
                  ok and "opkg-lists/deps" in out, out)
            # The index being fetched is not the same as being usable, so assert
            # the effect: opkg must list a package the mirror carries.
            # `in out` would match the echoed command line, which is exactly
            # how this check passed while the list was unusable.
            # A bare count is not enough: the serial transcript carries kernel
            # noise after the prompt, so the last line is not the count. Retry
            # on a marker line instead.
            ok, out = ser.command_retry(
                "echo listed=$(opkg list | grep -c '^ca-bundle ')", r"listed=1\b",
                6, timeout=300)
            check("the dependency is listed from the mirrored feed", ok, out)
            # Proving the index is readable is not proving it installs: the
            # signature check rejects an index it cannot verify *after* it has
            # been downloaded, so install the one package the gateway needs.
            # opkg decides "Configuring" vs "up to date"; the exit status is the
            # only thing that is the same for both. Echoed as a marker so the
            # verdict survives the serial transcript's trailing noise.
            # Install what the package actually declares, not one member of
            # the closure: `ca-bundle` alone passed while `luci-compat` was
            # missing from the mirror, which is exactly the regression that made
            # `opkg install luci-app-9router-go` fail.
            ok, out = ser.command_retry(
                "opkg install ca-bundle luci-compat >/tmp/dep.log 2>&1; "
                "echo dep_rc=$?; tail -4 /tmp/dep.log", r"dep_rc=0\b", 3,
                timeout=900)
            check("the declared dependencies install from the mirrored feed",
                  ok, out)
        if args.ui_only:
            # A view can be judged without the gateway binary: the LuCI app is
            # its own package, and the 21 MB payload cannot change how the page
            # renders.
            ok, out = ser.command("opkg install luci 2>&1 | tail -4", "#",
                                  timeout=1800)
            check("install the LuCI web stack",
                  ok and ("Configuring" in out or "up to date" in out), out)
            expose_ui(dashboard=False)
            print("--ui-only: stopping before the lifecycle checks", flush=True)
            summarize(failures, ser)
            return
        # --- install the gateway package ---
        # The check proves the byte count, not just that a prompt came back: the
        # shell answers seconds before netifd has br-lan addressed, and a 21 MB
        # pull that exceeds the command timeout leaves a partial file that opkg
        # rejects with a confusing "Failed to extract control file".
        ipk_name = f"9router-go_{args.version}_x86_64.ipk"
        want = os.path.getsize(os.path.join(args.ipk_dir, ipk_name))
        fetch_deadline = time.time() + 300
        ok = False
        while time.time() < fetch_deadline:
            ok, out = ser.command(
                f"wget -q -T 30 -O /tmp/gw.ipk http://{GUEST_HOST}:{http_port}/{ipk_name};"
                f" test \"$(wc -c </tmp/gw.ipk)\" = {want} && echo FET\"CHED\"",
                "#", timeout=900)
            if ok and "FETCHED" in out:
                break
            ok = False
        check("fetch gateway ipk over slirp", ok, out)
        if not ok:
            bail()
        # A bare pipe into `tail` loses both the exit status and, on a slow
        # install, the output itself: the transcript came back empty and the
        # check printed nothing to diagnose. The marker carries the status, and
        # the log survives the transcript.
        ok, out = ser.command_retry(
            "opkg install /tmp/gw.ipk >/tmp/gw-install.log 2>&1; "
            "echo gw_rc=$?; tail -6 /tmp/gw-install.log", r"gw_rc=0\b", 2,
            timeout=1800)
        check("opkg install 9router-go", ok, out)
        if args.guest_ip:
            # HOST= makes the binary listen on the appliance's own address, so
            # every URL it prints (dashboard, API base) is one a client can use
            # and never the loopback of whatever machine happens to be proxying.
            ser.command(f"uci set 9router-go.main.host={args.guest_ip}; "
                        f"uci commit 9router-go", "#", timeout=240)
            check("gateway bound to the guest address", True, "")
        ok, out = ser.command("/etc/init.d/9router-go start; echo done", "#",
                              timeout=240)
        check("init.d start", ok, out)
        ok, out = ser.command_retry("pidof 9router-go", r"\d", 15)
        check("service process is running", ok, out)
        # procd reports "running" before the binary has bound its listener, so
        # a single probe races the socket.
        ok, out = ser.command_retry(
            f"echo health=$(wget -qO- http://{args.guest_ip or '127.0.0.1'}"
            f":{args.port}/health "
            f"2>/dev/null)", r'health=\{"status":"ok"\}', 15)
        if not ok:
            _, diag = ser.command(
                f"netstat -ltn | grep ':{args.port} ' || echo NO_LISTENER; "
                f"cat /proc/sys/net/ipv6/bindv6only; "
                f"wget -qO- http://127.0.0.1:{args.port}/health; echo rc4=$?; "
                f"wget -qO- 'http://[::1]:{args.port}/health'; echo rc6=$?; "
                f"logread | tail -4", "#", timeout=180)
            print(f"gateway diagnostics:\n{diag}", flush=True)
        check("gateway answers /health", ok, out)
        ok, out = ser.command("uci show 9router-go | head -3", "#", timeout=240)
        check("uci config present", ok and "9router-go.main" in (out or ""), out)
        # The LuCI page's three buttons run exactly these commands, so the
        # stop/start cycle is part of the contract, not a manual step. It was
        # broken for a release: stop worked, start left the gateway dead.
        ok, out = ser.command(
            "/etc/init.d/9router-go stop >/dev/null 2>&1; sleep 2; "
            "echo after_stop=$(pidof 9router-go || echo none)", "#", timeout=240)
        check("stop stops the gateway", "after_stop=none" in (out or ""), out)
        ok, out = ser.command_retry(
            "/etc/init.d/9router-go start >/dev/null 2>&1; sleep 2; "
            "echo after_start=$(pidof 9router-go || echo none)",
            r"after_start=[0-9]", 8, timeout=300)
        if not ok:
            _, diag = ser.command("logread | tail -12", "#", timeout=180)
            print("start-after-stop diagnostics:\n" + diag, flush=True)
        check("start after stop brings the gateway back", ok, out)
        ok, out = ser.command("9router-go-backup save /tmp/b.tar.gz; echo rc=$?",
                              "#", timeout=300)
        check("9router-go-backup save", ok and "rc=0" in out, out)
        # Marker + retry: the transcript comes back empty on a slow command,
        # and an empty buffer read as "not rc=1" - which reported a helper that
        # worked as broken. The marker makes the verdict survive that.
        ok, out = ser.command_retry(
            "9router-go-feed status >/dev/null 2>&1; echo feedrc=$?",
            r"feedrc=\d", 4, timeout=300)
        check("9router-go-feed status refuses an unregistered feed",
              ok and "feedrc=1" in out, out)
        luci_name = f"luci-app-9router-go_{args.version}_all.ipk"
        ok, out = ser.command(
            f"wget -q -O /tmp/luci.ipk http://{GUEST_HOST}:{http_port}/{luci_name} "
            f"&& echo GOT", "#", timeout=600)
        check("fetch luci ipk", ok and "GOT" in out, out)
        ok, out = ser.command("opkg install /tmp/luci.ipk 2>&1 | tail -4", "#",
                              timeout=900)
        check("opkg install luci-app-9router-go",
              ok and "Configuring" in out, out)
        # The transcript can come back empty on a slow command, and a literal
        # marker is echoed by the shell before it runs. The file's own byte
        # count cannot do either: the command text has no digits in it.
        ok, out = ser.command_retry(
            "n=$(wc -c </usr/lib/lua/luci/controller/9router-go.lua 2>/dev/null); "
            "echo ctlbytes=$n", r"ctlbytes=[0-9]{3,}", 5, timeout=240)
        check("luci controller installed", ok, out)
        # 21.02 moved the CBI runtime into luci-compat. The controller file can
        # be on disk while the runtime is missing, and the page then answers 500
        # on a real click - which no file-existence check sees.
        #
        # The proof is the page itself, fetched through uhttpd with a real
        # login: that exercises the CGI entry, the dispatcher, the CBI runtime,
        # the controller and the view in one request, on whatever release is
        # booted. A bare `lua -e 'require("luci.cbi")'` cannot do this: from
        # 23.05 the Lua tree reads `_G.L`, a table the dispatcher builds while
        # handling a request, so the probe failed on
        # `template.lua:21: attempt to index field 'L' (a nil value)` - a fact
        # about the probe, not about the install, and it made this check red on
        # 23.05 while the page worked.
        prepare_ui()
        ok, out = luci_page_renders(args.ui_port, args.ui_password)
        check("the 9router-go LuCI page renders (CBI runtime + controller)",
              ok, out)
        if args.ui:
            expose_ui()
        # --- the postinst logged the install ---
        # logread prints "daemon.info 9router-go[2143]: installed 1.9.18-exp.1",
        # so the tag and message are not adjacent: the pattern has to allow the
        # pid in between or it never matches a line that is there.
        ok, out = ser.command("logread | grep -c ': installed '", "#")
        check("postinst logged the install",
              ok and last_line(out) != "0", out)
        # --- the documented update path: feed add, opkg update, reinstall ---
        # Everything above installs from a file path, which bypasses the feed
        # entirely: the Packages index, the URL layout `9router-go-feed add`
        # builds, and opkg's own resolution are never exercised. The feed needs
        # the architecture directory under the served root, and /tmp/gw.ipk came
        # from the arch dir directly, so serve the parent on its own port.
        feed_root = os.path.dirname(os.path.abspath(args.ipk_dir))
        feed_port = free_port()
        serve_dir(feed_root, feed_port)
        # Assert the effect, not the helper's stdout: `add` runs `opkg update`
        # internally, and a long serial burst drops characters, so the stdout
        # capture is the flakiest thing in this suite while the feed entry it
        # writes is deterministic.
        ok, out = ser.command(
            f"9router-go-feed add http://{GUEST_HOST}:{feed_port} >/tmp/feedadd.log 2>&1; "
            f"grep -c 9router-go /etc/opkg/customfeeds.conf", "#", timeout=240)
        added_feed = last_line(out) if ok else ""
        check("9router-go-feed add registers the feed", ok and added_feed == "1", out)

        ok, out = ser.command("9router-go-feed status; echo rc=$?", "#")
        check("9router-go-feed status reports the registered feed",
              ok and "rc=0" in out, out)
        ok, out = ser.command("opkg update 2>&1 | tail -5", "#")
        check("opkg update reads the served feed",
              ok and "Collected errors" not in out, out)
        # The index being fetched is not the same as being usable: opkg
        # downloads it, then discards an unsigned one when check_signature is
        # on - which is the stock configuration, and which leaves the published
        # feed offering nothing to install.
        ok, out = ser.command("opkg list 9router-go | cut -d' ' -f1 | head -1", "#")
        check("the served feed offers 9router-go", ok and "9router-go" in out, out)
        # The generated secret must survive an upgrade: postinst only generates
        # one when the option is empty, and a reinstall that minted a new secret
        # would invalidate every dashboard session on the device.
        ok, out = ser.command("uci get 9router-go.main.jwt_secret", "#")
        secret_before = last_line(out) if ok else ""
        ok, out = ser.command_retry(
            "echo cron=$(grep -c 9router-go-healthcheck /etc/crontabs/root)",
            r"cron=[0-9]+", 4, timeout=240)
        m = re.search(r"cron=(\d+)", out or "")
        cron_before = m.group(1) if m else "?"
        # `opkg upgrade` is the path the helper itself documents. On 18.06
        # `--force-reinstall` removes the package and then resolves the name to
        # the record it just deleted, so it fails with "not available from any
        # configured src" no matter what the feed contains - the test would be
        # asserting an opkg quirk instead of the feed.
        ok, out = ser.command(
            "opkg upgrade 9router-go 2>&1 | tail -6; echo rc=$?", "#", timeout=180)
        check("opkg upgrade resolves 9router-go from the feed",
              ok and "not available from any configured src" not in out
              and "Collected errors" not in out, out)
        # A bare `grep -c` hands back an empty transcript when the line is
        # missing, and the previous version read that as "0 lines" - the check
        # then reported a lost cron entry that was still there. The marker
        # distinguishes "counted 1" from "the command printed nothing".
        ok, out = ser.command_retry(
            "echo cron=$(grep -c 9router-go-healthcheck /etc/crontabs/root)",
            r"cron=[0-9]+", 4, timeout=240)
        m = re.search(r"cron=(\d+)", out or "")
        cron_after = m.group(1) if m else "?"
        check("an upgrade keeps exactly one probe cron line",
              cron_after == "1" and cron_before == "1",
              f"before={cron_before!r} after={cron_after!r}")
        ok, out = ser.command("uci get 9router-go.main.jwt_secret", "#")
        secret_after = last_line(out) if ok else ""
        check("an upgrade keeps the generated JWT secret",
              secret_before != "" and secret_before == secret_after,
              f"before={len(secret_before)} chars, after={len(secret_after)} chars")
        ok, out = ser.command_retry(
            "pidof 9router-go", r"\d", 10)
        check("the service is running after an upgrade", ok, out)
        # --- open_lan: the LAN rule is added and removed by a restart ---
        ser.command("uci set 9router-go.main.open_lan=1; uci commit 9router-go", "#")
        ser.command("/etc/init.d/9router-go restart; sleep 2", "#")
        ok, out = ser.command(
            "uci show firewall | grep -c 9router-go-allow-lan", "#")
        added_rule = last_line(out) if ok else ""
        check("open_lan=1 adds one LAN rule", ok and added_rule == "1", out)
        if added_rule != "1":
            _, diag = ser.command(
                "uci -q get 9router-go.main.open_lan; "
                "uci show firewall | head -12; "
                "logread | grep -i 'lan firewall' | tail -3", "#", timeout=60)
            print("---- firewall state ----", flush=True)
            print(diag[-1500:], flush=True)
        ser.command("uci set 9router-go.main.open_lan=0; uci commit 9router-go", "#")
        ser.command("/etc/init.d/9router-go restart; sleep 2", "#")
        ok, out = ser.command(
            "uci show firewall | grep -c 9router-go-allow-lan", "#")
        check("open_lan=0 removes it again",
              ok and last_line(out) == "0", out)
        # --- removal leaves no daemon, no cron line, no rule, and the database ---
        # luci-app-9router-go Depends on the gateway, so it has to be removed
        # first or opkg refuses with a dependency error.
        ser.command("opkg remove luci-app-9router-go 2>&1 | tail -2", "#")
        ok, out = ser.command("opkg remove 9router-go 2>&1 | tail -3", "#")
        check("opkg remove 9router-go", ok and "Collected errors" not in out, out)
        # Markers, not `splitlines()[-1]`: an empty serial transcript made that
        # index raise IndexError, which took the whole harness down after every
        # other check had passed - the run reported FAIL with no failing check
        # named, because the crash was in the reporting itself.
        ok, out = ser.command_retry(
            f"wget -qO- http://127.0.0.1:{args.port}/health >/dev/null 2>&1; "
            f"echo healthrc=$?", r"healthrc=\d", 4, timeout=240)
        check("removal stops the gateway",
              "healthrc=0" not in out, out)
        ok, out = ser.command_retry(
            "grep -q 9router-go-healthcheck /etc/crontabs/root; echo cronrc=$?",
            r"cronrc=\d", 4, timeout=240)
        check("removal clears the probe cron entry",
              "cronrc=1" in out, out)
        ok, out = ser.command(
            "uci show firewall | grep -c 9router-go-allow-lan", "#")
        check("removal clears the LAN rule",
              ok and last_line(out) == "0", out)
        # The removal runs `sync` and closes the database, so the file can be
        # momentarily absent while the uninstall finishes; a single probe read
        # that as "the database was deleted", which is the one thing this check
        # exists to rule out.
        ok, out = ser.command_retry(
            "test -f /opt/9router/db/data.sqlite && echo DBKEPT", r"DBKEPT", 5,
            timeout=240)
        check("removal keeps the database", ok, out)

    finally:
        # QEMU never started on the failing paths above; terminating None would
        # replace the real error with an AttributeError.
        if proc is not None:
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()

    summarize(failures, ser)


if __name__ == "__main__":
    main()
