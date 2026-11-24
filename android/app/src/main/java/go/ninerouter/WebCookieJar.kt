package go.ninerouter.app

import android.webkit.CookieManager
import okhttp3.Cookie
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.CookieJar
import okhttp3.HttpUrl

/**
 * The one cookie store both HTTP clients and the WebView share.
 *
 * OkHttp's default jar keeps cookies in memory, which is fine for a client
 * that never hands them to anything else. It is not fine here: the app signs
 * in over HTTP ([DashboardAuthClient.login]) and then loads the dashboard in
 * a WebView, and a session the WebView cannot see is a login form on a page
 * the operator has already unlocked.
 *
 * [android.webkit.CookieManager] is the WebView's own store, so writing the
 * login cookie through it and reading it back on the next HTTP call keeps the
 * two in step without a second session.
 */
class WebCookieJar : okhttp3.CookieJar {

    private val web: CookieManager = CookieManager.getInstance()

    override fun saveFromResponse(url: HttpUrl, cookies: List<okhttp3.Cookie>) {
        for (cookie in cookies) {
            // setCookie takes a value, not a Cookie, so the attributes have to
            // be rendered by hand. Only the path/domain the server sent are
            // carried, because a bridge that invents its own scope writes a
            // cookie the gateway would not have.
            val value = buildString {
                append(cookie.name).append('=').append(cookie.value)
                if (cookie.path.isNotEmpty()) append("; Path=").append(cookie.path)
                if (cookie.domain.isNotEmpty()) append("; Domain=").append(cookie.domain)
                if (cookie.expiresAt > 0) append("; Max-Age=").append(cookie.expiresAt / 1000)
                if (cookie.secure) append("; Secure")
                if (cookie.httpOnly) append("; HttpOnly")
            }
            web.setCookie(url.toString(), value)
        }
        web.flush()
    }

    override fun loadForRequest(url: HttpUrl): List<okhttp3.Cookie> {
        val raw = web.getCookie(url.toString()) ?: return emptyList()
        return raw.split(';').mapNotNull { piece ->
            val parts = piece.trim().split('=', limit = 2)
            if (parts.size != 2) return@mapNotNull null
            // A Cookie.Builder that cannot name a domain is a cookie that
            // would not be sent back, so the host of the URL is used.
            val builder = okhttp3.Cookie.Builder()
                .name(parts[0])
                .value(parts[1])
                .domain(url.host)
            runCatching { builder.build() }.getOrNull()
        }
    }

    /**
     * Accepts cookies in the WebView's store. Safe with no WebView in the
     * process: `setAcceptCookie` is global, and the third-party variant takes
     * a null WebView to mean "no per-view override" rather than to dereference
     * it — but it is the one call that must not be the first thing a startup
     * path runs, because an old WebView build throws rather than ignoring a
     * null there. Failing quietly is the correct trade: a cookie the WebView
     * would not accept is still a cookie the HTTP client can send.
     */
    fun enable() {
        web.setAcceptCookie(true)
        runCatching { web.setAcceptThirdPartyCookies(null, true) }
        web.flush()
    }

    companion object {
        /**
         * The process-wide jar. Both clients must share one instance or a
         * cookie saved by the login client is invisible to the API client.
         */
        val shared: WebCookieJar by lazy { WebCookieJar().apply { enable() } }
    }
}
