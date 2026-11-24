package go.ninerouter.app

import android.content.Context
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.util.concurrent.TimeUnit

/**
 * The mapping that makes a sold URL keep working.
 *
 * A quick tunnel's `*.trycloudflare.com` hostname rotates on every reconnect.
 * A buyer's saved address is `https://r<shortId>.abc-tunnel.us`, and this is
 * what tells the `abc-tunnel.us` worker which tunnel URL that shortId currently
 * points at. Without it the worker has no mapping, the public URL resolves to
 * nothing, and a buyer holds a credential to a dead address.
 *
 * It is deliberately an HTTP call and not part of the tunnel process itself:
 * the worker is the one place a rotation has to reach, and it has to be reached
 * from wherever the rotation was noticed — including after a reconnect the app
 * did not initiate.
 *
 * Failing is loud and non-destructive. A registration that fails does not stop
 * a tunnel from running; it stops a buyer's *saved address* from working, which
 * is why the caller is told rather than the failure being swallowed.
 */
object TunnelRegistry {

    private val client = OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(10, TimeUnit.SECONDS)
        .build()

    private val JSON = "application/json; charset=utf-8".toMediaType()

    /**
     * Points [shortId] at [tunnelUrl].
     *
     * `POST https://abc-tunnel.us/api/tunnel/register` with
     * `{"shortId": ..., "tunnelUrl": ...}` — the same endpoint and body the
     * gateway binary registers to, so either side may own the mapping without
     * the other side's registrations being lost or double-counted.
     */
    suspend fun register(shortId: String, tunnelUrl: String): Boolean =
        withContext(Dispatchers.IO) {
            if (shortId.isEmpty() || tunnelUrl.isEmpty()) return@withContext false
            val body = JSONObject().apply {
                put("shortId", shortId)
                put("tunnelUrl", tunnelUrl)
            }
            runCatching {
                val request = Request.Builder()
                    .url(TunnelModel.WORKER_BASE_URL + "/api/tunnel/register")
                    .post(body.toString().toRequestBody(JSON))
                    .build()
                client.newCall(request).execute().use { it.isSuccessful }
            }.onFailure {
                AppLog.w("Tunnel", "worker register failed for $shortId: ${it.message}")
            }.getOrDefault(false)
        }

    /** The blocking form, for the gateway launch thread that has no coroutine scope. */
    fun registerBlocking(shortId: String, tunnelUrl: String): Boolean =
        kotlinx.coroutines.runBlocking { register(shortId, tunnelUrl) }

    /** Asks the worker what [shortId] currently points at, or null when it cannot. */
    suspend fun resolve(shortId: String): String? = withContext(Dispatchers.IO) {
        if (shortId.isEmpty()) return@withContext null
        runCatching {
            val request = Request.Builder()
                .url("${TunnelModel.WORKER_BASE_URL}/api/tunnel/$shortId")
                .build()
            client.newCall(request).execute().use { response ->
                if (!response.isSuccessful) return@use null
                val text = response.body?.string().orEmpty()
                if (text.isEmpty()) null
                else JSONObject(text).optString("tunnelUrl").ifEmpty { null }
            }
        }.getOrNull()
    }
}

/**
 * The public base URL a buyer is given, and nothing about the phone they buy
 * from.
 *
 * This is the point of the whole tunnel: the address is the `abc-tunnel.us`
 * shortId, so a sale survives the phone's IP changing, the phone sleeping, and
 * the operator moving house. A `http://<lan-ip>:<port>` address would break on
 * all three, which is why the two kinds of sale both hand out this one.
 */
class TunnelBaseUrl(private val context: Context) {

    /**
     * The stable base URL for an instance, minting an identity if it has none.
     *
     * The gateway's own shortId is adopted when it has one, so a device that
     * has been selling through the stock dashboard keeps selling through the
     * same addresses rather than announcing new ones.
     */
    fun baseUrl(dataDir: String, instanceId: String): String {
        val existing = TunnelModelConfig(context).tunnel(dataDir)
        val model = existing ?: run {
            val fresh = TunnelModel(TunnelModel.generateShortId())
            TunnelModelConfig(context).save(dataDir, fresh)
            fresh
        }
        return model.publicUrl
    }
}