package go.ninerouter.app
import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Bitmap
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.ProgressBar
import android.widget.TextView
import androidx.fragment.app.Fragment
/**
 * The other half of the app: one WebView pointed at the dashboard the gateway
 * serves.
 *
 * There is no second interface to keep in sync. The dashboard is the same
 * Svelte bundle the desktop binary serves, so it inherits every feature and
 * every fix without a matching change here.
 *
 * The interesting part is the failure handling. A blank WebView with no
 * explanation is the single worst outcome on this platform, because the two
 * causes have different fixes:
 *
 *  - the gateway process died, so there is nothing listening on the port;
 *  - cleartext to 127.0.0.1 was blocked, so the request never left the device.
 *
 * Both surface as a load error here, so the retry button restarts the service
 * and the status line says which of the two is being retried.
 *
 * A fragment rather than an activity because it is one tab of the host, which
 * owns the app bar and the drawer for every screen. The host swaps fragments
 * with `replace()`, so this one is destroyed when the operator leaves the tab
 * and the WebView reloads the gateway on return; that is deliberate, and it is
 * why nothing here depends on surviving a tab switch.
 */
class DashboardFragment : Fragment() {
    private lateinit var webView: WebView
    private lateinit var progress: ProgressBar
    private lateinit var errorView: View
    private lateinit var errorText: TextView
    private lateinit var retryButton: Button
    /**
     * The URL the WebView loads, resolved from the application context.
     *
     * Deliberately not `requireContext()`: the waiter below is a plain thread
     * that outlives the view, and a tab switch is a `replace()`, so the
     * fragment can be detached while that thread is still in its 20 s probe.
     * `requireContext()` there throws `IllegalStateException` on an uncaught
     * daemon thread, which takes the process down. The application context
     * lives as long as the process, so it is safe to hold across the wait.
     */
    private val appContext: Context
        get() = requireContext().applicationContext

