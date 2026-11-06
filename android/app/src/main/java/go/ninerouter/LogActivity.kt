package go.ninerouter.app

import android.content.Intent
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.view.Menu
import android.view.MenuItem
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import com.google.android.material.appbar.MaterialToolbar
import java.io.File
import java.io.IOException
/**
 * Shows the gateway's log.
 *
 * This exists because the gateway's own output is the only diagnosis that is
 * always available: when a request fails and the dashboard gives no reason, the
 * line the gateway wrote about it is the answer. Today that file is reachable
 * only over `adb run-as`, which means the operator cannot read the log of a
 * gateway they are trying to fix on the same phone.
 *
 * The log is read off the main thread and in full on each refresh, which is
 * bounded by [LogReader]: the read is capped at the last 128 KiB, so a phone
 * pays for one small read rather than a scan of a file that grows without
 * limit. Auto-refresh is deliberately absent - a poll here would be a background
 * wake on a device whose gateway is usually idle.
 *
 * Three actions live in the app bar rather than in the page. Export and share
 * are what the log is *for*: a line an operator cannot get out of the phone is
 * a line that only helps the person holding the phone, and the person holding
 * the phone is the one who already read it. Clear is the destructive one, so it
 * is the last item in the menu and it confirms first - see [confirmClear].
 */
class LogActivity : AppCompatActivity() {
    private lateinit var scrollView: ScrollView
    private lateinit var logView: TextView
    private lateinit var emptyView: TextView
    private lateinit var refreshButton: Button
    private lateinit var drawer: NavDrawer
    /** The main-thread hop every filesystem result comes back on. */
    private val mainHandler = Handler(Looper.getMainLooper())
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_log)
        // The app bar title, the hamburger, and the drawer header all come from
        // NavDrawer.attach - see the comment there for why the title is set in
        // one place instead of per screen.
        drawer = NavDrawer(
            host = this,
            drawer = findViewById(R.id.drawer_layout),
            toolbar = findViewById(R.id.app_bar),
            navigation = findViewById(R.id.nav_view),
            current = NavDrawer.Destination.Logs,
        )
        drawer.attach()
        // The refresh icon in the app bar. Set here rather than in the shared
        // helper because it is the one screen that offers a refresh, and a
        // helper that knew about it would be a helper shaped by one caller.
        findViewById<MaterialToolbar>(R.id.app_bar).apply {
            inflateMenu(R.menu.log_menu)
            setOnMenuItemClickListener { item -> onLogMenuItem(item) }
        }
        scrollView = findViewById(R.id.log_scroll)
        logView = findViewById(R.id.log_text)
        emptyView = findViewById(R.id.log_empty)
        refreshButton = findViewById(R.id.log_refresh)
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
    override fun onResume() {
        super.onResume()
        // The drawer header names the gateway this screen is reading, and that
        // gateway can be stopped from the notification or from another screen,
        // so the header is repainted on every resume.
        drawer.refreshStatus()
    }
    /**
     * The app bar's menu. Refresh is also the button at the bottom of the page,
     * which is deliberate: the button is reachable with a thumb while the log
     * is being read, and the icon is reachable when the operator has just
     * arrived and the bottom of the page is off-screen.
     */
    private fun onLogMenuItem(item: MenuItem): Boolean =
        when (item.itemId) {
            R.id.action_log_refresh -> {
                showLog()
                true
            }
            R.id.action_log_export -> {
                exportLog()
                true
            }
            R.id.action_log_share -> {
                shareLog()
                true
            }
            R.id.action_log_clear -> {
                confirmClear()
                true
            }
            else -> false
        }
    /**
     * Reads the log and renders it.
     *
     * The read is dispatched off the main thread even though it is bounded:
     * [LogReader.tail] touches the filesystem, and the app's rule is that no
     * view path does I/O. An empty log is a state to render, not an error, so
     * the two views are swapped rather than a message being shown over the log.
     */
    private fun showLog() {
        val filesDir = filesDir
        Thread {
            val lines = LogReader.formatted(filesDir)
            mainHandler.post {
                // The activity can be finished while the read is in flight;
                // posting back onto a dead activity would throw rather than
                // paint.
                if (isFinishing || isDestroyed) return@post
                render(lines)
            }
        }.start()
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
    /**
     * Writes the raw log out to a file the operator can pick up.
     *
     * The whole file, not the rendered tail: an export is for reading later on
     * something bigger than a phone, and the tail is the part this screen
     * already shows. The file lands in the app's own cache directory, which
     * needs no permission and is where a share is supposed to read from.
     */
    private fun exportLog() {
        val source = LogReader.logFile(filesDir)
        if (!source.isFile || source.length() == 0L) {
            Toast.makeText(this, R.string.log_export_empty, Toast.LENGTH_LONG).show()
            return
        }
        val target = File(externalCacheDir ?: cacheDir, "gateway-log.txt")
        Thread {
            val error = try {
                source.copyTo(target, overwrite = true)
                null
            } catch (e: IOException) {
                e.message ?: e.javaClass.simpleName
            }
            mainHandler.post {
                if (isFinishing || isDestroyed) return@post
                if (error == null) {
                    Toast.makeText(
                        this,
                        getString(R.string.log_export_title) + ": " + target.absolutePath,
                        Toast.LENGTH_LONG,
                    ).show()
                } else {
                    Toast.makeText(
                        this,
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
    private fun shareLog() {
        val lines = LogReader.formatted(filesDir)
        if (lines.isEmpty()) {
            Toast.makeText(this, R.string.log_share_empty, Toast.LENGTH_LONG).show()
            return
        }
        val body = lines.joinToString("\n") { line ->
            if (line.level.isEmpty()) line.message else "[${line.level}] ${line.message}"
        }
        val send = Intent(Intent.ACTION_SEND).apply {
            type = "text/plain"
            putExtra(Intent.EXTRA_SUBJECT, getString(R.string.log_share_subject))
            putExtra(Intent.EXTRA_TEXT, body)
        }
        startActivity(Intent.createChooser(send, getString(R.string.log_share_subject)))
    }
    /**
     * Empties the log file, after asking.
     *
     * The confirmation is not ceremony: the gateway appends and never keeps a
     * copy, so a cleared line is gone unless it was exported or shared first.
     * Saying that in the dialog is what lets the operator decide, rather than
     * discovering it afterwards.
     */
    private fun confirmClear() {
        AlertDialog.Builder(this)
            .setTitle(R.string.log_clear_title)
            .setMessage(R.string.log_clear_message)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.log_clear_confirm) { _, _ -> clearLog() }
            .show()
    }
    /**
     * Truncates the log and re-renders.
     *
     * The file is opened for write and closed immediately, which is what
     * truncates it: nothing is written, so the length the gateway sees next is
     * zero. Deleting the file instead would work for the reader, but the
     * gateway holds its own handle and would keep appending to a file that no
     * longer exists under that name - the log would silently stop being
     * readable until the next restart.
     */
    private fun clearLog() {
        val file = LogReader.logFile(filesDir)
        Thread {
            try {
                file.outputStream().use { /* truncating by writing nothing */ }
            } catch (e: IOException) {
                mainHandler.post {
                    if (isFinishing || isDestroyed) return@post
                    Toast.makeText(
                        this,
                        getString(R.string.log_export_failed, e.message ?: e.javaClass.simpleName),
                        Toast.LENGTH_LONG,
                    ).show()
                }
                return@Thread
            }
            mainHandler.post {
                if (isFinishing || isDestroyed) return@post
                showLog()
            }
        }.start()
    }
}
