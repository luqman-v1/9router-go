package tokensaver

import (
	"strings"
	"testing"
)

const journalctlFixture = "Dec 15 07:23:22 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:22 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:22 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:27 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7664.\n" +
	"Dec 15 07:23:27 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:27 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:27 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:27 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:33 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7665.\n" +
	"Dec 15 07:23:33 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:33 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:33 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:33 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:38 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7666.\n" +
	"Dec 15 07:23:38 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:38 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:38 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:38 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:43 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7667.\n" +
	"Dec 15 07:23:43 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:43 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:43 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:43 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: ciel-worker-proc_fcde7f2ca553.scope: Consumed 1min 33.494s CPU time over 3min 23.212s wall clock time, 2.1G memory peak, 29.8M memory swap peak.\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7668.\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:48 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:51 Legion5 tokensaver-demo[3316829]: disk usage critical: 91% on /var (threshold 90%)\n" +
	"Dec 15 07:23:51 Legion5 tokensaver-demo[3316830]: payment gateway critical: timeout while charging card\n" +
	"Dec 15 07:23:54 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7669.\n" +
	"Dec 15 07:23:54 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:54 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:54 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:54 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:23:58 Legion5 systemd[866]: Started [systemd-run] /bin/sh -c \"exit 0\".\n" +
	"Dec 15 07:23:58 Legion5 systemd[866]: Started [systemd-run] /usr/sbin/bash -lic \"set +m; for __ciel_p in '/media/hdd/Autism Coding/ciel-agent/.ciel/bin' /home/lwx/.ciel/installs/7853524e4c3179e9/environments/3db658214b5a473cb0add76338c6ff6a/venv/bin '/media/hdd/Autism Coding/ciel-agent/node_modules/.bin' /home/lwx/.local/bin /home/lwx/.cargo/bin /home/lwx/go/bin /home/lwx/.npm-global/bin /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin /home/lwx/.ciel/tools/python-3.14.9+20261021-linux-x64/bin /home/lwx/.ciel/tools/cua-driver-0.52.0-linux-x64 /home/lwx/.ciel/tools/ffmpeg-9.0.1-linux-x64/bin /home/lwx/.ciel/tools/just-1.59.0-linux-x64 /home/lwx/.ciel/tools/npm-12.2.2-linux-x64/bin /home/lwx/.ciel/tools/pnpm-12.15.0-linux-x64 /home/lwx/.ciel/tools/node-26.12.1-linux-x64/bin /home/lwx/.ciel/tools/ripgrep-15.2.0-linux-x64; do case \\\":\\$PATH:\\\" in *\\\":\\$__ciel_p:\\\"*) ;; *) PATH=\\\"\\${PATH:+\\$PATH:}\\$__ciel_p\\\" ;; esac; done; unset __ciel_p; export PATH\\ncd \\\"/media/hdd/Autism Coding/9router-go-org/wt-android/fix-applog-trim-low-water\\\" && rm -rf app/build/test-results/testDebugUnitTest && flock /tmp/android-fulltest.lock ./gradlew :app:testDebugUnitTest --no-daemon > /tmp/gate193d.log 2>&1; echo \\\"EXIT=\\$?\\\" >> /tmp/gate193d.log; grep -E \\\"FAILED|tests completed|BUILD\\\" /tmp/gate193d.log\".\n" +
	"Dec 15 07:23:59 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7670.\n" +
	"Dec 15 07:23:59 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:23:59 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:23:59 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:23:59 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:24:04 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7671.\n" +
	"Dec 15 07:24:04 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:24:04 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:24:04 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:24:04 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:24:09 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7672.\n" +
	"Dec 15 07:24:09 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:24:09 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:24:09 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:24:09 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:24:14 Legion5 systemd[866]: llama-server.service: Scheduled restart job, restart counter is at 7673.\n" +
	"Dec 15 07:24:14 Legion5 systemd[866]: llama-server.service: Failed to load environment files: No such file or directory\n" +
	"Dec 15 07:24:14 Legion5 systemd[866]: llama-server.service: Failed to spawn 'start' task: No such file or directory\n" +
	"Dec 15 07:24:14 Legion5 systemd[866]: llama-server.service: Failed with result 'resources'.\n" +
	"Dec 15 07:24:14 Legion5 systemd[866]: Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).\n" +
	"Dec 15 07:24:15 Legion5 tokensaver-demo[3320566]: Out of memory: Killed process 4242 (worker) total-vm:8123401kB\n" +
	"Dec 15 07:24:15 Legion5 tokensaver-demo[3320567]: health check ok on node-3\n"

