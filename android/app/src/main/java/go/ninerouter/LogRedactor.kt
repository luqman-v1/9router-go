package go.ninerouter.app

/**
 * Removes credentials from a log line before it leaves the app.
 *
 * The gateway logs the request URL on a keep-alive retry, and some providers put
 * a live key in the query string — Vertex passes the API key as `?key=`, and
 * several OpenAI-compatible gateways accept `?api_key=`. A log shared from the
 * phone therefore carries a working credential into whatever chat app or mail
 * client the operator picked. The log itself keeps the line: it is the operator's
 * own device and the URL is what makes the line useful. Only the copy that leaves
 * the app is redacted.
 *
 * The patterns are deliberately narrow. A log is read to diagnose a request, so
 * over-redacting turns the report into noise; these match the parameter names
 * that actually carry a secret and leave the rest of the URL intact.
 */
object LogRedactor {
    /**
     * Query parameters whose value is a credential.
     *
     * Matched case-insensitively as `name=value` up to the next `&`, `"`, `'`,
     * whitespace or end of line, so a value is replaced without eating the rest
     * of the URL.
     */
    private val SECRET_PARAMS = listOf(
        "key",
        "api_key",
        "apikey",
        "api-key",
        "access_token",
        "token",
        "password",
        "secret",
        "sig",
        "signature",
    )

    private val PARAM_PATTERN = Regex(
        "(?i)\\b(" + SECRET_PARAMS.joinToString("|") { Regex.escape(it) } + ")=([^&\\s\"']+)",
    )

    /** `Authorization: Bearer …` and friends, in a logged header dump. */
    private val AUTH_HEADER = Regex("(?i)\\b(bearer\\s+)[A-Za-z0-9._\\-+/=]{8,}")

    /** A provider key that appears bare, e.g. `AIza…` or `sk-…`. */
    private val BARE_KEY = Regex("\\b(sk-[A-Za-z0-9_\\-]{16,}|AIza[A-Za-z0-9_\\-]{20,})")

    /** The same line with every credential replaced by `REDACTED`. */
    fun redact(line: String): String {
        var out = PARAM_PATTERN.replace(line) { m -> "${m.groupValues[1]}=REDACTED" }
        out = AUTH_HEADER.replace(out) { m -> "${m.groupValues[1]}REDACTED" }
        out = BARE_KEY.replace(out, "REDACTED")
        return out
    }

    /** Every line redacted, in order. */
    fun redact(lines: List<String>): List<String> = lines.map(::redact)
}
