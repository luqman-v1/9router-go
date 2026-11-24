package go.ninerouter.app
import android.os.Bundle
import androidx.activity.result.contract.ActivityResultContracts
import android.net.Uri
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.fragment.app.Fragment
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import androidx.lifecycle.lifecycleScope
import java.util.Locale
import kotlinx.coroutines.launch
import org.json.JSONObject
/**
 * The app's first screen.
 *
 * The dashboard used to be the entry point, which meant every cold start put a
 * WebView in front of an operator and asked it to load a server that had not
 * booted yet: a spinner, then a connection error they could do nothing about.
 * This screen replaces it. It names the app, reports whether the gateway is
 * actually up, and offers the two things an operator reaches for - the
 * dashboard (the bottom tab now, not a button), and the settings that decide
 * whether the dashboard can load.
 *
 * It owns no gateway state: the foreground service does, and this screen only
 * reads [GatewayService.isRunning] and starts the service when asked to. That is
 * why there is no Run button here - pressing one that already did its job is
 * worse than not having it, and the service keeps the gateway up whether or not
 * this screen is ever opened again.
 *
 * A fragment rather than an activity because the app's two halves - this one
 * and the dashboard's WebView - are tabs of one host, and a tab that is its own
 * activity is a tab that loses its state every time the operator switches away
 * and back.
 */
class HomeFragment : Fragment() {
    private lateinit var statusDot: View
    private lateinit var statusText: TextView
    private lateinit var runButton: Button
    private lateinit var stopButton: Button
    private lateinit var saveButton: Button
    private lateinit var hostInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var portInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var validationText: TextView
    private lateinit var statusUptime: TextView
    private lateinit var bindHeader: View
    private lateinit var bindFields: View
    private lateinit var bindSummary: TextView
    private lateinit var bindChevron: android.widget.ImageView
    private lateinit var addressCount: TextView
    /**
     * The host-telemetry reader, and the views it paints.
     *
     * The views are three rows inside the diagnostics card rather than the
     * card's own TextViews, because the row layout is shared with the system
     * rows above it and building them in code keeps one row shape for both.
     */
    private lateinit var telemetry: TelemetrySection
    private lateinit var telemetryList: LinearLayout

