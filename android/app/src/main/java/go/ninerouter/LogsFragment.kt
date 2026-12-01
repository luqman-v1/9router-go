package go.ninerouter.app
import android.content.Intent
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.LayoutInflater
import android.view.Menu
import android.view.MenuInflater
import android.view.MenuItem
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AlertDialog
import androidx.fragment.app.Fragment
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import com.google.android.material.tabs.TabLayout
import com.google.android.material.tabs.TabLayoutMediator
import java.io.File
import java.io.IOException
/**
 * Shows the two logs side by side, one tab each.
 *
 * This exists because the gateway's own output is the only diagnosis that is
 * always available: when a request fails and the dashboard gives no reason, the
 * line the gateway wrote about it is the answer. Today that file is reachable
 * only over `adb run-as`, which means the operator cannot read the log of a
 * gateway they are trying to fix on the same phone.
 *
 * Two logs, not one. The gateway writes `gateway.log` through the JVM's own
 * redirect; the app writes `app.log` through [AppLog]. They answer different
 * questions - "why did that request fail" against "why did the app fail to
 * reach the gateway" - and mixing them in one list means an operator reading
 * the gateway's failure also reads a hundred lines of the app's own housekeeping.
 * [LogTab] names which file a page reads, and everything else here is written
 * against that enum rather than against the file, so a third log is a new enum
 * entry and nothing else.
 *
 * Each page reads off the main thread and in full on each refresh, which is
 * bounded by [LogReader]: the read is capped at the last 128 KiB, so a phone
 * pays for one small read rather than a scan of a file that grows without
 * limit. Auto-refresh is deliberately absent - a poll here would be a background
 * wake on a device whose gateway is usually idle.
 *
 * Four actions live in the host's app bar rather than in the page. Export and
 * share are what the log is *for*: a line an operator cannot get out of the
 * phone is a line that only helps the person holding the phone, and the person
 * holding the phone is the one who already read it. Clear is the destructive
 * one, so it is the last item in the menu and it confirms first - see
 * [confirmClear]. All four act on the tab the operator is looking at, because
 * a clear that emptied the other file would be a surprise.
 *
 * The app bar belongs to the host now, so the menu is contributed from here
 * with the fragment menu API: it appears while this fragment is the one
 * showing and disappears with it, which is the same visibility the activity's
 * own toolbar used to get by being created with it.
 */
