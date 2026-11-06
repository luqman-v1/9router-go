package go.ninerouter.app

import android.util.Log
import java.io.File
import java.security.MessageDigest
import java.net.HttpURLConnection
import java.net.URL

/**
 * Asks the gateway to drain and exit, the same way the CLI and the dashboard
 * do it.
 *
 * The endpoint is `POST /api/version/shutdown` with the machine's own CLI
 * token, and the token is derived from two files the gateway itself writes on
 * first boot:
 *
 *     sha256(machineId + "9r-cli-auth" + cliSecret).hex[:16]
 *
 * Deriving it here instead of reading a config value means the app needs no
 * extra credential plumbing: the token exists because the data directory
 * exists, which it does by the time a stop is ever requested.
 *
 * This is the portable stop path. Android's `java.lang.Process` exposes no
 * `pid()` for a child, so `Os.kill` cannot be aimed at it, and `destroy()`
 * sends SIGKILL, which cuts a SQLite write mid-transaction. The endpoint lets
 * the server drain its listener and its streams first, which is what the CLI
 * relies on for the same reason.
 */
object GatewayStop {
    private const val TAG = "GatewayStop"
    private const val SALT = "9r-cli-auth"
    private const val SHUTDOWN_PATH = "/api/version/shutdown"

    /**
     * Returns true when the gateway acknowledged the stop request.
     *
     * A false result is not an error the caller must distinguish: the caller
     * falls back to `destroy()` either way, and a gateway that did not answer
     * in time is a gateway that is not draining.
     */
    fun request(dataDir: File, host: String, port: Int): Boolean {
        val token = try {
            deriveToken(dataDir)
        } catch (e: Exception) {
            Log.w(TAG, "cannot derive CLI token", e)
            return false
        }
        if (token.isEmpty()) return false

        var conn: HttpURLConnection? = null
        return try {
            val url = URL("http://$host:$port$SHUTDOWN_PATH")
            conn = (url.openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 3000
                readTimeout = 5000
                doOutput = true
                setRequestProperty("Content-Type", "application/json")
                setRequestProperty("x-9r-cli-token", token)
            }
            conn.outputStream.use { it.write("{}".toByteArray()) }
            val code = conn.responseCode
            Log.i(TAG, "shutdown request answered $code")
            code == 200
        } catch (e: Exception) {
            Log.w(TAG, "shutdown request failed", e)
            false
        } finally {
            conn?.disconnect()
        }
    }

    /**
     * Mirrors [go.ninerouter.app]'s `auth.CLIToken()`: read or create the two
     * hex files under the data dir, concatenate with the salt, take the SHA-256
     * digest, hex-encode it, and keep the first 16 characters.
     *
     * The "create" half matters. The gateway writes both files during its own
     * first boot, but a stop can be requested from the notification before
         * that has happened, and a token derived from files this side invented
     * would not match the one the gateway derives. So an absent file yields an
     * empty token rather than a fabricated one.
     */
    private fun deriveToken(dataDir: File): String {
        val machineId = readHex(File(dataDir, "machine-id")) ?: return ""
        val secret = readHex(File(dataDir, "auth/cli-secret")) ?: return ""
        val digest = MessageDigest.getInstance("SHA-256")
            .digest((machineId + SALT + secret).toByteArray())
        return digest.joinToString("") { "%02x".format(it) }.take(16)
    }

    private fun readHex(file: File): String? {
        if (!file.isFile) return null
        val text = file.readText().trim()
        return text.ifEmpty { null }
    }
}