// Real `journalctl --no-pager` output captured on this host: the tokensaver-demo
// entries are the error/warning payload; the systemd restart-loop and lifecycle
// chatter around them is the noise.
func TestJournalctlFilterKeepsErrorWindowPayload(t *testing.T) {
	got := rtkToolResult(t, "journalctl -t tokensaver-demo", journalctlFixture)

	for _, want := range []string{
		"Dec 15 07:23:51 Legion5 tokensaver-demo[3316829]: disk usage critical: 91% on /var (threshold 90%)",
		"Dec 15 07:23:51 Legion5 tokensaver-demo[3316830]: payment gateway critical: timeout while charging card",
		"Dec 15 07:24:15 Legion5 tokensaver-demo[3320566]: Out of memory: Killed process 4242 (worker) total-vm:8123401kB",
		"Failed to start llama.cpp router on :18434 (GTX 1650 Ti / Vulkan1).",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("error-window payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{
		"Scheduled restart job, restart counter is at",
		"health check ok on node-3",
	} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(journalctlFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(journalctlFixture), rtkBodyLineCount(got))
	}
}

// A unit-scoped run keeps the unit's failure lines verbatim and drops the
// lifecycle chatter (Started/Stopped/Created slice/Reached target/CPU-time
// summaries and prompt banner lines).
func TestJournalctlFilterDropsLifecycleChatter(t *testing.T) {
	in := "-- Logs begin at Mon 2026-12-14 09:00:01 +0800, end at Mon 2026-12-15 07:24:15 +0800. --\n" +
		"Dec 15 07:20:01 Legion5 systemd[866]: Started Daily apt upgrade and clean activities.\n" +
		"Dec 15 07:20:02 Legion5 systemd[866]: autoclaw-credits-snapshot.service: Consumed 1min 19s CPU time over 4m 59s wall clock time, 66.1M memory peak.\n" +
		"Dec 15 07:20:05 Legion5 systemd[866]: session-3.scope: Consumed by PID 4242.\n" +
		"Dec 15 07:21:00 Legion5 nginx[900]: 2026/12/15 07:21:00 [error] 900#0: *123 connect() failed (111: Connection refused) while connecting to upstream\n" +
		"Dec 15 07:22:00 Legion5 systemd[866]: Stopped Session 3 of user lwx.\n"
	got := rtkToolResult(t, "journalctl --no-pager", in)
	if !strings.Contains(got, "nginx[900]: 2026/12/15 07:21:00 [error] 900#0: *123 connect() failed (111: Connection refused) while connecting to upstream") {
		t.Fatalf("the error payload line was dropped:\n%s", got)
	}
	for _, noise := range []string{"Started Daily apt upgrade", "Consumed 1min 19s CPU time", "Stopped Session 3", "Logs begin at"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
}

// A file that merely looks like journal output under another command is not
// that command's output: never filtered.
func TestJournalctlFilterNoOpOnUnrelatedContent(t *testing.T) {
	in := "Dec 15 07:20:01 host app[1]: started ok\n" +
		"Dec 15 07:20:02 host app[1]: handled request 1\n" +
		"Dec 15 07:20:03 host app[1]: handled request 2\n" +
		"Dec 15 07:20:04 host app[1]: handled request 3\n" +
		"Dec 15 07:20:05 host app[1]: handled request 4\n" +
		"Dec 15 07:20:06 host app[1]: handled request 5\n" +
		"Dec 15 07:20:07 host app[1]: handled request 6\n" +
		"Dec 15 07:20:08 host app[1]: handled request 7\n"
	got := rtkToolResult(t, "cat /var/log/app.log", in)
	if got != in {
		t.Fatalf("unrelated content was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
