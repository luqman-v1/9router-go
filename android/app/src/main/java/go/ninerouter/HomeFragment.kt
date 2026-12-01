package go.ninerouter.app
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.fragment.app.Fragment
import androidx.lifecycle.lifecycleScope
import java.util.Locale
import kotlinx.coroutines.launch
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
    private lateinit var endpointText: TextView
    private lateinit var runButton: Button
    private lateinit var restartButton: Button
    private lateinit var stopButton: Button
    private lateinit var saveButton: Button
    private lateinit var hostInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var portInput: com.google.android.material.textfield.TextInputEditText
    private lateinit var validationText: TextView
    private lateinit var statusUptime: TextView
    private lateinit var endpointRow: View
    private lateinit var endpointCopy: android.widget.ImageView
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
    private lateinit var rtkStats: LinearLayout
    private lateinit var rtkMode: TextView
    private lateinit var rtkStatus: TextView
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
    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_home, container, false)
        statusDot = view.findViewById(R.id.status_dot)
        statusText = view.findViewById(R.id.status_text)
        endpointText = view.findViewById(R.id.endpoint_text)
        runButton = view.findViewById(R.id.button_run)
        restartButton = view.findViewById(R.id.button_restart)
        stopButton = view.findViewById(R.id.button_stop)
        saveButton = view.findViewById(R.id.button_save)
        hostInput = view.findViewById(R.id.input_host)
        portInput = view.findViewById(R.id.input_port)
        validationText = view.findViewById(R.id.validation_text)
        statusUptime = view.findViewById(R.id.status_uptime)
        endpointRow = view.findViewById(R.id.endpoint_row)
        endpointCopy = view.findViewById(R.id.endpoint_copy)
        bindHeader = view.findViewById(R.id.bind_header)
        bindFields = view.findViewById(R.id.bind_fields)
        bindSummary = view.findViewById(R.id.bind_summary)
        bindChevron = view.findViewById(R.id.bind_chevron)
        addressCount = view.findViewById(R.id.address_count)
        // The endpoint row and its copy affordance do the same job as the
        // address rows below it: get the gateway's address out of this screen.
        // The row opens the dashboard in place - that is what a tap on an
        // address is for - and the icon copies, for when the address is going
        // to a laptop on the LAN instead.
        endpointRow.setOnClickListener {
            GatewayConfig(requireContext()).dashboardUrl().let { url ->
                startActivity(android.content.Intent(android.content.Intent.ACTION_VIEW, android.net.Uri.parse(url)))
            }
        }
        endpointCopy.setOnClickListener { copyEndpoint() }
        bindHeader.setOnClickListener { setBindExpanded(!bindExpanded) }
        // Run and Stop mirror the status card above them, so the operator never
        // reads "running" next to a Run button that says otherwise. Restart is
        // its own verb rather than Run's label flipping while the gateway is
        // up: the three buttons answer "start", "restart" and "stop" without
        // the operator reading a label that changes under their thumb, and a
        // restart is the gesture that applies an edited host or port.
        runButton.setOnClickListener {
            GatewayService.start(requireContext())
        }
        restartButton.setOnClickListener {
            GatewayService.restart(requireContext())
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
        rtkStats = view.findViewById(R.id.rtk_stats)
        rtkMode = view.findViewById(R.id.rtk_mode)
        rtkStatus = view.findViewById(R.id.rtk_status)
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
        // viewLifecycleOwner, not lifecycleScope: the section is rebuilt with
        // the view, and its coroutines write to views that the fragment scope
        // would outlive. AboutFragment and SettingsFragment already follow the
        // same rule.
        reachability = ReachabilitySection(
            requireActivity(),
            viewLifecycleOwner.lifecycleScope,
            view.findViewById(R.id.reachability),
        )
        reachability.attach()
        return view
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
        loadRtkStats()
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
        val list = requireView().findViewById<LinearLayout>(R.id.system_list)
        list.removeAllViews()
        addSystemRow(list, getString(R.string.system_gateway_version), BuildConfig.GATEWAY_VERSION)
        addSystemRow(list, getString(R.string.system_app_version), BuildConfig.VERSION_NAME)
        val api = ApiClient(requireContext())
        viewLifecycleOwner.lifecycleScope.launch {
            val stats = api.get("api/settings/database/stats")
            // The fragment can be detached while the request is in flight — the
            // operator switched tabs, or the host re-created its fragments. Every
            // line below reaches for the context (getString) or the view, and
            // requireContext() on a detached fragment throws IllegalStateException
            // on the main thread, which is a crash the operator sees as the app
            // closing. The view check is what keeps it from being reached: the
            // scope above is cancelled with the view, and the check covers the
            // window between the request returning and that cancellation.
            if (view == null) return@launch
            when (stats) {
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
     * Fills the RTK Optimization card from the gateway's compression
     * analytics.
     *
     * The route is the dashboard's own (`/api/analytics/compression`), so
     * these are the same numbers the dashboard's RTK panel shows - not a
     * second implementation that could disagree with it. `period=24h` is
     * fixed rather than offered as a filter: the card answers "what is this
     * saving today", and a period picker on a card the operator glances at
     * once is a control nobody touches.
     *
     * Every field is optional on the wire: a gateway that has compressed
     * nothing yet returns a summary with zeroed totals rather than an
     * error, and a route that has moved answers 404 - both render as "no
     * compression data yet" rather than a row of zeroes that reads as a
     * measurement.
     */
    private fun loadRtkStats() {
        val api = ApiClient(requireContext())
        viewLifecycleOwner.lifecycleScope.launch {
            val result = api.get("api/analytics/compression?period=24h")
            // Same guard as loadSystemStats: the rows below are built from
            // getString and the fragment's views, both of which need an attached
            // fragment.
            if (view == null) return@launch
            when (result) {
                is ApiClient.Result.Ok -> {
                    val body = result.body
                    val saved = body.opt("totalTokensSaved")?.toString()?.toDoubleOrNull()
                    val requests = body.opt("totalRequests")?.toString()?.toDoubleOrNull()
                    val avgPct = body.opt("avgSavingsPct")?.toString()?.toDoubleOrNull()
                    rtkStats.removeAllViews()
                    if (saved != null) {
                        addSystemRow(
                            rtkStats,
                            getString(R.string.rtk_tokens_saved),
                            formatCount(saved),
                        )
                    }
                    if (avgPct != null) {
                        addSystemRow(
                            rtkStats,
                            getString(R.string.rtk_hit_rate),
                            String.format(Locale.US, "%.1f%%", avgPct),
                        )
                    }
                    if (requests != null) {
                        addSystemRow(
                            rtkStats,
                            getString(R.string.rtk_workers),
                            formatCount(requests),
                        )
                    }
                    val saving = saved != null && saved > 0
                    rtkMode.text = if (saving) {
                        getString(R.string.rtk_mode_aggressive)
                    } else {
                        getString(R.string.rtk_off)
                    }
                    rtkStatus.visibility = View.VISIBLE
                    rtkStatus.text = if (saving) {
                        getString(R.string.rtk_dedup)
                    } else {
                        getString(R.string.rtk_unavailable)
                    }
                    // The status line carries the design system's success
                    // colour while there is a saving to report and the muted
                    // text colour otherwise, so the card's own state reads
                    // from colour as well as from words.
                    rtkStatus.setTextColor(
                        if (saving) {
                            com.google.android.material.color.MaterialColors.getColor(
                                rtkStatus,
                                com.google.android.material.R.attr.colorPrimary,
                            )
                        } else {
                            com.google.android.material.color.MaterialColors.getColor(
                                rtkStatus,
                                com.google.android.material.R.attr.colorOnSurfaceVariant,
                            )
                        },
                    )
                }
                // The dashboard's own wording is kept: "unauthorized" is the
                // operator's next step (restart to re-derive the token).
                is ApiClient.Result.Unauthorized,
                is ApiClient.Result.Refused,
                is ApiClient.Result.Unreachable,
                -> {
                    rtkStats.removeAllViews()
                    rtkMode.text = getString(R.string.rtk_off)
                    rtkStatus.visibility = View.VISIBLE
                    rtkStatus.text = getString(R.string.rtk_unavailable)
                }
            }
        }
    }

    /** "1.2M", "48.3k", "912" - token counts get past five digits fast. */
    private fun formatCount(value: Double): String = when {
        value >= 1_000_000 -> String.format(Locale.US, "%.1fM", value / 1_000_000.0)
        value >= 1_000 -> String.format(Locale.US, "%.1fk", value / 1_000.0)
        else -> String.format(Locale.US, "%.0f", value)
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
        val row = TextView(requireContext()).apply {
            text = getString(R.string.system_row_format, label, value)
            setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodyMedium)
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(0, pad / 2, 0, pad / 2)
        }
        list.addView(row)
    }
    override fun onResume() {
        super.onResume()
        startPoller()
        refreshStatus()
        refreshValidation()
        // Re-read on every resume: the connector can be started or stopped from
        // the dashboard, and an address that was published while this screen
        // was in the background is the one thing here that must not be stale.
        //
        // autoStart is off here. The section's contract is that the quick
        // tunnel is offered once per visit, not re-created over an operator's
        // own choice — and a resume is not a visit: an operator who stopped the
        // tunnel, switched tabs and came back would have it published again to
        // a public *.trycloudflare.com URL. attach() keeps the one-time offer.
        reachability.refresh(autoStart = false)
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
        applyStatus(GatewayService.isRunning.get())
    }
    /**
     * Writes the address the operator typed.
     *
     * It does not restart the gateway: a host or port change only takes effect
     * on the next boot, and the operator applies it with the restart button
     * next to this one. Saying otherwise in the toast would report an action
     * that did not happen — Settings' bind card does restart, so the claim was
     * true one screen over and false here.
     */
    private fun save() {
        val problem = validate()
        if (problem != null) {
            Toast.makeText(requireContext(), problem, Toast.LENGTH_LONG).show()
            return
        }
        val config = GatewayConfig(requireContext())
        val wasRunning = GatewayService.isRunning.get()
        config.host = hostInput.text.toString().trim()
        config.port = portInput.text.toString().trim()
        Toast.makeText(
            requireContext(),
            "Address saved." + if (wasRunning) " Restart the gateway to use it." else "",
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
        statusDot.setBackgroundResource(
            if (alive) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
        statusText.text = getString(
            if (alive) R.string.launcher_status_running else R.string.launcher_status_stopped,
        )
        // Each verb keeps its own label; only their enabled state follows the
        // status. Run and Restart are always available - Run on a gateway that
        // is already up is a no-op the service absorbs, and Restart is what
        // applies an edited address - while Stop has nothing to stop when the
        // gateway is down.
        runButton.setText(R.string.action_run)
        runButton.isEnabled = true
        restartButton.isEnabled = alive
        stopButton.isEnabled = alive
        val config = GatewayConfig(requireContext())
        endpointText.text = config.dashboardUrl().bareHost()
        bindSummary.text = config.dashboardUrl().bareHost()
        // The hero card's uptime line. The start time is the service's, not
        // this screen's: the gateway outlives the fragment, and a screen that
        // began counting when it opened would show a long-running gateway as
        // "Up 0s" every time the operator came back to this tab - which is
        // exactly what the screenshot showed before this read the service.
        val now = android.os.SystemClock.elapsedRealtime()
        val since = GatewayService.startedAt.get()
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
    /** Copies the hero card's endpoint, with the toast the design system asks for. */
    private fun copyEndpoint() {
        val url = GatewayConfig(requireContext()).dashboardUrl()
        val clipboard = requireContext().getSystemService(android.content.Context.CLIPBOARD_SERVICE)
            as android.content.ClipboardManager
        clipboard.setPrimaryClip(android.content.ClipData.newPlainText(getString(R.string.action_copy), url))
        // The design system requires "an immediate tactile feedback
        // confirmation and Toast/Snackbar" on a copy: a clipboard write with no
        // visible result is indistinguishable from a missed tap.
        android.widget.Toast.makeText(requireContext(), getString(R.string.address_copied, getString(R.string.address_kind_device)), android.widget.Toast.LENGTH_SHORT).show()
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
     * works first, then the one that needs the same network, then the ones that
     * work from anywhere - and a row whose address does not exist is simply not
     * drawn, because a dash would read as a zero.
     */
    private fun renderAddresses(config: GatewayConfig) {
        addressList.removeAllViews()
        addAddressRow(addressList, R.string.address_kind_this_device, config.dashboardUrl().bareHost())
        addAddressRow(addressList, R.string.address_kind_same_network, config.reachableFromNetwork().bareHost())
        val status = reachability.lastStatus
        addAddressRow(addressList, R.string.address_kind_internet, status.address.bareHost())
        addAddressRow(addressList, R.string.address_kind_tailnet, status.tailscaleUrl.bareHost())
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