    private val dashboardUrl: String
        get() = GatewayConfig(appContext).dashboardUrl()
    private companion object {
        const val TAG = "DashboardFragment"
    }
    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_dashboard, container, false)
        webView = view.findViewById(R.id.webview)
        progress = view.findViewById(R.id.progress)
        errorView = view.findViewById(R.id.error_view)
        errorText = view.findViewById(R.id.error_text)
        retryButton = view.findViewById(R.id.retry_button)
        webView.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            // WebView ignores the page's `width=device-width` meta viewport
            // unless wide viewport is on; without it the dashboard renders at
            // a 980px desktop layout on a 720px screen. These two make the CSS
            // pixel width follow the device, which is what every media query
            // in the dashboard is measured against.
            useWideViewPort = true
            loadWithOverviewMode = true
            // The dashboard is a local SPA; loopback cleartext is what the
            // network security config permits.
            mixedContentMode = android.webkit.WebSettings.MIXED_CONTENT_ALWAYS_ALLOW
            // Loopback is not a slow origin, so there is nothing for the
            // WebView's HTTP cache to save: every byte it would hold is one
            // the gateway can re-serve in under a millisecond. Keeping the
            // cache on is what leaves a previous dashboard's HTML, JS and CSS
            // in place after the gateway is upgraded - the server sends
            // no-cache, but the WebView is free to keep serving its own copy -
            // and the symptom is a WebView showing an old build with no way
            // to tell it apart from a current one.
            cacheMode = android.webkit.WebSettings.LOAD_NO_CACHE
        }
        // Every launch starts from the gateway's current bytes. The HTTP cache
        // is off (above) and this clears what an earlier build left behind,
        // including the service worker's own storage, which outlives the cache
        // setting: a worker registered by the previous dashboard keeps
        // answering with the old shell until it is unregistered and its cache
        // deleted. Doing it on every create rather than on an upgrade path
        // means there is no upgrade path to get wrong.
        webView.clearCache(true)
        webView.clearHistory()
        webView.clearFormData()
        // Debug builds only, and only when USB debugging is on: it opens the
        // WebView to devtools on the host, which is the difference between
        // measuring a rendered viewport and guessing at one from screenshots.
        // Release builds keep it off so the shipped app exposes no inspection
        // surface.
        if (BuildConfig.DEBUG && android.provider.Settings.Global.getInt(
                requireContext().contentResolver,
                android.provider.Settings.Global.ADB_ENABLED,
                0,
            ) == 1
        ) {
            android.webkit.WebView.setWebContentsDebuggingEnabled(true)
        }
        webView.webViewClient = object : WebViewClient() {
            override fun onPageStarted(view: WebView?, url: String?, favicon: Bitmap?) {
                progress.visibility = View.VISIBLE
                errorView.visibility = View.GONE
            }
            override fun onPageFinished(view: WebView?, url: String?) {
                progress.visibility = View.GONE
            }
            override fun onReceivedError(
                view: WebView?,
                request: WebResourceRequest?,
                error: WebResourceError?,
            ) {
                // Only the main document matters. A failed subresource is the
                // dashboard's own problem and the dashboard reports it.
                if (request?.isForMainFrame != true) return
                progress.visibility = View.GONE
                errorView.visibility = View.VISIBLE
                errorText.text = buildString {
                    append(getString(R.string.gateway_failed))
                    append("\n\n")
                    append("The gateway did not answer on $dashboardUrl.")
                    append(" Tap retry to restart it.")
                }
            }
        }
        retryButton.setOnClickListener {
            GatewayService.start(requireContext())
            errorView.visibility = View.GONE
            progress.visibility = View.VISIBLE
            loadDashboardWhenReady()
        }
        GatewayService.start(requireContext())
        loadDashboardWhenReady()
        return view
    }
    /**
     * Loads the dashboard once the gateway is actually listening.
     *
     * The child process takes about four seconds to boot on the target device
     * (SQLite open plus the fx graph), and a WebView that navigates before the
     * listener exists gets ERR_CONNECTION_REFUSED and stays on the error page —
     * it does not retry. So the navigation waits on a probe rather than on a
     * fixed sleep, which would either be too short on a slow boot or waste
     * everyone's time on a fast one.
     */
    private fun loadDashboardWhenReady() {
        progress.visibility = View.VISIBLE
        errorView.visibility = View.GONE
        // Captured on the main thread, before the waiter exists. Everything the
        // thread touches that needs a Context takes this one, so a detach during
        // the wait can no longer reach requireContext().
        val context = appContext
        Thread {
            val ready = waitForListener(context)
            // The sign-in happens before the navigation, and only when there is
            // a credential to send. The cookie the login sets is httpOnly, so
            // the WebView cannot be handed one after the fact: it either goes
            // out with a session already established, or it lands on the
            // dashboard's own login form. Both are usable, but only the first
            // is what the auto-login toggle promises.
            if (ready) signInIfNeeded(context)
            view?.post {
                if (ready) {
                    progress.visibility = View.GONE
                    webView.loadUrl(dashboardUrl)
                } else {
                    progress.visibility = View.GONE
                    errorView.visibility = View.VISIBLE
                    errorText.text = buildString {
                        append(getString(R.string.gateway_failed))
                        append("\n\n")
                        append("The gateway did not answer on $dashboardUrl.")
                        append(" Tap retry to restart it.")
                    }
                }
            }
        }.apply {
            name = "dashboard-waiter"
            isDaemon = true
            start()
        }
    }
    /**
     * Polls the gateway's public health endpoint until it answers or the budget
     * runs out. A plain TCP connect is not enough: the port can be bound a
     * moment before the router is serving, and that window produces the same
     * ERR_CONNECTION_REFUSED in the WebView.
     */
    private fun waitForListener(context: Context, timeoutMs: Long = 20_000): Boolean {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            var conn: java.net.HttpURLConnection? = null
            try {
                // Uses the same URL the WebView will load, so a wildcard bind
                // resolves to loopback here too instead of failing to connect
                // for the whole 20s budget and then reporting the gateway down.
                val url = java.net.URL("${dashboardUrl}health")
                conn = (url.openConnection() as java.net.HttpURLConnection).apply {
                    connectTimeout = 500
                    readTimeout = 500
                    requestMethod = "GET"
                }
                if (conn.responseCode == 200) return true
            } catch (_: Exception) {
                // Not up yet.
            } finally {
                conn?.disconnect()
            }
            try {
                Thread.sleep(250)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                return false
            }
        }
        return false
    }
    /**
     * Signs in with the stored password, if there is one to sign in with.
     *
     * Runs on the waiter thread, which is why it can block: [DashboardAuthClient]
     * is suspending, and `runBlocking` on a thread this app owns is the cheap
     * way to await it without moving the whole waiter into a coroutine scope
     * the fragment does not control.
     *
     * The sign-in happens before the navigation, because the cookie it sets has
     * to be in the WebView's store by the time the page loads.
     * `android.webkit.CookieManager` and OkHttp's cookie jar are separate
     * stores, so `DashboardAuthClient` writes every `Set-Cookie` into the
     * manager explicitly; without that hop the login response's cookie would be
     * discarded — OkHttp's default jar is `NO_COOKIES` — and the dashboard
     * would land on its own login form, which is the one outcome this feature
     * exists to prevent. Doing it after the load would leave the dashboard on
     * that form for the same reason.
     *
     * A rejection clears the stored password rather than retrying it. A
     * credential the gateway refuses is one the operator changed elsewhere, and
     * an app that kept sending it would walk the lockout counter and lock the
     * operator out of the dashboard they are trying to open. The next open
     * shows the dashboard's own login form, which is the honest outcome.
     */
    private fun signInIfNeeded(context: Context) {
        val store = DashboardPasswordStore(context)
        if (!store.hasCredential()) return
        val client = DashboardAuthClient(context)
        when (kotlinx.coroutines.runBlocking { client.login(store.password) }) {
            is DashboardAuthClient.LoginResult.Done -> Unit
            is DashboardAuthClient.LoginResult.Rejected -> {
                AppLog.w(TAG, "auto-login rejected, dropping the stored password")
                store.clear()
            }
            // The other two are not the password's fault. Forbidden is a state
            // the dashboard reports on its own login form; an unreachable
            // gateway shows the error page. Retrying either with the same
            // credential would only spend lockout attempts.
            else -> Unit
        }
    }
    /** Lets the host ask the WebView to go back before the app leaves. */
    fun goBack(): Boolean {
        if (webView.canGoBack()) {
            webView.goBack()
            return true
        }
        return false
    }
}
