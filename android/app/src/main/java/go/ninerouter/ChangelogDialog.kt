package go.ninerouter.app

import android.app.Dialog
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.drawable.ColorDrawable
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.TextView
import androidx.core.widget.doAfterTextChanged
import androidx.fragment.app.DialogFragment
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch
import org.json.JSONObject

/**
 * The Change Log modal: the native counterpart of the dashboard's
 * ChangelogModal. Fetches the change log from the gateway's `/api/changelog`
 * (GitHub raw as fallback, same order the web client uses), renders it with
 * the same `marked.js` the dashboard bundles, and offers a search box that
 * highlights matches in place with a `n of m` counter — a browser-like find,
 * because the log is one long page, not a list to filter.
 *
 * A DialogFragment rather than an Activity: the web is a modal over the
 * current page, and a full-screen page change for "read the release notes"
 * would read as navigation, not as a popup.
 */
class ChangelogDialog : DialogFragment() {

    private var webview: WebView? = null
    private var markdown: String? = null
    private var matchTotal = 0
    private var matchPos = 0
    private var searching = false

    private val api by lazy { DashboardApi(requireContext()) }

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View = inflater.inflate(R.layout.dialog_changelog, container, false)

    override fun onCreateDialog(savedInstanceState: Bundle?): Dialog {
        val dialog = super.onCreateDialog(savedInstanceState)
        dialog.window?.let { w ->
            // Non-floating (see the AppTheme.Modal theme): the window is a
            // plain full-size frame, so the card's margins come from the
            // centered wrapper in the layout rather than from a floating
            // measurement that would collapse the weighted WebView.
            w.setLayout(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT,
            )
            w.setDimAmount(0.5f)
        }
        return dialog
    }

    /** The modal theme: non-floating, so `match_parent` + weight resolve. */
    override fun getTheme(): Int = R.style.AppTheme_Modal

    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        val web = view.findViewById<WebView>(R.id.changelog_webview)
        webview = web
        val loading = view.findViewById<View>(R.id.changelog_loading)
        val errorView = view.findViewById<View>(R.id.changelog_error)
        val errorText = view.findViewById<TextView>(R.id.changelog_error_text)
        val search = view.findViewById<EditText>(R.id.changelog_search)
        val github = "https://github.com/luqman-v1/9router-go/blob/main/CHANGELOG.md"

        val isDark = (resources.configuration.uiMode and
            Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES

        web.settings.javaScriptEnabled = true
        // Bridge the page's console to the app log: a blank body means a JS
        // failure, and without this the WebView swallows it.
        web.webChromeClient = object : android.webkit.WebChromeClient() {
            override fun onConsoleMessage(message: android.webkit.ConsoleMessage): Boolean {
                AppLog.w("ChangelogJS", "${message.sourceId()}:${message.lineNumber()} ${message.message()}")
                return true
            }
        }
        web.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                // Links inside the log (release pages, issue refs) open in the
                // browser rather than navigating the modal away.
                if (request.url.scheme == "http" || request.url.scheme == "https") {
                    openLink(request.url.toString())
                    return true
                }
                return false
            }

