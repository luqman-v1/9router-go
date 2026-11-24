package go.ninerouter.app

import android.content.Context
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.asRequestBody
import org.json.JSONObject
import java.io.File
import java.io.IOException

/**
 * Sends a sold gateway to its buyer over Telegram.
 *
 * Telegram rather than a share sheet, because what a sale produces is a
 * credential plus a backup, and a share sheet hands both to whichever app the
 * operator picks by accident. A bot in a chat with the buyer is the delivery
 * that can be verified: the message either arrives or the send reports it did
 * not, and the operator sees which before the buyer does.
 *
 * The token and chat id are the operator's own, entered once in Settings and
 * held in the app's private preferences. Nothing here talks to a 9router
 * server: `api.telegram.org` receives exactly what this class is asked to
 * send, which is a document the operator chose and the caption they wrote.
 */
class TelegramClient(private val prefs: TelegramPrefs) {

    /**
     * Runs the call off the main thread and returns the body.
     *
     * Its own client rather than [ApiClient]'s: this talks to Telegram, which
     * has no gateway token to send and no dashboard base to be relative to.
     */
    private suspend fun execute(request: Request): String = withContext(Dispatchers.IO) {
        client.newCall(request).execute().use { resp ->
            resp.body?.string().orEmpty()
        }
    }

    private val client = OkHttpClient()

    /**
     * Sends [file] with [caption] to the configured chat.
     *
     * The failure is reported rather than swallowed: a sale whose backup never
     * arrived looks identical to a successful one until the buyer opens it, and
     * by then the operator has moved on. [Result] names which of the two
     * halves failed — an unconfigured bot is a Settings problem, a rejected
     * send is a token or chat-id problem — because the two have different fixes.
     */
    suspend fun sendDocument(file: File, caption: String): Result = withRequest {
        val request = Request.Builder()
            .url("$baseUrl/sendDocument")
            .post(
                MultipartBody.Builder()
                    .setType(MultipartBody.FORM)
                    .addFormDataPart("chat_id", prefs.chatId)
                    .addFormDataPart("caption", caption)
                    .addFormDataPart(
                        "document",
                        file.name,
                        file.asRequestBody("application/zip".toMediaType()),
                    )
                    .build(),
            )
            .build()
        JSONObject(execute(request))
    }

    /** Sends a text-only message, for a credential that has no file attached. */
    suspend fun sendMessage(text: String): Result = withRequest {
        val body = JSONObject().apply {
            put("chat_id", prefs.chatId)
            put("text", text)
            put("parse_mode", "HTML")
        }
        val payload: okhttp3.RequestBody =
            body.toString().toRequestBody(MEDIA_JSON)
        val request = Request.Builder()
            .url("$baseUrl/sendMessage")
            .post(payload)
            .build()
        JSONObject(execute(request))
    }

    /**
     * Checks that the token and chat id actually work, before a sale depends on
     * them.
     *
     * `getMe` answers with the bot's own identity, which is the cheapest proof
     * the token is live — and it does not touch the chat, so a wrong chat id
     * still passes here and is caught by the first real send. That split is
     * deliberate: the Settings row reports "bot connected", which is what the
     * token question asks, and a failed send reports the chat problem at the
     * moment it matters.
     */
    suspend fun verify(): Result = withRequest {
        JSONObject(
            execute(Request.Builder().url("$baseUrl/getMe").get().build()),
        )
    }

    private suspend fun withRequest(block: suspend () -> JSONObject): Result {
        if (!prefs.isConfigured) return Result.NotConfigured
        return try {
            val body = block()
            if (body.optBoolean("ok")) Result.Sent else Result.Rejected(body.optString("description", ""))
        } catch (e: IOException) {
            Result.Failed(e.message ?: e.javaClass.simpleName)
        }
    }

    sealed class Result {
        data object Sent : Result()
        data object NotConfigured : Result()
        data class Rejected(val reason: String) : Result()
        data class Failed(val reason: String) : Result()
    }

    companion object {
        /**
         * The production endpoint. Tests point this at a local server so no
         * message ever leaves the device under test.
         */
        @JvmStatic
        var baseUrl: String = "https://api.telegram.org/bot"
    }
}

/** The same JSON media type the gateway client sends. */
private val MEDIA_JSON = "application/json; charset=utf-8".toMediaType()

/** The bot's token and the chat it delivers to. */
class TelegramPrefs(context: Context) {
    private val prefs = context.getSharedPreferences("telegram", Context.MODE_PRIVATE)

    var token: String
        get() = prefs.getString(KEY_TOKEN, "") ?: ""
        set(value) = prefs.edit().putString(KEY_TOKEN, value.trim()).apply()

    var chatId: String
        get() = prefs.getString(KEY_CHAT, "") ?: ""
        set(value) = prefs.edit().putString(KEY_CHAT, value.trim()).apply()

    val isConfigured: Boolean get() = token.isNotEmpty() && chatId.isNotEmpty()

    private companion object {
        const val KEY_TOKEN = "bot_token"
        const val KEY_CHAT = "chat_id"
    }
}
