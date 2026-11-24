package go.ninerouter.app

import android.content.Context
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader

/** What the runner reports back: the process is alive, and the URL it printed. */
data class TunnelResult(
    val running: Boolean,
    val tunnelUrl: String = "",
    /** The stable address a buyer is given, decided once the tunnel is up. */
    val publicUrl: String = "",
    val reason: String = "",
)

/**
 * Runs one gateway's public tunnel.
 *
 * The binary is `libcloudflared.so` from [android.content.pm.ApplicationInfo.nativeLibraryDir] —
 * the same trick [GatewayBinary] uses for the gateway itself. Android 10 blocks
 * `exec()` of anything inside the app's home directory, but files the installer
 * extracted to `nativeLibraryDir` are executable, and an Android native library
 * must be named `lib<name>.so`, so that is the name the APK ships.
 *
 * This is the *quick* tunnel: `tunnel --url http://127.0.0.1:<port>` with no
 * account, which is what a paid gateway on someone else's phone can rely on.
 * Its own hostname rotates on every reconnect; [TunnelModel.publicUrl] is the
 * stable address a buyer is given instead, and the `abc-tunnel.us` worker is
 * what maps one onto the other.
 */
object TunnelRunner {

    private const val LIB_NAME = "libcloudflared.so"

    /** cloudflared's own budget before it prints a URL. It can be slow on a phone. */
    private const val URL_TIMEOUT_MS = 120_000L

    /**
     * Starts a tunnel in front of [port] and returns the URL it printed.
     *
     * `--url http://127.0.0.1:<port>` is the whole command: no account, no
     * config file, no DNS. `--no-autoupdate` because an auto-updater that
     * replaces the binary under a running tunnel takes the tunnel down at a
     * moment nobody chose.
     */
    suspend fun start(
        context: Context,
        instanceId: String,
        port: Int,
        onUrl: (String) -> Unit = {},
    ): TunnelResult = withContext(Dispatchers.IO) {
        val app = context.applicationContext
        val binary = File(app.applicationInfo.nativeLibraryDir, LIB_NAME)
        if (!binary.isFile) {
            return@withContext TunnelResult(false, reason = "cloudflared library missing")
        }
        if (isRunning(instanceId)) {
            return@withContext TunnelResult(true)
        }

        // A named tunnel when the operator has a token, a quick tunnel when
        // they do not. The named one is preferred for a reason proved on this
        // device: Go's resolver reads /etc/resolv.conf, Android has none, and
        // every lookup then goes to [::1]:53 and fails. `--dns-resolver-addrs`
        // is accepted by `tunnel run` and rejected by `tunnel --url`, so the
        // named path is the one that can be told a real nameserver — and the
        // quick path is not simply broken, it is unusable without root.
        val token = TunnelTokenConfig(app).token
        val process = runCatching {
            if (token.isNotEmpty()) {
                // A local forwarder, not 1.1.1.1: Go's resolver on Android has
                // no /etc/resolv.conf and sends every lookup to [::1]:53, which
                // is why the tunnel died on `region1.v2.argotunnel.com` before
                // this existed. Giving it an address on localhost that answers
                // is the only thing that fixes the lookup without root: the
                // binary accepts `--dns-resolver-addrs` under `tunnel run`, and
                // a public nameserver over the phone's own radio would not be
                // reached by a resolver that cannot resolve.
                //
                // Zero means the forwarder could not start, and falling back to
                // the public address keeps the old (failing) behaviour rather
                // than inventing a port that is not listening.
                val local = DnsProxies.ensureRunning(app)
                val resolver = if (local > 0) "127.0.0.1:$local" else "1.1.1.1:53"
                // `GODEBUG=netdns=go` forces the pure-Go resolver rather than the
                // cgo one. It is the cgo resolver that looks for the C library's
                // `res_init()` and finds none, and the Go resolver is the one
                // that reads `/etc/resolv.conf`. Neither exists here, but the Go
                // one is at least the one `--dns-resolver-addrs` can reach.
                val builder = ProcessBuilder(
                    binary.absolutePath,
                    "tunnel", "run",
                    "--token", token,
                    "--dns-resolver-addrs", resolver,
                )
                builder.environment()["GODEBUG"] = "netdns=go"
                builder.redirectErrorStream(true).start()
            } else {
                ProcessBuilder(
                    binary.absolutePath,
                    "tunnel",
                    "--url", "http://127.0.0.1:$port",
                    "--no-autoupdate",
                    "--metrics", "127.0.0.1:${20900 + (instanceId.hashCode() and 0x3F)}",
                ).redirectErrorStream(true).start()
            }
        }.getOrElse { e ->
            return@withContext TunnelResult(false, reason = e.message ?: "spawn failed")
        }

        processes[instanceId] = process
        AppLog.i("Tunnel", "cloudflared started for $instanceId on :$port")

        // The URL is read from stdout the same way the gateway's own tunnel
        // package reads it: cloudflared prints it once, on a line carrying a
        // `.trycloudflare.com` host, and `api.trycloudflare.com` is the control
        // plane rather than the answer.
        val url = withTimeoutOrNull(URL_TIMEOUT_MS) {
            var found = ""
            val reader = BufferedReader(InputStreamReader(process.inputStream))
            val tail = StringBuilder()
            while (true) {
                val line = reader.readLine() ?: break
                // Kept so a failure can be reported rather than guessed at: a
                // cloudflared that exits before printing a URL says why on its
                // first lines, and "no URL" alone has cost an operator the
                // whole afternoon before this existed.
                if (tail.length < 16000) tail.append(line).append('\n')
                if (line.contains(".trycloudflare.com") &&
                    !line.contains("api.trycloudflare.com")
                ) {
                    val host = Regex("https://[a-z0-9-]+\\.trycloudflare\\.com").find(line)
                    if (host != null) {
                        found = host.value
                        break
                    }
                }
            }
            reader.close()
            lastOutput[instanceId] = tail.toString()
            found
        }

        if (url.isNullOrEmpty()) {
            // No URL in the budget means no tunnel to sell. The process is
            // killed rather than left as a child that holds a port and answers
            // nothing: it would look healthy from here and dead from anywhere
            // else, which is the failure that wastes an operator's afternoon.
            stop(instanceId)
            // The head, not the tail: an argument error is cloudflared's first line, and
            // the tail of a usage dump is a list of every flag there is.
            val why = lastOutput.remove(instanceId).orEmpty().trim().take(1600)
            AppLog.w("Tunnel", "no URL for $instanceId within budget: $why")
            TunnelResult(false, reason = why.ifEmpty { "no tunnel URL assigned" })
        } else {
            AppLog.i("Tunnel", "tunnel URL for $instanceId: $url")
            onUrl(url)
            TunnelResult(true, tunnelUrl = url)
        }
    }

