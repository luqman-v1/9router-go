package go.ninerouter.app

import android.content.Context
import android.util.Log
import java.io.IOException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject

/**
 * Every dashboard API call the native screens make, through one client.
 *
 * Before this existed, each screen built its own `OkHttpClient` and its own
 * URL. That is why the tunnels screen answered 401 while the dashboard in the
 * WebView beside it was signed in: the WebView holds an `httpOnly` session
 * cookie this code cannot read, and the tunnel call presented no credential at
 * all.
 *
 * The credential used here is the gateway's CLI token
 * (`x-9r-cli-token`), which [CliToken] derives from the same two files the
 * gateway derives its own from. It is the one credential the login gate accepts
 * that a native client can actually obtain, and it is scoped to this device by
 * construction - it is derived from files in this app's private storage, so it
 * is worth nothing to anyone who was not handed this phone.
 *
 * Consequences worth knowing before editing:
 *
 *  - **Login is not needed for these calls.** The operator signs into the
 *    dashboard once, for the dashboard; the native screens never ask.
 *  - **A 401 here means the token is stale, not that the operator mistyped a
 *    password.** It happens when the gateway's DATA_DIR changed (the operator
 *    pointed it at another directory), which regenerates `machine-id`. The
 *    client surfaces it as [Result.Unauthorized] so a screen can say that
 *    plainly instead of showing "invalid password".
 *  - **Requests are built per call, not per screen.** One timeout budget for
 *    every call, including the ones that stream a whole database export.
 */
class ApiClient(context: Context) {

    private val appContext = context.applicationContext

    /**
     * 30s rather than the 15s the auth client used. The tunnel enable is not the
     * only long call here - the compression analytics and the cache-entry
     * listings aggregate over the whole usage history, which on a phone's worth
     * of traffic is a few hundred milliseconds but on a year-old database is
     * seconds. A timeout that fires on a legitimate slow read reports "the
     * gateway did not answer" about a gateway that was answering.
     */
    private val client = OkHttpClient.Builder()
        .callTimeout(30, java.util.concurrent.TimeUnit.SECONDS)
        .build()

    /**
     * GETs [path] and parses the body as a JSON object.
     *
     * [path] is relative to the dashboard base URL and may start with `/`;
     * `api/...` and `/api/...` are both accepted, because the two spellings
     * already exist in this codebase and neither is worth a migration.
     */
    suspend fun get(path: String): Result = call(Request.Builder().url(url(path)).get())

    /** POSTs an empty body. For the gateway's action endpoints. */
    suspend fun post(path: String): Result =
        call(Request.Builder().url(url(path)).post(EMPTY_BODY))

    /** POSTs [body] as JSON. For the gateway's write endpoints. */
    suspend fun post(path: String, body: JSONObject): Result =
        call(Request.Builder().url(url(path)).post(jsonBody(body)))

    /** PUTs [body] as JSON. */
    suspend fun put(path: String, body: JSONObject): Result =
        call(Request.Builder().url(url(path)).put(jsonBody(body)))

    /** DELETEs [path]. */
    suspend fun delete(path: String): Result =
        call(Request.Builder().url(url(path)).delete())