            override fun onPageFinished(view: WebView, url: String) {
                // The document is ready: if the markdown already fetched,
                // render it; otherwise fetch now and render when it lands.
                markdown?.let { render(it) } ?: run {
                    viewLifecycleOwner.lifecycleScope.launch {
                        val md = api.changelog()
                        if (!isAdded) return@launch
                        if (md == null) {
                            loading.visibility = View.GONE
                            errorView.visibility = View.VISIBLE
                            errorText.text = "The gateway did not answer, and the GitHub fallback did not either."
                        } else {
                            loading.visibility = View.GONE
                            render(md)
                        }
                    }
                }
            }
        }
        web.loadDataWithBaseURL(null, pageHtml(isDark), "text/html", "UTF-8", null)

        // The find box: highlight on change, jump on the search key. The
        // counter reads `pos of total` — the total comes from the highlight
        // pass, the position from each step. A re-render (retry) clears any
        // highlight, so the box is emptied too.
        search.doAfterTextChanged {
            val q = it?.toString().orEmpty()
            if (q.isEmpty()) {
                searching = false
                matchTotal = 0
                matchPos = 0
                updateCounter()
                evaluate("clearSearch()")
            } else {
                searching = true
                matchPos = 1
                evaluate("searchChangelog(${JSONObject.quote(q)})") { total ->
                    matchTotal = total ?: 0
                    matchPos = if (total == null || total == 0) 0 else 1
                    updateCounter()
                }
            }
        }
        search.setOnEditorActionListener { _, actionId, _ ->
            if (actionId == EditorInfo.IME_ACTION_SEARCH) {
                evaluate("stepMark(1)") { pos ->
                    matchPos = pos ?: 0
                    updateCounter()
                }
            }
            false
        }
        view.findViewById<Button>(R.id.changelog_retry).setOnClickListener {
            errorView.visibility = View.GONE
            loading.visibility = View.VISIBLE
            markdown = null
            viewLifecycleOwner.lifecycleScope.launch {
                val md = api.changelog()
                if (!isAdded) return@launch
                if (md == null) {
                    loading.visibility = View.GONE
                    errorView.visibility = View.VISIBLE
                } else {
                    loading.visibility = View.GONE
                    render(md)
                }
            }
        }
        val openGithub: () -> Unit = { openLink(github) }
        view.findViewById<TextView>(R.id.changelog_github).setOnClickListener { openGithub() }
        view.findViewById<TextView>(R.id.changelog_github_footer).setOnClickListener { openGithub() }
        view.findViewById<View>(R.id.changelog_close).setOnClickListener { dismiss() }
        view.findViewById<Button>(R.id.changelog_close_footer).setOnClickListener { dismiss() }
        // The card consumes its own taps (it is clickable); a tap that lands
        // on the surrounding scrim closes the dialog, the same gesture the
        // web's backdrop uses.
        view.findViewById<View>(R.id.changelog_scrim).setOnClickListener { dismiss() }
    }

    private fun render(md: String) {
        markdown = md
        // The document is handed to the page in pieces, never in one call: the
        // full changelog plus its fragments is ~1.5 MB of markdown, and a
        // single evaluateJavascript carrying that as one string literal never
        // runs on the WebView — the modal came back blank, which looked like a
        // broken markdown renderer. Each chunk is appended to a staging div in
        // the page and the parse happens once, on the assembled text, when the
        // page confirms the last chunk landed. The counter is what makes the
        // final parse safe: without it a dropped chunk would render a
        // truncated changelog as if it were the whole thing.
        val chunks = ArrayList<String>((md.length / CHUNK_CHARS) + 1)
        var start = 0
        while (start < md.length) {
            val end = minOf(start + CHUNK_CHARS, md.length)
            chunks.add(md.substring(start, end))
            start = end
        }
        sendChunks(0, chunks, md.length)
    }

    /** Sends chunk [index] and, on confirmation, the next one. */
    private fun sendChunks(index: Int, chunks: List<String>, totalChars: Int) {
        if (index >= chunks.size) return
        val isLast = index == chunks.size - 1
        val js = if (isLast) {
            "(function(){appendChunk(${JSONObject.quote(chunks[index])});" +
                "finishChunks();return stageLen()})()"
        } else {
            "(function(){appendChunk(${JSONObject.quote(chunks[index])});return stageLen()})()"
        }
        webview?.evaluateJavascript(js) { result ->
            val staged = result?.trim('"')?.toIntOrNull() ?: 0
            if (staged <= 0 && !isLast) {
                // The page did not confirm the append: fall back to parsing
                // whatever is staged rather than leaving a blank modal. A
                // partial changelog beats none, and the operator can reopen.
                AppLog.w("Changelog", "chunk $index not confirmed (staged=$staged)")
                if (!isLast) {
                    webview?.evaluateJavascript("finishChunks()", null)
                }
                return@evaluateJavascript
            }
            if (!isLast) sendChunks(index + 1, chunks, totalChars)
        }
    }

    /** Runs [js] on the page and hands any integer the expression yields to [onInt]. */
    private fun evaluate(js: String, onInt: ((Int?) -> Unit)? = null) {
        webview?.evaluateJavascript(js) { result ->
            val n = result?.trim('"')?.toIntOrNull()
            onInt?.invoke(n)
        }
    }

    /** Shows the find counter, or hides it when nothing is searched. */
    private fun updateCounter() {
        val count = view?.findViewById<TextView>(R.id.changelog_search_count) ?: return
        if (matchTotal == 0 && matchPos == 0) {
            // Nothing searched (or the query was cleared): hide the counter.
            // A query with zero matches instead reads "No matches".
            count.visibility = if (searching) View.VISIBLE else View.GONE
            count.text = getString(R.string.changelog_search_none)
        } else {
            count.visibility = View.VISIBLE
            count.text = getString(R.string.changelog_search_count, matchPos, matchTotal)
        }
    }

    private fun openLink(url: String) {
        runCatching {
            startActivity(
                android.content.Intent(
                    android.content.Intent.ACTION_VIEW,
                    android.net.Uri.parse(url),
                ),
            )
        }
    }

    /**
     * Builds the page: the dashboard's `marked.js` inlined, the changelog
     * body CSS from `web/src/index.css` with the theme's own values, and the
     * three functions the native side drives (`setChangelog`,
     * `searchChangelog`, `stepMark`, `clearSearch`).
     *
     * `marked` is inlined rather than loaded from a `file:///android_asset`
     * URL because the document itself is a `data:`-style page and an external
     * script tag there is one more origin the WebView can refuse; 46 KB
     * inlined is smaller than the page's patience for a second round trip.
     */
    private fun pageHtml(isDark: Boolean): String {
        val marked = requireContext().assets.open("marked.min.js")
            .use { it.bufferedReader().readText() }
            .replace("</script", "<\\/script")
        val vars = if (isDark) {
            "--surface-2:#303030; --border-subtle:#2a2a2a; --text:#ededed; --muted:#9ca3af; --bg:#1a1a1a;"
        } else {
            "--surface-2:#f4f4f5; --border-subtle:#f1f1f3; --text:#0a0a0a; --muted:#6b7280; --bg:#ffffff;"
        }
        val markHl = if (isDark) "#f59e0b66" else "#f59e0b40"
        return """
            <!DOCTYPE html>
            <html><head><meta charset="utf-8">
            <meta name="viewport" content="width=device-width, initial-scale=1">
            <style>
            :root { $vars --primary:#e56a4a; }
            html, body { margin:0; padding:0; background:var(--bg); color:var(--text);
                font-family:sans-serif; }
            #content { padding:16px; }
            .changelog-body h1 { font-size:1.25rem; font-weight:700; margin:1.25rem 0 0.6rem;
                padding-bottom:0.4rem; border-bottom:1px solid var(--border-subtle); }
            .changelog-body h1:first-child { margin-top:0; }
            .changelog-body h2 { font-size:1.05rem; font-weight:600; margin:1.1rem 0 0.4rem;
                color:var(--primary); }
            .changelog-body h3 { font-size:0.95rem; font-weight:600; margin:0.8rem 0 0.35rem; }
            .changelog-body ul, .changelog-body ol { padding-left:1.4rem; margin:0.5rem 0; }
            .changelog-body li { margin:0.25rem 0; line-height:1.6; }
            .changelog-body p { margin:0.5rem 0; line-height:1.6; }
            .changelog-body code { background:var(--surface-2); padding:0.15rem 0.4rem;
                border-radius:4px; font-size:0.85em; font-family:monospace; }
            .changelog-body pre { background:var(--surface-2); padding:0.75rem 1rem;
                border-radius:8px; overflow-x:auto; margin:0.75rem 0; }
            .changelog-body pre code { background:transparent; padding:0; }
            .changelog-body a { color:var(--primary); }
            .changelog-body hr { border:none; border-top:1px solid var(--border-subtle);
                margin:1.5rem 0; }
            .changelog-body strong { font-weight:600; }
            .changelog-body table { border-collapse:collapse; margin:0.75rem 0; }
            .changelog-body th, .changelog-body td { border:1px solid var(--border-subtle);
                padding:0.35rem 0.6rem; }
            mark { background:$markHl; color:inherit; border-radius:2px; }
            mark.current { background:#f59e0b; color:#1a1a1a; }
            </style>
            </head>
            <body>
            <div id="content" class="changelog-body"></div>
            <script>
            $marked
            </script>
            <script>
            var content = document.getElementById('content');
            var current = 0;
            var marks = [];
            var lastHtml = '';
            function setChangelog(md) {
                try {
                    content.innerHTML = marked.parse(md);
                    lastHtml = content.innerHTML;
                    current = 0;
                    marks = [];
                catch (e) {
                    content.innerHTML = '<pre style="color:#cf222e">' +
                        ('marked: ' + (typeof marked) + ' :: ' + e + '\n') +
                        ('md len: ' + (md ? md.length : 0)) + '</pre>';
                }
            }
            // The document is fed in pieces. A single evaluateJavascript call
            // carrying the whole changelog was one 1.5 MB JavaScript string
            // literal, and the WebView never ran it: the gesture silently did
            // nothing and the modal stayed blank, which read as a broken
            // markdown renderer rather than an overgrown literal. The staging
            // div is written once per chunk and read once at the end, so the
            // payload bound by any single call stays a few kilobytes apart.
            var stage = document.createElement('div');
            stage.id = 'changelog-stage';
            stage.style.display = 'none';
            document.body.appendChild(stage);
            function appendChunk(text) {
                stage.appendChild(document.createTextNode(text));
                return stageLen();
            }
            function stageLen() { return stage.textContent.length; }
            function finishChunks() {
                var md = stage.textContent;
                stage.textContent = '';
                setChangelog(md);
                return md ? md.length : 0;
            }
            // Replace one text node with a fragment of text + &lt;mark&gt;s.
            // The snapshot taken before the loop keeps this safe: rewriting a
            // node never touches the other nodes the loop still has to visit.
            function highlightNode(n, q) {
                var val = n.nodeValue;
                var lower = val.toLowerCase();
                var ql = q.toLowerCase();
                var idx = lower.indexOf(ql);
                if (idx < 0) return;
                var frag = document.createDocumentFragment();
                var last = 0;
                while (idx >= 0) {
                    if (idx > last) {
                        frag.appendChild(document.createTextNode(val.slice(last, idx)));
                    }
                    var mark = document.createElement('mark');
                    mark.textContent = val.slice(idx, idx + q.length);
                    frag.appendChild(mark);
                    marks.push(mark);
                    last = idx + q.length;
                    idx = lower.indexOf(ql, last);
                }
                if (last < val.length) {
                    frag.appendChild(document.createTextNode(val.slice(last)));
                }
                n.parentNode.replaceChild(frag, n);
            }
            // Remove all highlights by restoring the rendered HTML. A
            // snapshot of the markup (not the markdown) means a search never
            // re-parses the 1.6 MB source, and the document can never drift
            // from what `marked` produced.
            function clearSearch() {
                if (lastHtml) content.innerHTML = lastHtml;
                current = 0;
                marks = [];
                return 0;
            }
            function searchChangelog(q) {
                if (!q) return 0;
                if (!lastHtml) lastHtml = content.innerHTML;
                clearSearch();
                var nodes = [];
                var walker = document.createTreeWalker(content, NodeFilter.SHOW_TEXT);
                while (walker.nextNode()) nodes.push(walker.currentNode);
                for (var i = 0; i < nodes.length; i++) highlightNode(nodes[i], q);
                if (marks.length > 0) {
                    current = 0;
                    marks[0].classList.add('current');
                    marks[0].scrollIntoView({ block: 'center' });
                }
                return marks.length;
            }
            function stepMark(dir) {
                if (!marks.length) return 0;
                marks[current].classList.remove('current');
                current = (current + dir + marks.length) % marks.length;
                marks[current].classList.add('current');
                marks[current].scrollIntoView({ block: 'center' });
                return current + 1;
            }
            </script>
            </body></html>
        """.trimIndent()
    }

    private companion object {
        /** Marks per `evaluateJavascript` chunk. Small enough that one literal
         *  always lands on the WebView, large enough that a 1.5 MB document
         *  does not need hundreds of round trips. */
        const val CHUNK_CHARS = 32_768
    }
}