class LogsFragment : Fragment() {
    /** The main-thread hop every filesystem result comes back on. */
    private val mainHandler = Handler(Looper.getMainLooper())
    private lateinit var tabs: TabLayout
    private lateinit var pager: ViewPager2
    private lateinit var adapter: LogPagerAdapter
    /** Which log the actions act on, read at the moment the action is taken. */
    private val activeTab: LogTab
        get() = LogTab.entries[pager.currentItem]
    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_logs, container, false)
        tabs = view.findViewById(R.id.log_tabs)
        pager = view.findViewById(R.id.log_pager)
        adapter = LogPagerAdapter(this)
        pager.adapter = adapter
        // The mediator owns the tab strip's labels and the pager's selection in
        // one place, so a swipe and a tap cannot disagree about which log is
        // showing - which is what a hand-written listener pair eventually does.
        TabLayoutMediator(tabs, pager) { tab, position ->
            tab.setText(LogTab.entries[position].labelRes)
        }.attach()
        return view
    }
    /**
     * The app bar's menu. Every action reads [activeTab] first, so the verb
     * applies to the log the operator is looking at.
     */
    private fun onLogMenuItem(item: MenuItem): Boolean =
        when (item.itemId) {
            R.id.action_log_refresh -> {
                refreshActivePage()
                true
            }
            R.id.action_log_export -> {
                exportLog(activeTab)
                true
            }
            R.id.action_log_share -> {
                shareLog(activeTab)
                true
            }
            R.id.action_log_clear -> {
                confirmClear(activeTab)
                true
            }
            else -> false
        }
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setHasOptionsMenu(true)
    }
    override fun onCreateOptionsMenu(menu: Menu, inflater: MenuInflater) {
        inflater.inflate(R.menu.log_menu, menu)
    }
    override fun onOptionsItemSelected(item: MenuItem): Boolean = onLogMenuItem(item)
    /**
     * Re-reads the page that is showing.
     *
     * The holder is found rather than cached: a refresh asked for between two
     * page changes would otherwise write into the page the operator just left.
     * Finding nothing is not an error - the page may not be laid out yet on the
     * first call - and the refresh button on the page itself covers that case.
     */
    private fun refreshActivePage() {
        val position = pager.currentItem
        val holder = (pager.getChildAt(0) as? RecyclerView)
            ?.findViewHolderForAdapterPosition(position) as? LogPageHolder
        holder?.showLog(requireContext().filesDir)
    }
    /**
     * Writes the raw log out to a file the operator can pick up.
     *
     * The whole file, not the rendered tail: an export is for reading later on
     * something bigger than a phone, and the tail is the part this screen
     * already shows. The file lands in the app's own cache directory, which
     * needs no permission and is where a share is supposed to read from.
     */
    private fun exportLog(tab: LogTab) {
        val source = tab.file(requireContext().filesDir)
        if (!source.isFile || source.length() == 0L) {
            Toast.makeText(requireContext(), tab.exportEmptyRes, Toast.LENGTH_LONG).show()
            return
        }
        val target = File(requireContext().externalCacheDir ?: requireContext().cacheDir, tab.exportName)
        Thread {
            val error = try {
                // Streamed a line at a time, not read whole: `gateway.log` is
                // unbounded by design, so an install that has been running for
                // months would be a full-file read in memory on a phone. The
                // redaction still applies — the exported file leaves the app the
                // same way a share does, and a credential in a saved log is the
                // same disclosure as one pasted into a chat.
                source.bufferedReader().use { reader ->
                    target.bufferedWriter().use { writer ->
                        reader.forEachLine { line ->
                            writer.write(LogRedactor.redact(line))
                            writer.newLine()
                        }
                    }
                }
                null
            } catch (e: IOException) {
                e.message ?: e.javaClass.simpleName
            }
            mainHandler.post {
                if (view == null) return@post
                if (error == null) {
                    Toast.makeText(
                        requireContext(),
                        getString(tab.exportTitleRes) + ": " + target.absolutePath,
                        Toast.LENGTH_LONG,
                    ).show()
                } else {
                    Toast.makeText(
                        requireContext(),
                        getString(R.string.log_export_failed, error),
                        Toast.LENGTH_LONG,
                    ).show()
                }
            }
        }.start()
    }
    /**
     * Hands the log to another app as text.
     *
     * The rendered tail is what is shared, not the file: a share sheet hands
     * the text to a chat app or a mail client, and pasting a 40 MB log into
     * either is a way to lose the report. The whole file goes out through
     * [exportLog] for the case where the size is the point.
     */
    private fun shareLog(tab: LogTab) {
        val lines = LogReader.formatted(tab.file(requireContext().filesDir))
        if (lines.isEmpty()) {
            Toast.makeText(requireContext(), R.string.log_share_empty, Toast.LENGTH_LONG).show()
            return
        }
        val body = LogRedactor.redact(
            lines.map { line ->
                if (line.level.isEmpty()) line.message else "[${line.level}] ${line.message}"
            },
        ).joinToString("\n")
        val send = Intent(Intent.ACTION_SEND).apply {
            type = "text/plain"
            putExtra(Intent.EXTRA_SUBJECT, getString(tab.shareSubjectRes))
            putExtra(Intent.EXTRA_TEXT, body)
        }
        startActivity(Intent.createChooser(send, getString(tab.shareSubjectRes)))
    }
    /**
     * Empties the log file, after asking.
     *
     * The confirmation is not ceremony: both files are append-only and nothing
     * keeps a copy, so a cleared line is gone unless it was exported or shared
     * first. Saying that in the dialog is what lets the operator decide, rather
     * than discovering it afterwards.
     */
    private fun confirmClear(tab: LogTab) {
        AlertDialog.Builder(requireContext())
            .setTitle(tab.clearTitleRes)
            .setMessage(tab.clearMessageRes)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.log_clear_confirm) { _, _ -> clearLog(tab) }
            .show()
    }
    /**
     * Truncates the log and re-renders.
     *
     * The file is opened for write and closed immediately, which is what
     * truncates it: nothing is written, so the length the writer sees next is
     * zero. Deleting the file instead would work for the reader, but the writer
     * holds its own handle and would keep appending to a file that no longer
     * exists under that name - the log would silently stop being readable until
     * the next restart. That is true of the gateway, which redirects its own
     * output, and of the app, which holds the file open through [AppLog].
     */
    private fun clearLog(tab: LogTab) {
        val file = tab.file(requireContext().filesDir)
        Thread {
            try {
                file.outputStream().use { /* truncating by writing nothing */ }
            } catch (e: IOException) {
                mainHandler.post {
                    if (view == null) return@post
                    Toast.makeText(
                        requireContext(),
                        getString(R.string.log_export_failed, e.message ?: e.javaClass.simpleName),
                        Toast.LENGTH_LONG,
                    ).show()
                }
                return@Thread
            }
            mainHandler.post {
                if (view == null) return@post
                refreshActivePage()
            }
        }.start()
    }
}
/**
 * The two logs the screen shows, and everything that differs between them.
 *
 * A log is a file, a label, and a set of strings for the four states a log can
 * be in (empty, exported, shared, cleared). Folding those into one place is what
 * keeps [LogsFragment] from carrying an `if (isApp)` on every action: the action
 * asks the enum, and the enum answers. Adding a third log is then a new entry
 * and no new branch.
 */
