package go.ninerouter.app

import android.content.Context
import android.util.Log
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
    private val client = OkHttpClient.Builder()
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

    /**
     * Replaces the dashboard password.
     *
     * [current] may be empty, which is what the server accepts on a first-time
     * set — it falls back to `INITIAL_PASSWORD` or the well-known default.
     * Sending the real current password is still better, because it works
     * whether or not a password has been set yet.
     */
    suspend fun changePassword(current: String, newPassword: String): Result =
        withContext(Dispatchers.IO) {
            val url = GatewayConfig(context).dashboardUrl() + "api/auth/login"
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
                Log.w(TAG, "password change unreachable", e)
                Result.Unreachable(e.message ?: e.javaClass.simpleName)
            }
        }

    private companion object {
        const val TAG = "DashboardAuthClient"
    }
}
