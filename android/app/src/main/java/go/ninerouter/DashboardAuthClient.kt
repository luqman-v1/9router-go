package go.ninerouter.app

import android.content.Context

import java.io.IOException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject

/**
 * The two password operations this app offers, against the gateway's own auth
 * endpoint.
 *
 * There is no dedicated change-password route. `POST /api/auth/login` accepts a
 * `newPassword` alongside the current one and performs the rotation as a side
 * effect of a successful login, so that is the route this uses. It is one
 * request rather than two, which matters because a rotation has to be atomic
 * with the check of the old password: two requests would leave a window where
 * the old password has been verified but not yet replaced.
 */
class DashboardAuthClient(private val context: Context) {
    // The WebView's cookie store, so a session this client signs in with is
    // one the dashboard's WebView is already inside.
    private val client = OkHttpClient.Builder()
        .cookieJar(WebCookieJar.shared)
        .callTimeout(15, java.util.concurrent.TimeUnit.SECONDS)
        .build()

    /** What a password operation came back with. */
    sealed class Result {
        /** The rotation succeeded; the new password is in force. */
        data object Done : Result()

        /**
         * The gateway rejected the current password.
         *
         * Carries the message the server returned when it has one, because the
         * countdown in "N attempt(s) left before lockout" is the operator's
         * only warning that they are about to be locked out of their own
         * dashboard.
         */
        data class Rejected(val message: String) : Result()

        /** The gateway could not be reached at all. */
        data class Unreachable(val reason: String) : Result()
    }

    /** What a sign-in came back with. */
    sealed class LoginResult {
        /** Signed in. The cookie is set and the dashboard will accept it. */
        data object Done : LoginResult()

        /**
         * The gateway refused the login for a reason the operator can act on.
         *
         * A default password that must be changed before remote access, a login
         * gate closed to this transport, or an SSO-only dashboard. Carries the
         * message, because each of those has a different fix and the operator
         * cannot tell them apart from the status code.
         */
        data class Forbidden(val message: String) : LoginResult()

        /** The password is wrong. Never retried automatically - see [login]. */
        data class Rejected(val message: String) : LoginResult()

        /** The gateway could not be reached at all. */
        data class Unreachable(val reason: String) : LoginResult()
    }

    /**
     * Replaces the dashboard password.
     *
     * [current] may be empty, which is what the server accepts on a first-time
     * set — it falls back to `INITIAL_PASSWORD` or the well-known default.
     * Sending the real current password is still better, because it works
     * whether or not a password has been set yet.
     */
    suspend fun changePassword(current: String, newPassword: String): Result =
        rotate(GatewayConfig(context).dashboardUrl(), current, newPassword)

    /**
     * Replaces the dashboard password on one named gateway.
     *
     * The primary-facing overload above resolves the primary's base URL, which
     * is the wrong destination when the gateway being changed is a second
     * instance: a rotation is issued over the login route, so it has to reach
     * the gateway whose password is meant to change. [baseUrl] is that
     * gateway's own dashboard URL (`GatewayLaunch.baseUrl`).
     */
    suspend fun changePassword(
        baseUrl: String,
        current: String,
        newPassword: String,
    ): Result = rotate(baseUrl, current, newPassword)

    private suspend fun rotate(
        baseUrl: String,
        current: String,
        newPassword: String,
    ): Result =
        withContext(Dispatchers.IO) {
            val url = baseUrl + "api/auth/login"
            val body = JSONObject()
                .put("password", current)
                .put("newPassword", newPassword)
                .toString()
                .toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(url).post(body).build()
            try {
                client.newCall(request).execute().use { resp ->
                    val text = resp.body?.string().orEmpty()
                    val message = runCatching {
                        JSONObject(text).optString("error").ifEmpty { text }
                    }.getOrDefault(text)
                    when {
                        resp.isSuccessful -> Result.Done
                        // 401 is the ordinary "wrong password" answer; anything
                        // else (403 for SSO or tunnel-gated, 429 for lockout)
                        // is a state the operator has to act on differently, so
                        // it is surfaced rather than flattened.
                        else -> Result.Rejected(
                            message.ifBlank { "Rejected (HTTP ${resp.code})" },
                        )
                    }
                }
            } catch (e: IOException) {
                AppLog.w(TAG, "password change unreachable", e)
                Result.Unreachable(e.message ?: e.javaClass.simpleName)
            }
        }
    /**
     * Signs in with the stored password and leaves the session cookie set.
     *
     * The same route as [changePassword] with no `newPassword`, so this is an
     * ordinary login that happens to be issued by the app rather than by the
     * dashboard's own form.
     *
     * The cookie it sets is the WebView's, because both go through the same
     * `CookieManager`: OkHttp's default `CookieJar` and the WebView's store are
     * the same object once `android.webkit.CookieManager` has accepted a cookie
     * for that host. So the dashboard that loads a moment later is already
     * signed in, and the operator never sees a login form.
     *
     * [LoginResult.Rejected] is reported rather than retried. The gateway bans a
     * client after five failed logins with an escalating delay
     * (`maxLoginFailsBeforeLock`), so a caller that retried on 401 would lock
     * the operator out of their own dashboard in five seconds.
     */
    suspend fun login(password: String): LoginResult =
        withContext(Dispatchers.IO) {
            val url = GatewayConfig(context).dashboardUrl() + "api/auth/login"
            val body = JSONObject().put("password", password).toString()
                .toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(url).post(body).build()
            try {
                client.newCall(request).execute().use { resp ->
                    val text = resp.body?.string().orEmpty()
                    when {
                        resp.isSuccessful -> LoginResult.Done
                        // 403 carries the two states the operator has to act on:
                        // a default password that must be changed before remote
                        // access, and a login gate closed to this transport. The
                        // message is passed through because it names which.
                        resp.code == 403 -> LoginResult.Forbidden(
                            message(text).ifBlank { "Rejected (HTTP ${resp.code})" },
                        )
                        else -> LoginResult.Rejected(
                            message(text).ifBlank { "Rejected (HTTP ${resp.code})" },
                        )
                    }
                }
            } catch (e: IOException) {
                AppLog.w(TAG, "login unreachable", e)
                LoginResult.Unreachable(e.message ?: e.javaClass.simpleName)
            }
        }
    /**
     * The `error` field, or the whole body when there is none.
     *
     * The gateway answers a rejected login with prose in `error`; a body that
     * is not JSON at all is a proxy or a captive portal, and its text is more
     * use to the operator than a status code.
     */
    private fun message(body: String): String = runCatching {
        JSONObject(body).optString("error").ifEmpty { body }
    }.getOrDefault(body)

    private companion object {
        const val TAG = "DashboardAuthClient"
    }
}