enum class LogTab(
    val labelRes: Int,
    val emptyRes: Int,
    val clearTitleRes: Int,
    val clearMessageRes: Int,
    val exportTitleRes: Int,
    val exportEmptyRes: Int,
    val shareSubjectRes: Int,
    val exportName: String,
    private val file: (File) -> File,
) {
    GATEWAY(
        labelRes = R.string.log_tab_gateway,
        emptyRes = R.string.log_empty,
        clearTitleRes = R.string.log_clear_title,
        clearMessageRes = R.string.log_clear_message,
        exportTitleRes = R.string.log_export_title,
        exportEmptyRes = R.string.log_export_empty,
        shareSubjectRes = R.string.log_share_subject,
        exportName = "gateway-log.txt",
        file = { LogReader.logFile(it) },
    ),
    APP(
        labelRes = R.string.log_tab_app,
        emptyRes = R.string.log_app_empty,
        clearTitleRes = R.string.log_app_clear_title,
        clearMessageRes = R.string.log_app_clear_message,
        exportTitleRes = R.string.log_app_export_title,
        exportEmptyRes = R.string.log_app_empty,
        shareSubjectRes = R.string.log_app_share_subject,
        exportName = "app-log.txt",
        file = { LogReader.appLogFile(it) },
    ),
    ;
    /** The file this tab reads, resolved against the app's files directory. */
    fun file(filesDir: File): File = file.invoke(filesDir)
}
/**
 * Binds one [LogTab] per page.
 *
 * A [RecyclerView] adapter rather than a FragmentStateAdapter: the pages hold
 * two views and no lifecycle of their own, so a fragment would be a lifecycle
 * owner per tab for nothing. The holder id is the page position, which is what
 * makes [LogsFragment.refreshActivePage] able to find the page it wants.
 */
private class LogPagerAdapter(
    host: Fragment,
) : RecyclerView.Adapter<LogPageHolder>() {
    private val inflater = LayoutInflater.from(host.requireContext())
    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): LogPageHolder =
        LogPageHolder(inflater.inflate(R.layout.view_log_page, parent, false))
    override fun onBindViewHolder(holder: LogPageHolder, position: Int) {
        holder.bind(LogTab.entries[position])
    }
    override fun getItemCount(): Int = LogTab.entries.size
}
/**
 * One page's views and its own read.
 *
 * The read is dispatched off the main thread even though it is bounded:
 * [LogReader.tail] touches the filesystem, and the app's rule is that no view
 * path does I/O. An empty log is a state to render, not an error, so the two
 * views are swapped rather than a message being shown over the log.
 */
private class LogPageHolder(view: View) : RecyclerView.ViewHolder(view) {
    private val scrollView: ScrollView = view.findViewById(R.id.log_scroll)
    private val logView: TextView = view.findViewById(R.id.log_text)
    private val emptyView: TextView = view.findViewById(R.id.log_empty)
    private val refreshButton: Button = view.findViewById(R.id.log_refresh)
    private val mainHandler = Handler(Looper.getMainLooper())
    private lateinit var tab: LogTab
    fun bind(tab: LogTab) {
        this.tab = tab
        emptyView.setText(tab.emptyRes)
        // The log is a TextView inside a ScrollView, so the ScrollView owns the
        // gesture. A ScrollingMovementMethod here would fight it: the TextView
        // never takes focus, so its movement method never scrolls, and the
        // screen reads as frozen even though the content is there.
        // `textIsSelectable` is what makes a line copyable - a log line is
        // something an operator pastes into a report, not just reads - and it
        // is the reason the movement method is not simply dropped.
        logView.setTextIsSelectable(true)
        refreshButton.setOnClickListener { showLog() }
        showLog()
    }
    fun showLog(filesDir: File) {
        val file = tab.file(filesDir)
        val context = itemView.context
        Thread {
            val lines = LogReader.formatted(file)
            mainHandler.post {
                // The fragment's view can be gone while the read is in flight;
                // posting back onto a dead view would throw rather than paint.
                if (context is android.app.Activity &&
                    (context.isFinishing || context.isDestroyed)
                ) {
                    return@post
                }
                render(lines)
            }
        }.start()
    }
    private fun showLog() {
        showLog(itemView.context.filesDir)
    }
    private fun render(lines: List<LogReader.LogLine>) {
        val hasContent = lines.isNotEmpty()
        emptyView.visibility = if (hasContent) View.GONE else View.VISIBLE
        scrollView.visibility = if (hasContent) View.VISIBLE else View.GONE
        if (hasContent) {
            logView.text = lines.joinToString("\n") { line ->
                // The level is prefixed as a bracket so a line that never had
                // one still lines up with the lines that do.
                if (line.level.isEmpty()) line.message else "[${line.level}] ${line.message}"
            }
            scrollToTop()
        } else {
            logView.text = ""
        }
    }
    /**
     * Shows the newest line, which is the first row.
     *
     * The gesture belongs to the ScrollView, not to the TextView, so this
     * scrolls the ScrollView. Posting it waits for the new text to be laid
     * out: scrolling before the measurement would land on the previous height
     * and leave the view wherever it happened to be.
     */
    private fun scrollToTop() {
        scrollView.post { scrollView.scrollTo(0, 0) }
    }
}