    /**
     * Downloads a file the gateway produces, writing it to [sink].
     *
     * Used for the database export, which is a zip streamed straight to disk:
     * buffering it in memory to hand a screen a `String` would hold the whole
     * database in the heap on a 1 vCPU phone.
     */
    suspend fun download(path: String, sink: (java.io.InputStream) -> Unit): Result =
        withContext(Dispatchers.IO) {
            val request = Request.Builder().url(url(path)).get().applyAuth().build()
            try {
                client.newCall(request).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        // The body is text here, not a stream: an error body
                        // is small and is the gateway's reason, so reading it
                        // as a string keeps it instead of discarding it.
                        return@withContext Result.Refused(
                            resp.code,
                            errorText(resp.body?.string().orEmpty(), resp.code),
                        )
                    }
                    val stream = resp.body?.byteStream()
                    if (stream == null) {
                        return@withContext Result.Refused(resp.code, "HTTP ${resp.code}")
                    }
                    stream.use(sink)
                    Result.Ok(JSONObject())
                }
            } catch (e: IOException) {
                Log.w(TAG, "download unreachable", e)
                Result.Unreachable(e.message ?: e.javaClass.simpleName)
            }
        }

    /**
     * GETs [path] and parses the body as a JSON array.
     *
     * Separate from [get] because the gateway's list endpoints are arrays and
     * its detail endpoints are objects, and a single method returning `Any`
     * would push that distinction onto every caller as a cast.
     */
    suspend fun getArray(path: String): ArrayResult = withContext(Dispatchers.IO) {
        val request = Request.Builder().url(url(path)).get().applyAuth().build()
        try {
            client.newCall(request).execute().use { resp ->
                val text = resp.body?.string().orEmpty()
                when {
                    resp.isSuccessful -> ArrayResult.Ok(
                        runCatching { JSONArray(text) }.getOrDefault(JSONArray()),
                    )
                    resp.code == 401 -> ArrayResult.Unauthorized
                    else -> ArrayResult.Refused(resp.code, errorText(text, resp.code))
                }
            }
        } catch (e: IOException) {
            Log.w(TAG, "array call unreachable", e)
            ArrayResult.Unreachable(e.message ?: e.javaClass.simpleName)
        }
    }

    /** DELETE with an id already folded into [path]. */
    suspend fun deleteAt(path: String): Result = delete(path)

    private suspend fun call(builder: Request.Builder): Result = withContext(Dispatchers.IO) {
        val request = builder.applyAuth().build()
        try {
            client.newCall(request).execute().use { resp ->
                // Read the body exactly once. OkHttp streams it: a second
                // string() on the same response returns "", and every
                // failure would then be reported as a bare status code
                // instead of the gateway's reason for refusing. The tunnel
                // safety gate ("enable Require login first") is the reason
                // that matters most to keep, and it was being lost this way.
                val text = resp.body?.string().orEmpty()
                when {
                    resp.isSuccessful -> Result.Ok(parseObject(text))
                    resp.code == 401 -> Result.Unauthorized
                    // 403 is not an expired token: it is the gateway refusing
                    // the operation itself (login required for this route,
                    // tunnel access disabled, SSO-only mode). Surfaced as
                    // Refused so the operator sees the gateway's own reason.
                    else -> Result.Refused(resp.code, errorText(text, resp.code))
                }
            }
        } catch (e: IOException) {
            Log.w(TAG, "call unreachable", e)
            Result.Unreachable(e.message ?: e.javaClass.simpleName)
        }
    }

    private fun Request.Builder.applyAuth(): Request.Builder {
        val token = CliToken(appContext).token()
        if (token.isNotEmpty()) header(CLI_TOKEN_HEADER, token)
        return this
    }

    private fun url(path: String): String {
        val base = GatewayConfig(appContext).dashboardUrl()
        val trimmed = path.removePrefix("/")
        return base + trimmed
    }

    private fun jsonBody(body: JSONObject): RequestBody =
        body.toString().toRequestBody(JSON_MEDIA_TYPE)

    private fun parseObject(text: String): JSONObject =
        if (text.isBlank()) {
            JSONObject()
        } else {
            runCatching { JSONObject(text) }.getOrElse { JSONObject() }
        }

    /**
     * Pulls the gateway's own words out of an error body.
     *
     * Takes the body [text] that was already read, not the [okhttp3.Response]:
     * a response body is a stream, so reading it twice yields "" the second
     * time and every refusal degrades to a bare status code. The gateway
     * reports most failures as `{"error": "..."}` - the tunnel safety gate
     * ("enable Require login first") is the one an operator has to read -
     * with a few as the OpenAI-shaped `{"error":{"message":...}}` envelope.
     */
    private fun errorText(text: String, code: Int): String {
        if (text.isBlank()) return "HTTP $code"
        return runCatching {
            val body = JSONObject(text)
            // The OpenAI-shaped envelope nests the text one level deeper, and
            // the plain shape has it as a string; both are in the wild.
            body.optString("error").ifBlank { "" }
                .ifEmpty {
                    body.optJSONObject("error")?.optString("message")?.ifBlank { null }
                }
                ?: body.optString("message").ifBlank { text }
        }.getOrDefault("HTTP $code")
    }

    /** What a call came back with. Every failure names what the caller can do. */
    sealed class Result {
        /** A 2xx. [body] is the parsed JSON, or an empty object for a 204. */
        data class Ok(val body: JSONObject) : Result()

        /**
         * The gateway refused this call.
         *
         * [code] is the HTTP status; [message] is the gateway's own reason when
         * it gave one, which for this gateway is the most useful thing on the
         * screen ("login is required before exposing the gateway").
         */
        data class Refused(val code: Int, val message: String) : Result()

        /**
         * The CLI token is no longer accepted.
         *
         * This is not a password problem and must never be reported as one. It
         * means the gateway's DATA_DIR changed under the app - a different
         * `machine-id` was generated, so the derived token no longer matches.
         */
        data object Unauthorized : Result()

        /** Nothing answered on the port: the gateway is not running. */
        data class Unreachable(val reason: String) : Result()
    }

    private companion object {
        const val TAG = "ApiClient"
        /** Mirrors `auth.CLITokenHeader` in the gateway. */
        const val CLI_TOKEN_HEADER = "x-9r-cli-token"
        val JSON_MEDIA_TYPE = "application/json; charset=utf-8".toMediaType()
        val EMPTY_BODY = "".toRequestBody(JSON_MEDIA_TYPE)
    }
}

/** The gateway's list responses are arrays; this is the array counterpart. */
sealed class ArrayResult {
    data class Ok(val items: JSONArray) : ArrayResult()
    data class Refused(val code: Int, val message: String) : ArrayResult()
    data object Unauthorized : ArrayResult()
    data class Unreachable(val reason: String) : ArrayResult()
}
