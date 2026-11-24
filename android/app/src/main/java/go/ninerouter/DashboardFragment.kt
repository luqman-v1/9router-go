package go.ninerouter.app

import android.annotation.SuppressLint
import android.graphics.Bitmap
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.ImageView
import android.widget.ProgressBar
import android.widget.TextView
import androidx.fragment.app.Fragment

/**
 * The full-screen dashboard: one WebView pointed at the gateway's Svelte
 * bundle, with a browser bar at the bottom (back / forward / URL / App).
 *
 * The dashboard is the same Svelte bundle the desktop binary serves, so it
 * inherits every feature without a matching change here.
 *
 * Navigation model:
 * - Back / Forward walk the WebView's own history (the dashboard uses
 *   pushState, so each page push is a history entry).
 * - The URL field is two-way: it shows the current URL and accepts a
 *   typed URL (Enter navigates).
 * - The App button calls [onExitListener] to return to the native app.
 * - The last URL is remembered in a companion object, so reopening the
 *   dashboard restores the previous page rather than the home view.
 */
class DashboardFragment : Fragment() {

    private lateinit var webView: WebView
    private lateinit var progress: ProgressBar
    private lateinit var errorView: View
    private lateinit var errorText: TextView
    private lateinit var retryButton: Button
    private lateinit var dashBack: ImageView
    private lateinit var dashForward: ImageView
    private lateinit var dashUrl: EditText
    private lateinit var dashAppBtn: TextView

    var onExitListener: (() -> Unit)? = null

    private val dashboardUrl: String
        get() = GatewayConfig(requireContext()).dashboardUrl()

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
        dashBack = view.findViewById(R.id.dash_back)
        dashForward = view.findViewById(R.id.dash_forward)
        dashUrl = view.findViewById(R.id.dash_url_input)
        dashAppBtn = view.findViewById(R.id.dash_app_btn)

        setupWebView(view)
        setupBrowserBar(view)

        GatewayService.start(requireContext())
        loadDashboardWhenReady()
        return view
    }

    // ── WebView ─────────────────────────────────────────────────────────

    @SuppressLint("SetJavaScriptEnabled")
    private fun setupWebView(view: View) {
        webView.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            useWideViewPort = true
            loadWithOverviewMode = true
            mixedContentMode = android.webkit.WebSettings.MIXED_CONTENT_ALWAYS_ALLOW
            cacheMode = android.webkit.WebSettings.LOAD_NO_CACHE
        }
        webView.clearCache(true)
        webView.clearHistory()
        webView.clearFormData()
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
                url?.let {
                    dashUrl.setText(it)
                    dashUrl.setSelection(it.length)
                    saveLastUrl(it)
                }
                syncNavButtons()
            }

            override fun onReceivedError(
                view: WebView?,
                request: WebResourceRequest?,
                error: WebResourceError?,
            ) {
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
    }

    // ── Browser bar ─────────────────────────────────────────────────────

    private fun setupBrowserBar(view: View) {
        dashBack.setOnClickListener {
            if (webView.canGoBack()) webView.goBack()
        }
        dashForward.setOnClickListener {
            if (webView.canGoForward()) webView.goForward()
        }
        dashUrl.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_GO) {
                navigateFromInput()
            }
            true
        }
        dashAppBtn.setOnClickListener { onExitListener?.invoke() }
    }

    private fun navigateFromInput() {
        val input = dashUrl.text.toString().trim()
        if (input.isEmpty()) return
        val url = if (input.startsWith("http://") || input.startsWith("https://")) input
        else "${dashboardUrl}$input"
        dashUrl.clearFocus()
        hideKeyboard()
        webView.loadUrl(url)
    }

    private fun syncNavButtons() {
        val alpha = if (webView.canGoBack()) 1f else 0.3f
        dashBack.alpha = alpha
        dashBack.isEnabled = webView.canGoBack()
        val alphaF = if (webView.canGoForward()) 1f else 0.3f
        dashForward.alpha = alphaF
        dashForward.isEnabled = webView.canGoForward()
    }

    private fun hideKeyboard() {
        val imm = requireContext().getSystemService(android.content.Context.INPUT_METHOD_SERVICE)
            as? InputMethodManager
        imm?.hideSoftInputFromWindow(dashUrl.windowToken, 0)
    }

    // ── Loading ─────────────────────────────────────────────────────────

    private fun loadDashboardWhenReady() {
        progress.visibility = View.VISIBLE
        errorView.visibility = View.GONE
        val target = lastUrl ?: dashboardUrl
        Thread {
            val ready = waitForListener()
            if (ready) signInIfNeeded()
            view?.post {
                if (ready) {
                    progress.visibility = View.GONE
                    webView.loadUrl(target)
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

    private fun waitForListener(timeoutMs: Long = 20_000): Boolean {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            var conn: java.net.HttpURLConnection? = null
            try {
                val url = java.net.URL("${dashboardUrl}health")
                conn = (url.openConnection() as java.net.HttpURLConnection).apply {
                    connectTimeout = 500
                    readTimeout = 500
                    requestMethod = "GET"
                }
                if (conn.responseCode == 200) return true
            } catch (_: Exception) {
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

    private fun signInIfNeeded() {
        val store = DashboardPasswordStore(requireContext())
        if (!store.hasCredential()) return
        val client = DashboardAuthClient(requireContext())
        when (kotlinx.coroutines.runBlocking { client.login(store.password) }) {
            is DashboardAuthClient.LoginResult.Done -> Unit
            is DashboardAuthClient.LoginResult.Rejected -> {
                AppLog.w(TAG, "auto-login rejected, dropping the stored password")
                store.clear()
            }
            else -> Unit
        }
    }

    // ── Navigation ──────────────────────────────────────────────────────

    fun goBack(): Boolean {
        if (webView.canGoBack()) {
            webView.goBack()
            return true
        }
        return false
    }

    override fun onPause() {
        super.onPause()
        webView.url?.let { saveLastUrl(it) }
    }

    private fun saveLastUrl(url: String) {
        lastUrl = url
        requireContext()
            .getSharedPreferences("dashboard", android.content.Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_LAST_URL, url)
            .apply()
    }

    companion object {
        const val TAG = "DashboardFragment"
        private const val KEY_LAST_URL = "last_url"
        var lastUrl: String? = null
            private set

        fun clearLastUrl(context: android.content.Context) {
            lastUrl = null
            context.getSharedPreferences("dashboard", android.content.Context.MODE_PRIVATE)
                .edit().remove(KEY_LAST_URL).apply()
        }
    }
}
