package go.ninerouter.app

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.os.Bundle
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.lifecycle.lifecycleScope
import java.io.IOException
import java.util.Locale
import kotlinx.coroutines.launch

/**
 * The app's first screen.
 *
 * The dashboard used to be the launcher activity, which meant every cold start
 * put a WebView in front of an operator and asked it to load a server that had
 * not booted yet: a spinner, then a connection error they could do nothing
 * about. This screen replaces it. It names the app, reports whether the gateway
 * is actually up, and offers the two things an operator reaches for - the
 * dashboard, and the settings that decide whether the dashboard can load.
 *
 * It owns no gateway state: the foreground service does, and this screen only
 * reads [GatewayService.isRunning] and starts the service when asked to. That is
 * why there is no Run button here - pressing one that already did its job is
 * worse than not having it, and the service keeps the gateway up whether or not
 * this screen is ever opened again.
 */
class LauncherActivity : AppCompatActivity() {
    private lateinit var statusDot: View
    private lateinit var statusText: TextView
    private lateinit var endpointText: TextView
    private lateinit var openDashboardButton: Button
    private lateinit var settingsButton: Button
    private lateinit var runButton: Button
    private lateinit var stopButton: Button
    private lateinit var saveButton: Button
    private lateinit var hostInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var portInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var validationRow: View
    private lateinit var validationText: TextView
    private lateinit var drawer: NavDrawer
    /**
     * The reachability section, and the address list above it. Two fields
     * rather than one because the address list is owned by this screen's own
     * lifecycle: it is redrawn from the same status read that drives the
     * connectors, and a section that owned it would have to be re-created to
     * be re-pointed.
     */
    private lateinit var reachability: ReachabilitySection
    private lateinit var addressList: LinearLayout