    /**
     * The blocking form, for callers that are already on a background thread.
     *
     * The service launching a gateway is the case: it has no coroutine scope,
     * and giving it one so it could call the suspend form would be a change to
     * its lifecycle for the benefit of a tunnel it merely starts alongside.
     */
    fun startBlocking(context: Context, instanceId: String, port: Int): TunnelResult =
        kotlinx.coroutines.runBlocking { start(context, instanceId, port) }

    /** Stops one tunnel, SIGTERM first so cloudflared can drop its connections. */
    fun stop(instanceId: String) {
        val process = processes.remove(instanceId) ?: return
        runCatching {
            process.destroy()
            if (!process.waitFor(5, java.util.concurrent.TimeUnit.SECONDS)) {
                process.destroyForcibly()
            }
        }
        AppLog.i("Tunnel", "cloudflared stopped for $instanceId")
    }

    fun stopAll() {
        processes.keys.toList().forEach { stop(it) }
    }

    fun isRunning(instanceId: String): Boolean =
        processes[instanceId]?.isAlive == true

    private val processes = mutableMapOf<String, Process>()

    /**
     * What cloudflared last said, per instance.
     *
     * Kept so a failure is reported as the binary's own sentence rather than
     * "no URL" — a process that exits before printing a URL says why on its
     * first lines, and that sentence is the difference between a two-minute
     * fix and an afternoon.
     */
    private val lastOutput = mutableMapOf<String, String>()
}