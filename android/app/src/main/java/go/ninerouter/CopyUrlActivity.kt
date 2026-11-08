package go.ninerouter.app
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.view.View
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
/**
 * The notification's copy-URL menu: three addresses, one tap each.
 *
 * This exists because SystemUI renders at most three notification actions and
 * drops the rest silently. The gateway has three addresses worth copying -
 * local, Cloudflare tunnel, Tailscale - plus the Stop action the notification
 * already carries, and putting all four inline would lose one with no way to
 * know which. One action opens this list instead, and the list can hold as
 * many rows as the gateway has addresses.
 *
 * The URLs are read when this activity opens, not when the notification is
 * posted. A tunnel started after the gateway came up would otherwise be
 * reported by an address that was blank when the notification was built, and
 * the whole point of the row is to be current at the moment it is tapped. The
 * local address needs no read at all: it is the configured host and port.
 *
 * This is not a dialog and it is not in the app's back stack. A tap outside
 * closes it, because a menu that stayed open over the notification panel
 * would hide the very thing it was opened from.
 */
class CopyUrlActivity : AppCompatActivity() {
    private lateinit var localRow: TextView
    private lateinit var tunnelRow: TextView
    private lateinit var tailscaleRow: TextView
    private lateinit var cancelRow: TextView
    private val config by lazy { GatewayConfig(this) }
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_copy_url)
        localRow = findViewById(R.id.row_local)
        tunnelRow = findViewById(R.id.row_tunnel)
        tailscaleRow = findViewById(R.id.row_tailscale)
        cancelRow = findViewById(R.id.row_cancel)
        // The gateway may not be running. That is the common case for this
        // menu - it is opened to find out which address works - so the local
        // row is filled from configuration and never waits on a read.
        onRowReady(localRow, CopyRow.address(this, R.string.notif_copy_local, config.dashboardUrl()))
        readTunnels()
        cancelRow.setOnClickListener { finish() }
        findViewById<View>(android.R.id.content).setOnClickListener { finish() }
    }
    /**
     * Reads the two connectors and fills their rows.
     *
     * A read that fails leaves the row as "Not running" rather than hiding it:
     * the operator asked for the addresses, and a list that silently drops
     * two of its three rows looks like the feature is broken rather than
     * like the gateway is unreachable.
     */
    private fun readTunnels() {
        CoroutineScope(Dispatchers.Main).launch {
            val status = withContext(Dispatchers.IO) {
                runCatching { TunnelApiClient(this@CopyUrlActivity).status() }
                    .getOrNull()
            } ?: TunnelStatus()
            if (isFinishing || isDestroyed) return@launch
            // Cloudflare first, Tailscale second: the order matches the order
            // the tunnels are started in on the reachability screen, so the
            // row the operator reaches for is the one that is usually up.
            onRowReady(
                tunnelRow,
                CopyRow.address(this@CopyUrlActivity, R.string.notif_copy_tunnel, status.address),
            )
            onRowReady(
                tailscaleRow,
                CopyRow.address(this@CopyUrlActivity, R.string.notif_copy_tailscale, status.tailscaleUrl),
            )
        }
    }
    /**
     * Binds a [CopyRow] to its view and wires the copy.
     *
     * Split from [readTunnels] so the binding is one call the activity makes
     * with a row it already has, and the tunnel read stays a read: mixing
     * them made the network call the only way to reach the click handler,
     * which is also the only way to test it.
     */
    internal fun onRowReady(view: TextView, row: CopyRow) {
        view.text = row.text
        view.isEnabled = row.usable
        view.alpha = if (row.usable) 1f else 0.5f
        if (row.usable) {
            view.setOnClickListener {
                copyToClipboard(row.label, row.value)
                finish()
            }
        } else {
            view.setOnClickListener(null)
        }
    }
    /**
     * Copies the address and says which one.
     *
     * The confirmation names the label, not the value: "Cloudflare tunnel URL
     * copied" tells the operator which of the three rows just landed on the
     * clipboard, which is the only ambiguity a tap can leave. Android 13+
     * shows its own copy confirmation, so the toast is only added below that.
     */
    private fun copyToClipboard(label: String, value: String) {
        val clipboard = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
        clipboard.setPrimaryClip(ClipData.newPlainText(getString(R.string.app_name), value))
        if (android.os.Build.VERSION.SDK_INT < android.os.Build.VERSION_CODES.TIRAMISU) {
            Toast.makeText(
                this,
                getString(R.string.notif_copy_copied, label),
                Toast.LENGTH_SHORT,
            ).show()
        }
    }
    companion object {
        /**
         * The intent that opens this activity from a notification action.
         *
         * `FLAG_ACTIVITY_NEW_TASK` is required because a notification's
         * PendingIntent has no activity context to start from; without it the
         * start throws and the action silently does nothing.
         *
         * `FLAG_ACTIVITY_MULTIPLE_TASK` keeps it out of the host's task: the
         * menu is opened from a notification, and joining the host's back
         * stack would make the system back button walk through a menu the
         * operator is done with.
         */
        fun intent(context: Context): Intent =
            Intent(context, CopyUrlActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_MULTIPLE_TASK
            }
    }
}