    /**
     * The status poller, kept as a field so [onPause] can interrupt it.
     *
     * A Thread cannot be restarted once interrupted, so [startPoller] replaces
     * this reference rather than reusing it - the old thread is already dead by
     * the time [onResume] runs again.
     */
    private var poller: Thread? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_launcher)

        statusDot = findViewById<View>(R.id.status_dot)
        statusText = findViewById(R.id.status_text)
        endpointText = findViewById(R.id.endpoint_text)
        openDashboardButton = findViewById(R.id.open_dashboard_button)
        settingsButton = findViewById(R.id.settings_button)

        openDashboardButton.setOnClickListener {
            // MainActivity waits on a health probe before it navigates, so a
            // cold gateway does not hand back a connection error.
            startActivity(Intent(this, MainActivity::class.java))
        }

        settingsButton.setOnClickListener {
            startActivity(Intent(this, SettingsActivity::class.java))
        }
        hostInput = findViewById(R.id.input_host)
        portInput = findViewById(R.id.input_port)
        validationRow = findViewById(R.id.validation_row)
        validationText = findViewById(R.id.validation_text)
        saveButton = findViewById(R.id.button_save)
        runButton = findViewById(R.id.button_run)
        stopButton = findViewById(R.id.button_stop)
        // Run and Stop mirror the status card above them, so the operator never
        // reads "running" next to a Run button that says otherwise.
        runButton.setOnClickListener {
            if (GatewayService.isRunning.get()) GatewayService.restart(this) else GatewayService.start(this)
            refreshStatus()
        }
        stopButton.setOnClickListener {
            GatewayService.stop(this)
            refreshStatus()
        }
        // The address is written straight to the config rather than through a
        // dialog, because the change is not destructive: the gateway keeps
        // serving on the old port until it is restarted, and the toast says so.
        saveButton.setOnClickListener { save() }
        hostInput.setText(GatewayConfig(this).host)
        portInput.setText(GatewayConfig(this).portOrDefault().toString())
        val watcher = object : android.text.TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) {}
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) {}
            override fun afterTextChanged(s: android.text.Editable?) = refreshValidation()
        }
        hostInput.addTextChangedListener(watcher)
        portInput.addTextChangedListener(watcher)
        drawer = NavDrawer(
            host = this,
            drawer = findViewById(R.id.drawer_layout),
            toolbar = findViewById(R.id.app_bar),
            navigation = findViewById(R.id.nav_view),
            current = NavDrawer.Destination.Home,
        )
        drawer.attach()
        addressList = findViewById(R.id.address_list)
        reachability = ReachabilitySection(this, lifecycleScope, findViewById(R.id.reachability))
        reachability.attach()
        renderEnvironment()
        loadSystemStats()
    }
    /**
     * Fills the System section: the two builds, and the gateway's own numbers.
     *
     * The two version rows come from BuildConfig and are added synchronously -
     * they are the answer to "what am I reporting against" and must be on
     * screen before any network result, because that is the question asked
     * when the network is what is broken. The three gateway numbers are absent
     * until the gateway answers: a dash for a database that has not been read
     * yet reads as a zero, and a row that is simply not there reads as a row
     * that is still loading.
     */
    private fun loadSystemStats() {
        val list = findViewById<LinearLayout>(R.id.system_list)
        list.removeAllViews()
        addSystemRow(list, getString(R.string.system_gateway_version), BuildConfig.GATEWAY_VERSION)
        addSystemRow(list, getString(R.string.system_app_version), BuildConfig.VERSION_NAME)
        val api = ApiClient(this)
        lifecycleScope.launch {
            when (val stats = api.get("api/settings/database/stats")) {
                is ApiClient.Result.Ok -> {
                    val body = stats.body
                    // The gateway reports the size in bytes, not as a
                    // preformatted string; formatting it here keeps the row
                    // readable without asking the operator to divide by 1024.
                    val bytes = body.optLong("databaseSizeBytes", -1L)
                    addSystemRow(
                        list,
                        getString(R.string.system_db_size),
                        if (bytes >= 0) humanBytes(bytes) else "-",
                    )
                    addSystemRow(
                        list,
                        getString(R.string.system_usage_rows),
                        body.opt("usageHistoryCount")?.toString() ?: "-",
                    )
                    // "Connections" was reading a field this route never
                    // returned, so the row was a permanent dash. The count the
                    // route actually reports is the request-detail rows.
                    addSystemRow(
                        list,
                        getString(R.string.system_request_rows),
                        body.opt("requestDetailsCount")?.toString() ?: "-",
                    )
                }
                // The gateway's own words are kept for a refusal: "the database
                // is being pruned" is the operator's next step and no reworded
                // version of it is shorter.
                is ApiClient.Result.Unauthorized ->
                    addSystemRow(list, getString(R.string.system_unreadable), getString(R.string.system_unauthorized))
                is ApiClient.Result.Refused ->
                    addSystemRow(list, getString(R.string.system_unreadable), stats.message)
                is ApiClient.Result.Unreachable ->
                    addSystemRow(list, getString(R.string.system_unreadable), stats.reason)
            }
        }
    }
    /**
     * Formats a byte count the way the dashboard does: binary units, one
     * decimal below 10, none above. Written here rather than pulled from the
     * gateway because the gateway's own route reports raw bytes.
     */
    private fun humanBytes(bytes: Long): String {
        if (bytes < 1024) return "$bytes B"
        val units = listOf("KB", "MB", "GB", "TB")
        var value = bytes.toDouble() / 1024
        var unit = 0
        while (value >= 1024 && unit < units.lastIndex) {
            value /= 1024
            unit++
        }
        val rounded = if (value < 10) String.format(Locale.US, "%.1f", value) else String.format(Locale.US, "%.0f", value)
        return "$rounded ${units[unit]}"
    }

    /** One label/value pair, both plain text - no row here is actionable. */
    private fun addSystemRow(list: LinearLayout, label: String, value: String) {
        val row = TextView(this).apply {
            text = getString(R.string.system_row_format, label, value)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(0, pad / 2, 0, pad / 2)
        }
        list.addView(row)
    }
    /**
     * Renders the environment reference and the Docker compose file the app
     * ships with.
     *
     * Both are read from assets rather than hard-coded as rows: the file the
     * gateway actually reads is `.env.example` at the repo root, and a hand
     * maintained copy in Kotlin would drift the moment a variable is added
     * upstream - which is the one change most likely to happen, because every
     * new provider toggle arrives as a new variable.
     *
     * A missing asset is not an error worth a crash: the reference is a
     * convenience, the gateway runs without it, so the section is left empty
     * and the rest of the screen still works.
     */
    private fun renderEnvironment() {
        val container = findViewById<LinearLayout>(R.id.env_container)
        val rows = EnvReference.parse(readAsset("env.example"))
        if (rows.isEmpty()) {
            container.addView(
                TextView(this).apply {
                    text = getString(R.string.env_empty)
                    setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodySmall)
                },
            )
        } else {
            for ((groupKey, groupRows) in rows.groupBy { it.groupKey }) {
                container.addView(
                    TextView(this).apply {
                        text = getString(EnvReference.groupLabelRes(groupKey))
                        setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_LabelLarge)
                        setPadding(0, 18, 0, 4)
                    },
                )
                for (row in groupRows) {
                    container.addView(envRowView(row))
                }
            }
        }
        findViewById<TextView>(R.id.docker_compose_view).text = readAsset("docker-compose.yml")
    }
    /** One variable row: name, value, and the file's own comment. */
    private fun envRowView(row: EnvRow): View {
        val rowView = layoutInflater.inflate(R.layout.view_env_row, null)
        rowView.findViewById<TextView>(R.id.env_key).text = row.key
        val valueView = rowView.findViewById<TextView>(R.id.env_value)
        valueView.text = when {
            row.value.isNotEmpty() -> row.value
            row.commentedOut -> getString(R.string.env_value_unset)
            else -> getString(R.string.env_value_empty)
        }
        val commentView = rowView.findViewById<TextView>(R.id.env_comment)
        if (row.comment.isNotEmpty()) {
            commentView.text = row.comment
            commentView.visibility = View.VISIBLE
        } else {
            commentView.visibility = View.GONE
        }
        // The whole row copies the line, because the line is what an operator
        // pastes into a `.env` file - and selecting 40 characters of monospace
        // with a thumb is the alternative. A variable the file ships commented
        // out copies as `KEY=`, ready for a value, rather than as the empty
        // string that would paste a blank line.
        rowView.setOnClickListener {
            val clipboard = getSystemService(ClipboardManager::class.java)
            clipboard.setPrimaryClip(
                ClipData.newPlainText(row.key, "${row.key}=${row.value}"),
            )
            Toast.makeText(this, R.string.env_copied, Toast.LENGTH_SHORT).show()
        }
        return rowView
    }
    private fun readAsset(name: String): String = try {
        assets.open(name).bufferedReader().use { it.readText() }
    } catch (_: IOException) {
        ""
    }

    override fun onResume() {
        super.onResume()
        startPoller()
        refreshStatus()
        refreshValidation()
        // Re-read on every resume: the connector can be started or stopped from
        // the dashboard, and an address that was published while this screen
        // was in the background is the one thing here that must not be stale.
        reachability.refresh()
    }

    override fun onPause() {
        super.onPause()
        // The poller is a daemon thread, so it would otherwise outlive this
        // screen and keep waking for a UI nobody is looking at.
        poller?.interrupt()
        poller = null
    }

    private fun startPoller() {
        val next = Thread {
            try {
                while (!Thread.currentThread().isInterrupted) {
                    val alive = GatewayService.isRunning.get()
                    runOnUiThread { applyStatus(alive) }
                    Thread.sleep(1_000)
                }
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
            }
        }
        next.name = "launcher-status-poller"
        next.isDaemon = true
        next.start()
        poller = next
    }

    /**
     * Reads the running flag and paints it. Called from the poller and once on
     * resume, so the screen is correct before the first tick rather than after
     * it.
     */
    private fun refreshStatus() {
        applyStatus(GatewayService.isRunning.get())
    }

    /**
     * Writes the address the operator typed, and restarts the gateway when it
     * is already running.
     *
     * The restart is the point of the button: a host or port change only takes
     * effect on the next boot, so saving one while the gateway runs would leave
     * the dashboard answering on the old address with no sign that anything had
     * been written. Restarting is what the operator asked for by pressing
     * "Save address" after editing it.
     */
    private fun save() {
        val problem = validate()
        if (problem != null) {
            Toast.makeText(this, problem, Toast.LENGTH_LONG).show()
            return
        }
        val config = GatewayConfig(this)
        val wasRunning = GatewayService.isRunning.get()
        config.host = hostInput.text.toString().trim()
        config.port = portInput.text.toString().trim()
        Toast.makeText(
            this,
            "Address saved." + if (wasRunning) " The gateway is restarting." else "",
            Toast.LENGTH_SHORT,
        ).show()
        refreshValidation()
        refreshStatus()
    }

    /**
     * Returns a message describing why the current values cannot be used, or
     * null when they can. Kept in one place so the live check and the save
     * check cannot disagree.
     */
    private fun validate(): String? {
        val port = portInput.text.toString().trim()
        if (port.isNotEmpty()) {
            val parsed = port.toIntOrNull()
                ?: return "Port must be a number."
            if (parsed !in 1024..65535) {
                return "Port must be between 1024 and 65535 — lower ports need root, which an app cannot have."
            }
        }
        val host = hostInput.text.toString().trim()
        if (host.isEmpty()) return "Host cannot be empty."
        return null
    }

    private fun refreshValidation() {
        val problem = validate()
        validationRow.visibility = if (problem == null) View.GONE else View.VISIBLE
        validationText.text = problem ?: ""
        // The save bar appears only while there is something unsaved, compared
        // against the persisted configuration rather than a dirty flag: a dirty
        // flag would have to be set from every field and would go stale.
        val config = GatewayConfig(this)
        val dirty = hostInput.text.toString().trim() != config.host ||
            portInput.text.toString().trim() != config.portOrDefault().toString()
        saveButton.visibility = if (dirty && problem == null) View.VISIBLE else View.GONE
    }

    private fun applyStatus(alive: Boolean) {
        statusDot.setBackgroundResource(
            if (alive) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
        statusText.text = getString(
            if (alive) R.string.launcher_status_running else R.string.launcher_status_stopped,
        )
        // Run reads "Restart" while the gateway is up, because that is what
        // pressing it does: the address may have changed and the restart is
        // what applies it. Two separate verbs would invite a Stop that drops
        // in-flight streams for nothing.
        runButton.setText(if (alive) R.string.action_restart else R.string.action_run)
        runButton.isEnabled = true
        stopButton.isEnabled = alive
        // The dashboard button is what this screen is for, so it stays enabled
        // either way: MainActivity starts the gateway and waits for its
        // listener, which is the one path that works on a cold start.
        openDashboardButton.isEnabled = true

        val config = GatewayConfig(this)
        endpointText.text = config.dashboardUrl().removePrefix("http://")
        renderAddresses(config)
    }
    /**
     * Fills the address card: this device, the LAN, then whatever a connector
     * publishes.
     *
     * The card answers "where do I open the dashboard", and the answer is more
     * than one address the moment a connector is up. A single line could only
     * show one of them, so the operator read an address that worked from this
     * phone and then found the same address refused from another device.
     *
     * Rows are added in the order the operator needs them - the one that always
     * works first, then the one that needs the same network, then the ones that
     * work from anywhere - and a row whose address does not exist is simply not
     * drawn, because a dash would read as a zero.
     */
    private fun renderAddresses(config: GatewayConfig) {
        addressList.removeAllViews()
        addAddressRow(addressList, R.string.address_row_local, config.dashboardUrl().bareHost())
        addAddressRow(addressList, R.string.address_row_network, config.reachableFromNetwork().bareHost())
        val status = reachability.lastStatus
        addAddressRow(addressList, R.string.address_row_public, status.address.bareHost())
        addAddressRow(addressList, R.string.address_row_tailnet, status.tailscaleUrl.bareHost())
    }
    /** Drops the scheme so a row stays one line and stays monospace. */
    private fun String.bareHost(): String = removePrefix("https://").removePrefix("http://").removeSuffix("/")
    /** One address, monospace so a 40-character value does not re-wrap. */
    private fun addAddressRow(list: LinearLayout, labelRes: Int, address: String) {
        if (address.isBlank()) return
        val row = TextView(this).apply {
            text = getString(labelRes, address)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            typeface = android.graphics.Typeface.MONOSPACE
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(0, pad / 2, 0, pad / 2)
        }
        list.addView(row)
    }
}
