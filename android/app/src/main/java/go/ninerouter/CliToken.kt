package go.ninerouter.app

import android.content.Context
import java.io.File
import java.security.MessageDigest

/**
 * The machine's dashboard CLI token, derived exactly the way the gateway
 * derives it.
 *
 * The gateway's login gate accepts three credentials: a session cookie, an API
 * key, or this CLI token. The cookie is the one the WebView dashboard uses, and
 * it is `httpOnly` - the app cannot read it, and a native screen therefore has
 * no way to present it. The API key authenticates as a *client* of the gateway,
 * which is a different thing from being its operator, and most dashboard routes
 * refuse it.
 *
 * The CLI token is the credential that fits. It is not a password: it is
 * `sha256(machineId + "9r-cli-auth" + cliSecret).hex[:16]`, derived from two
 * files the app itself creates under DATA_DIR before the gateway boots
 * ([GatewayService.ensureTokenFiles]). Deriving it here rather than reading it
 * off a login means:
 *
 *  - the operator logs into the WebView dashboard once, for the dashboard;
 *  - every native screen talks to the same API with the same authority, with no
 *    second credential to keep in sync and no cookie to smuggle;
 *  - a token is useless off this device, because it is derived from files that
 *    only exist in this app's private storage.
 *
 * The formula is mirrored from `internal/auth/clitoken.go` - including the salt
 * and the 16-character truncation, which is what the gateway compares against.
 */
class CliToken(private val context: Context) {
    /**
     * The token, or an empty string when the two files it is derived from are
     * missing.
     *
     * Empty means the gateway has not booted far enough to have its files read,
     * which is a state the caller has to be able to represent - a screen that
     * rendered "unauthorized" on a gateway that is still starting would be
     * blaming the operator for a race. The directory itself always resolves,
     * including before the operator has picked one, so an empty result is only
     * ever a missing credential file and never a missing configuration.
     */
    fun token(): String = token(DataDirStore(context).effectiveDir(context))

    /**
     * The token for one specific data directory.
     *
     * The gateway derives its token from its own `DATA_DIR` (see
     * `internal/auth/clitoken.go`), so a second instance holds a *different*
     * token: this app runs one gateway per instance, each with its own
     * directory. A client bound to a secondary instance that read the
     * operator's global folder presented primary's credential to gw2's login
     * gate and was refused - which surfaced as "the gateway did not return a
     * key" rather than as a credential mismatch, because the 401 is reported
     * up as an empty create response.
     */
    fun token(dataDir: File): String = CliTokenDerive.tokenFrom(
        machineId = readHex(File(dataDir, "machine-id")),
        cliSecret = readHex(File(dataDir, File("auth", "cli-secret").path)),
    )

    private fun readHex(file: File): String =
        try {
            if (!file.isFile) "" else file.readText().trim()
        } catch (_: Exception) {
            ""
        }
}

/**
 * The CLI token derivation, as a pure function.
 *
 * Split out of [CliToken.token] because the formula is the whole point: if the
 * salt, the order or the truncation drifts from the gateway's, every native
 * screen answers 401 and the failure looks like a login problem rather than an
 * arithmetic one. A pure function can be pinned against a vector the gateway
 * itself produces; a method that needs a `Context` can only be pinned against
 * itself.
 *
 * Mirrors `internal/auth/clitoken.go`, including the salt and the truncation,
 * which are the two details the gateway's comparison actually depends on.
 */
internal object CliTokenDerive {
    fun tokenFrom(machineId: String, cliSecret: String): String {
        if (machineId.isEmpty() || cliSecret.isEmpty()) return ""
        val digest = MessageDigest.getInstance("SHA-256")
            .digest((machineId + "9r-cli-auth" + cliSecret).toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it) }.substring(0, 16)
    }
}