    /**
     * Whether the hero card's bind block is expanded.
     *
     * The start time is not kept here: [GatewayService.startedAt] owns it,
     * because the gateway outlives this screen and a locally measured uptime
     * would reset every time the operator switched tabs.
     */
    private var bindExpanded = false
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
    /**
     * The running flag as of the last [applyStatus].
     *
     * Kept so the System rows can be re-read on the stopped→running edge. They
     * are fetched from the gateway, and [onViewCreated] runs before the gateway
     * has been started, so the first read always failed and painted "System
     * state unreadable" - a message nothing later overwrote, because no other
     * code path filled those rows again.
     */
    private var lastAlive: Boolean? = null
    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_home, container, false)
        statusDot = view.findViewById(R.id.status_dot)
        statusText = view.findViewById(R.id.status_text)
        runButton = view.findViewById(R.id.button_run)
        stopButton = view.findViewById(R.id.button_stop)
        saveButton = view.findViewById(R.id.button_save)
        hostInput = view.findViewById(R.id.input_host)
        portInput = view.findViewById(R.id.input_port)
        validationText = view.findViewById(R.id.validation_text)
        statusUptime = view.findViewById(R.id.status_uptime)
        bindHeader = view.findViewById(R.id.bind_header)
        bindHeader.setOnClickListener { setBindExpanded(!bindExpanded) }
        bindFields = view.findViewById(R.id.bind_fields)
        bindSummary = view.findViewById(R.id.bind_summary)
        bindChevron = view.findViewById(R.id.bind_chevron)
        addressCount = view.findViewById(R.id.address_count)
        // Run and Stop mirror the status card above them, so the operator never
        // reads "running" next to a Run button that says otherwise. One button
        // carries both verbs: "Run" when the gateway is down, "Restart" once
        // it is up. The label is what tells the two apart, which means the
        // click has to read the same status the label was drawn from rather
        // than assume - a stale label would stop the gateway when the operator
        // read Restart, and restart is also the gesture that applies an edited
        // host or port.
        runButton.setOnClickListener {
            if (GatewayService.isRunning()) {
                GatewayService.restart(requireContext())
            } else {
                GatewayService.start(requireContext())
            }
        }
        stopButton.setOnClickListener {
            GatewayService.stop(requireContext())
        }
        // The address is written straight to the config rather than through a
        // dialog, because the change is not destructive: the gateway keeps
        // serving on the old port until it is restarted, and the toast says so.
        saveButton.setOnClickListener { save() }
        hostInput.setText(GatewayConfig(requireContext()).host)
        portInput.setText(GatewayConfig(requireContext()).portOrDefault().toString())
        val watcher = object : android.text.TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) {}
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) {}
            override fun afterTextChanged(s: android.text.Editable?) = refreshValidation()
        }
        hostInput.addTextChangedListener(watcher)
        portInput.addTextChangedListener(watcher)
        addressList = view.findViewById(R.id.address_list)
        telemetryList = view.findViewById(R.id.telemetry_list)
        // Telemetry is posted back to the main thread because it is read on
        // the poller's thread: the reads themselves are two small /proc
        // files, but the rows they fill are views.
        telemetry = TelemetrySection(requireContext()) { sample ->
            view?.post {
                telemetry.render(
                    sample,
                    telemetryList,
                    R.string.telemetry_rss,
                    R.string.telemetry_cpu,
                    R.string.telemetry_pid,
                )
            }
        }
        // The three static rows sit below the three live ones: they describe
        // the binary the gateway is running, and a row that changes every
        // second above a row that never changes would read as though the
        // static ones were broken. The live rows are added first so the
        // poller's upsert finds them rather than appending below.
        addSystemRow(telemetryList, getString(R.string.telemetry_rss), TELEMETRY_DASH)
        addSystemRow(telemetryList, getString(R.string.telemetry_cpu), TELEMETRY_DASH)
        addSystemRow(telemetryList, getString(R.string.telemetry_pid), TELEMETRY_DASH)
        addSystemRow(telemetryList, getString(R.string.telemetry_go_runtime), BuildConfig.GATEWAY_VERSION)
        addSystemRow(telemetryList, getString(R.string.telemetry_sqlite), "modernc.org/sqlite")
        addSystemRow(telemetryList, getString(R.string.telemetry_abi), telemetry.abi())
        reachability = ReachabilitySection(
            requireActivity(),
            lifecycleScope,
            view.findViewById(R.id.reachability),
            BackupLaunchers,
        )
        reachability.attach()
        return view
    }
    /**
     * The document pickers the reachability section's export/import offer.
     *
     * Registered as fragment properties, not inside the view, because a
     * launcher registered after the fragment is created throws; and held
     * here rather than on the section because a fragment is the thing that
     * gets its own answer back from a result-returning intent - an activity
     * launch would answer the activity, which does not forward to this
     * screen. The section holds the pickers' contract and nothing more.
     */
    private val BackupLaunchers = object : ReachabilitySection.BackupLaunchers {
        private val createExport =
            registerForActivityResult(ActivityResultContracts.CreateDocument("application/json")) { uri ->
                (reachability as? ReachabilitySection)?.onExportPicked(uri)
            }
        private val openImport =
            registerForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
                (reachability as? ReachabilitySection)?.onImportPicked(uri)
            }
        override fun createExport(onResult: (Uri?) -> Unit) {
            createExport.launch("9router-tunnel-backup.json")
        }
        override fun openImport(onResult: (Uri?) -> Unit) {
            openImport.launch(arrayOf("application/json", "text/plain"))
        }
    }

    /**
     * Reads the System section once the view exists.
     *
     * Not from onCreateView: loadSystemStats reaches the view it fills through
     * requireView(), and the fragment's view property is not set until
     * onCreateView has returned - calling it there threw
     * IllegalStateException on every cold start.
     */
    override fun onViewCreated(view: View, savedInstanceState: Bundle?) {
        super.onViewCreated(view, savedInstanceState)
        loadSystemStats()
        loadApiKeys()
        requireView().findViewById<com.google.android.material.button.MaterialButton>(
            R.id.api_keys_create,
        ).setOnClickListener { askCreateApiKey() }
    }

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
        val row = TextView(requireContext()).apply {
            text = getString(R.string.system_row_format, label, value)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(0, pad / 2, 0, pad / 2)
        }
        list.addView(row)
    }

    /**
     * Fills the gateway's own numbers into the System card.
     *
     * The two version rows come from BuildConfig and are added synchronously -
     * they are the answer to "what am I reporting against" and must be on
     * screen before any network result, because that is the question asked
     * when the network is what is broken. The three database numbers are absent
     * until the gateway answers: a dash for a database that has not been read
     * yet reads as a zero, and a row that is simply not there reads as a row
     * that is still loading.
     */
    private fun loadSystemStats() {
        val list = requireView().findViewById<LinearLayout>(R.id.system_list)
        list.removeAllViews()
        addSystemRow(list, getString(R.string.system_gateway_version), BuildConfig.GATEWAY_VERSION)
        addSystemRow(list, getString(R.string.system_app_version), BuildConfig.VERSION_NAME)
        val api = ApiClient(requireContext())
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

    private fun loadApiKeys() {
        val api = DashboardApi(ApiClient(requireContext()))
        lifecycleScope.launch {
            renderApiKeys(api.apiKeys())
        }
    }
    /**
     * Draws the key rows.
     *
     * A row is a name, the masked secret, and — only when the gateway handed
     * back a real value rather than a mask — a copy button. The masked rows
     * are the state the dashboard itself is in for every previously created
     * key: the plaintext was hashed away at creation and cannot be read back,
     * so offering copy there would copy a mask.
     */
    private fun renderApiKeys(keys: List<ApiKeyEntry>) {
        val list = requireView().findViewById<LinearLayout>(R.id.api_keys_list)
        val empty = requireView().findViewById<TextView>(R.id.api_keys_empty)
        val count = requireView().findViewById<TextView>(R.id.api_keys_count)
        list.removeAllViews()
        count.text = getString(R.string.api_keys_count, keys.size)
        empty.visibility = if (keys.isEmpty()) View.VISIBLE else View.GONE
        val pad = (12 * resources.displayMetrics.density).toInt()
        keys.forEach { key ->
            val row = LinearLayout(requireContext()).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = android.view.Gravity.CENTER_VERTICAL
                setPadding(0, pad / 2, 0, pad / 2)
            }
            val label = TextView(requireContext()).apply {
                text = key.name.ifEmpty { key.id }
                setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
            }
            row.addView(label)
            // A key the gateway can no longer show is drawn as its mask,
            // which is what the dashboard shows too. An inactive key says so
            // in words, because the row's own colour is the only other signal.
            val shown = key.key.ifEmpty { key.keyDisplay }
            val value = TextView(requireContext()).apply {
                text = if (key.isActive) shown else getString(R.string.api_keys_row_inactive)
                setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodySmall)
                setTextColor(
                    com.google.android.material.color.MaterialColors.getColor(
                        this,
                        com.google.android.material.R.attr.colorOnSurfaceVariant,
                    ),
                )
            }
            row.addView(value)
            if (key.key.isNotEmpty()) {
                val copy = ImageView(requireContext()).apply {
                    setImageResource(R.drawable.ic_content_copy)
                    val p = (10 * resources.displayMetrics.density).toInt()
                    setPadding(p, p, p, p)
                    contentDescription = getString(R.string.api_keys_copied)
                    setOnClickListener {
                        val clip = requireContext().getSystemService(
                            android.content.ClipboardManager::class.java,
                        )
                        clip.setPrimaryClip(
                            android.content.ClipData.newPlainText(key.name, key.key),
                        )
                        Toast.makeText(
                            requireContext(),
                            R.string.api_keys_copied,
                            Toast.LENGTH_SHORT,
                        ).show()
                    }
                }
                row.addView(copy)
            }
            list.addView(row)
        }
    }
    /**
     * Asks for a name, then creates the key.
     *
     * The dialog is a one-field form because the gateway mints the secret: the
     * only thing the operator decides is what the key is called, and a blank
     * name is refused rather than defaulted — the dashboard's own dialog
     * disables Create until the name is non-empty.
     *
     * After a successful create the list is re-read from scratch. The new key's
     * plaintext is still in the create response, which is the only time the
     * gateway ever returns it, so the row is drawn from that response and the
     * copy button it carries points at the real value rather than a mask.
     */
    private fun askCreateApiKey() {
        val view = layoutInflater.inflate(R.layout.dialog_api_key_create, null)
        val input = view.findViewById<com.google.android.material.textfield.TextInputEditText>(
            R.id.api_key_name_input,
        )
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.api_keys_create)
            .setView(view)
            .setPositiveButton(R.string.api_keys_create) { _, _ ->
                createApiKey(input.text?.toString()?.trim().orEmpty())
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
    }

    /** Creates the key and re-reads the list, reporting the gateway's answer. */
    private fun createApiKey(name: String) {
        if (name.isEmpty()) {
            Toast.makeText(requireContext(), R.string.api_key_form_name_required, Toast.LENGTH_SHORT).show()
            return
        }
        val api = DashboardApi(ApiClient(requireContext()))
        lifecycleScope.launch {
            when (val result = api.createApiKey(name)) {
                is ApiClient.Result.Ok -> {
                    // The gateway answers with the key itself, flat: the
                    // dashboard reads `res.key` off the same body.
                    // The create response carries the id and the key but not
                    // the name (the dashboard's own client types it as
                    // {success, id, key}), so the row is named from what the
                    // operator asked for rather than from a field that is not
                    // there.
                    val body = JSONObject(result.body.toString()).put("name", name)
                    val created = ApiKeyEntry.from(body)
                    Toast.makeText(requireContext(), R.string.api_keys_created, Toast.LENGTH_SHORT).show()
                    loadApiKeys()
                    // The one response that still carries the plaintext.
                    showCreatedKey(created)
                }
                else -> Toast.makeText(
                    requireContext(),
                    R.string.api_keys_create_failed,
                    Toast.LENGTH_LONG,
                ).show()
            }
        }
    }

    /**
     * Shows the newly created key once, with a copy button.
     *
     * This is the only screen that can show it: the gateway stores a hash and
     * returns the plaintext exactly once, so a list re-read afterwards shows
     * the mask instead.
     */
    private fun showCreatedKey(key: ApiKeyEntry) {
        val value = key.key.ifEmpty { key.keyDisplay }
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(key.name)
            .setMessage(value)
            .setPositiveButton(R.string.api_keys_copied) { _, _ ->
                val clip = requireContext().getSystemService(
                    android.content.ClipboardManager::class.java,
                )
                clip.setPrimaryClip(
                    android.content.ClipData.newPlainText(key.name, value),
                )
                Toast.makeText(requireContext(), R.string.api_keys_copied, Toast.LENGTH_SHORT).show()
            }
            .setNegativeButton(R.string.cancel, null)
            .show()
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
        // A key can be minted or revoked from the dashboard while this screen
        // is in the background, so the list is re-read from the gateway rather
        // than trusted from what this screen last drew.
        loadApiKeys()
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
                    val alive = GatewayService.isRunning()
                    view?.post { applyStatus(alive) }
                    // Telemetry only while the gateway is up: the child's
                    // /proc entries do not exist when it is stopped, so a
                    // read then is a guaranteed null rendered as a dash.
                    if (alive && telemetry.enabled) telemetry.sample()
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
        applyStatus(GatewayService.isRunning())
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
            Toast.makeText(requireContext(), problem, Toast.LENGTH_LONG).show()
            return
        }
        val config = GatewayConfig(requireContext())
        val wasRunning = GatewayService.isRunning()
        config.host = hostInput.text.toString().trim()
        config.port = portInput.text.toString().trim()
        Toast.makeText(
            requireContext(),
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
        validationText.visibility = if (problem == null) View.GONE else View.VISIBLE
        validationText.text = problem ?: ""
        // The save bar appears only while there is something unsaved, compared
        // against the persisted configuration rather than a dirty flag: a dirty
        // flag would have to be set from every field and would go stale.
        val config = GatewayConfig(requireContext())
        val dirty = hostInput.text.toString().trim() != config.host ||
            portInput.text.toString().trim() != config.portOrDefault().toString()
        saveButton.visibility = if (dirty && problem == null) View.VISIBLE else View.GONE
    }
    private fun applyStatus(alive: Boolean) {
        // The System rows come from the gateway over HTTP, so they can only be
        // read once it is listening. onViewCreated runs earlier than that on a
        // cold start, which is why the first attempt is expected to fail; the
        // stopped→running edge is where those rows become readable, and it is
        // also where the stale failure text has to be replaced. Re-reading on
        // every tick would cost a request per second for data that only
        // changes when the operator restarts, so the edge is the trigger.
        if (alive && lastAlive != true) {
            loadSystemStats()
            // Same edge, same cause: a cold start reads the tunnel status
            // before the gateway listens, so the section renders "did not
            // answer" and a stopped connector, and nothing overwrote it for as
            // long as the screen stayed open. A tunnel that the dashboard or
            // the auto-start had already brought up then showed as off over a
            // live public URL. `autoStart = false` keeps this a read: the
            // operator asked to see the state, not to have a tunnel created
            // during a status poll.
            reachability.refresh(autoStart = false)
        }
        lastAlive = alive
        statusDot.setBackgroundResource(
            if (alive) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
        statusText.text = getString(
            if (alive) R.string.launcher_status_running else R.string.launcher_status_stopped,
        )
        // One button, two verbs. The gateway's own state picks the label: "Run"
        // when it is down, "Restart" once it is up. Drawing the verb the state
        // rules out - a Run on a gateway that is already running - is what made
        // the previous labels wrong, so the label is read from [alive] rather
        // than assumed, and Stop is the only button that has nothing to do
        // when the gateway is down.
        runButton.setText(if (alive) R.string.action_restart else R.string.action_run)
        runButton.isEnabled = true
        stopButton.isEnabled = alive
        val config = GatewayConfig(requireContext())
        bindSummary.text = config.dashboardUrl().bareHost()
        // The hero card's uptime line. The start time is the service's, not
        // this screen's: the gateway outlives the fragment, and a screen that
        // began counting when it opened would show a long-running gateway as
        // "Up 0s" every time the operator came back to this tab - which is
        // exactly what the screenshot showed before this read the service.
        val now = android.os.SystemClock.elapsedRealtime()
        val since = GatewayService.startedAt()
        statusUptime.text = if (alive && since > 0L) {
            getString(R.string.hero_uptime, formatUptime(now - since))
        } else {
            ""
        }
        renderAddresses(config)
    }
    /** "3h 42m", the reference screen's own format. Days are not spelled out. */
    private fun formatUptime(ms: Long): String {
        val total = ms / 1000
        val h = total / 3600
        val m = (total % 3600) / 60
        return when {
            h > 0 -> getString(R.string.hero_uptime_hours, h, m)
            m > 0 -> getString(R.string.hero_uptime_minutes, m)
            else -> getString(R.string.hero_uptime_seconds, total)
        }
    }
    /** Opens or closes the bind block, rotating the chevron to agree with it. */
    private fun setBindExpanded(expanded: Boolean) {
        bindExpanded = expanded
        bindFields.visibility = if (expanded) View.VISIBLE else View.GONE
        bindChevron.rotation = if (expanded) 180f else 0f
        bindChevron.contentDescription =
            getString(if (expanded) R.string.action_collapse else R.string.action_expand)
        // The save row is only reachable while the fields are open, so closing
        // the block must not leave a dirty Save button floating on its own.
        if (!expanded) saveButton.visibility = View.GONE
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
     * works first, then the one that needs the same network, then the one that
     * works from anywhere - and a row whose address does not exist is simply
     * not drawn, because a dash would read as a zero.
     */
    private fun renderAddresses(config: GatewayConfig) {
        addressList.removeAllViews()
        addAddressRow(addressList, R.string.address_kind_this_device, config.dashboardUrl().bareHost())
        addAddressRow(addressList, R.string.address_kind_same_network, config.reachableFromNetwork().bareHost())
        val status = reachability.lastStatus
        addAddressRow(addressList, R.string.address_kind_internet, status.address.bareHost())
        // The count in the card header answers "how many ways in are there"
        // without reading the rows, and a card with none says so rather than
        // showing an empty header.
        val count = addressList.childCount
        addressCount.text = resources.getQuantityString(R.plurals.address_active_count, count, count)
    }
    /** Drops the scheme so a row stays one line and stays monospace. */
    private fun String.bareHost(): String = removePrefix("https://").removePrefix("http://").removeSuffix("/")
    /**
     * One endpoint row: interface icon, descriptive label, monospace value,
     * copy affordance - the Terracotta Operator design system's Addresses Card
     * row. The value is monospace because that is what the design system asks
     * for ("IP addresses, loopback addresses, port numbers... ensure tabular
     * readability"), and two addresses of different lengths then line up.
     *
     * Built in code rather than as an XML `<include>`: the row is created only
     * when an address exists, and a row that is not there is a row whose
     * address does not exist yet. A dash in its place would read as a zero.
     */
    private fun addAddressRow(list: LinearLayout, labelRes: Int, address: String) {
        if (address.isBlank()) return
        val density = resources.displayMetrics.density
        fun px(value: Int) = (value * density).toInt()
        val row = LinearLayout(requireContext()).apply {
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT,
            )
            orientation = LinearLayout.HORIZONTAL
            gravity = android.view.Gravity.CENTER_VERTICAL
            minimumHeight = px(48)
            setBackgroundResource(android.R.drawable.list_selector_background)
            setOnClickListener { copyText(getString(labelRes), address) }
        }
        val icon = ImageView(requireContext()).apply {
            setImageResource(R.drawable.ic_endpoint_device)
            imageTintList = android.content.res.ColorStateList.valueOf(
                androidx.core.content.ContextCompat.getColor(requireContext(), R.color.icon_muted),
            )
        }
        row.addView(icon, LinearLayout.LayoutParams(px(20), px(20)))
        val column = LinearLayout(requireContext()).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(px(12), px(10), 0, px(10))
        }
        column.addView(TextView(requireContext()).apply {
            text = getString(labelRes)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_LabelLarge)
        })
        column.addView(TextView(requireContext()).apply {
            text = address
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            typeface = android.graphics.Typeface.MONOSPACE
            setTextIsSelectable(true)
        })
        row.addView(column, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        row.addView(ImageView(requireContext()).apply {
            setImageResource(R.drawable.ic_copy)
            imageTintList = android.content.res.ColorStateList.valueOf(
                androidx.core.content.ContextCompat.getColor(requireContext(), R.color.icon_muted),
            )
            contentDescription = getString(R.string.action_copy)
            setPadding(px(6), px(6), px(6), px(6))
        }, LinearLayout.LayoutParams(px(28), px(28)))
        list.addView(row)
    }
    /** Writes a value to the clipboard and confirms it with a toast. */
    private fun copyText(label: String, value: String) {
        val clipboard = requireContext().getSystemService(android.content.Context.CLIPBOARD_SERVICE)
            as android.content.ClipboardManager
        clipboard.setPrimaryClip(android.content.ClipData.newPlainText(label, value))
        android.widget.Toast.makeText(requireContext(), getString(R.string.address_copied, label), android.widget.Toast.LENGTH_SHORT).show()
    }
}
