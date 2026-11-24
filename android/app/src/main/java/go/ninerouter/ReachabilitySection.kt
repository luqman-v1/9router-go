package go.ninerouter.app
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.DialogInterface
import android.content.Intent
import android.net.Uri
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.RadioGroup
import android.widget.TextView
import android.widget.Toast
import androidx.core.widget.doAfterTextChanged
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import org.json.JSONObject
/**
 * The reachability surface of Home: two connectors, their credentials, and the
 * gateway's own reason when it refuses.
 *
 * A section rather than an activity because it belongs to the screen an
 * operator already opens to find the gateway's address. Publishing that
 * address is the same job, and a screen that required walking away from the
 * address in order to change it was a second place for the two to drift. The
 * host activity owns the [androidx.lifecycle.lifecycleScope] passed in, so
 * every coroutine here dies with the screen that shows it.
 *
 * It reads and writes [TunnelApiClient] - the same routes the dashboard uses -
 * so there is one tunnel and one description of it. This section used to hold
 * a list of local profile *choices* and started cloudflared itself, which was a
 * second copy of state the gateway already owned: the dashboard would report a
 * running tunnel while this screen showed a disabled one, and neither was wrong
 * about its own world.
 *
 * Three Cloudflare modes, one route each. Quick needs nothing from Cloudflare
 * and is the default, because it is the only mode that can be made to work on
 * the first visit without an account. Named reuses a connector token the
 * operator already made, which keeps the address stable across restarts. Auto
 * hands the gateway a Cloudflare API token and lets it create the tunnel, the
 * ingress rule and the DNS record, leaving no dashboard step. See
 * [TunnelApiClient.enable] for how the request picks between them.
 *
 * A quick tunnel is started on open when nothing is running yet - see
 * [refresh]. The screen is opened to make the gateway reachable, and making the
 * operator press a second button for the mode that needs nothing from them is a
 * step that exists only because this was once built as an editor.
 */
class ReachabilitySection(
    private val host: android.app.Activity,
    private val scope: CoroutineScope,
    private val root: View,
    private val launchers: BackupLaunchers = NoopLaunchers,
) {
    private val api = TunnelApiClient(host)
    private val cfDot: View = root.findViewById(R.id.cf_dot)
    private val cfStateText: TextView = root.findViewById(R.id.cf_state)
    private val cfUrlText: TextView = root.findViewById(R.id.cf_url)
    private val cfToggleButton: Button = root.findViewById(R.id.button_cf_toggle)
    private val errorText: TextView = root.findViewById(R.id.tunnel_error)
    private val repairButton: Button = root.findViewById(R.id.button_tunnel_repair)
    private val exportButton: Button = root.findViewById(R.id.button_tunnel_export)
    private val importButton: Button = root.findViewById(R.id.button_tunnel_import)
    private val localOnlyWarning: TextView = root.findViewById(R.id.tunnel_local_only_warning)
    /**
     * The dashboard's own settings, read for one thing: whether a password is
     * set. The warning about a default password is a claim about the gateway's
     * stored settings, and guessing it from anything here would either miss the
     * case or invent it.
     */
    private val settingsStore = DashboardSettingsStore(ApiClient(host))
    private var settings: DashboardSettings? = null
    private val modeGroup: RadioGroup = root.findViewById(R.id.tunnel_mode_group)
    /** Which tunnel shape to start. */
    private val tokenField: TextInputEditText = root.findViewById(R.id.field_token)
    private val shortIdField: TextInputEditText = root.findViewById(R.id.field_shortid)
    private val cfApiField: TextInputEditText = root.findViewById(R.id.field_cfapi)
    private val cfZoneField: TextInputEditText = root.findViewById(R.id.field_cfzone)
    private val domainField: TextInputEditText = root.findViewById(R.id.field_domain)
    private val hintText: TextView = root.findViewById(R.id.tunnel_hint)
    private val workerUrlField: TextInputEditText = root.findViewById(R.id.field_worker_url)
    private val stableUrlPreview: TextView = root.findViewById(R.id.tunnel_stable_url_preview)
    private val workerHintText: TextView = root.findViewById(R.id.tunnel_worker_hint)
    private val rotatedNotice: TextView = root.findViewById(R.id.tunnel_rotated_notice)
    /** True while a start/stop is in flight, so a second tap cannot race it. */
    private var busy = false
    /**
     * The last liveness this section actually saw, for the label after a
     * failure.
     *
     * A failed start has no live state of its own to show, and guessing
     * "off" would be wrong if a tunnel were already up when the screen
     * opened. This is what the last status read said, so it is the one
     * honest answer available at the moment the request ends.
     */
    private var lastKnownLive = false
    /**
     * The last status this section rendered, kept so a late settings read can
     * redraw the local-only warning against the same state instead of guessing
     * whether a connector is up. The password read and the status read are two
     * coroutines on two routes, and they do not finish in a fixed order.
     */
    private var currentStatus = TunnelStatus()

    /**
     * The last status this section read, for the address card above it.
     *
     * A plain getter rather than a callback: the card is redrawn on the same
     * lifecycle events the section is, and holding a second copy of the status
     * in the host activity would be a second description of one tunnel to keep
     * in step. The host reads it after calling [refresh], which is the moment
     * both were last known.
     */
    val lastStatus: TunnelStatus get() = currentStatus

    /** Wires the controls. Idempotent per instance; called once from `onCreate`. */
    fun attach() {
        modeGroup.setOnCheckedChangeListener { _, _ -> applyMode() }
        cfToggleButton.setOnClickListener { onCloudflareToggle() }
        repairButton.setOnClickListener { repair() }
        exportButton.setOnClickListener { exportTunnel() }
        importButton.setOnClickListener { importTunnel() }
        // The preview follows the two fields it is derived from, so typing in
        // either one redraws it. Without this the line would describe the
        // last value it saw and the operator would read an address the
        // gateway is not about to serve.
        shortIdField.doAfterTextChanged { renderStableUrlPreview() }
        workerUrlField.doAfterTextChanged { renderStableUrlPreview() }
        render(TunnelStatus())
        hintText.setText(R.string.tunnel_hint_quick)
        modeGroup.check(R.id.tunnel_mode_quick)
        render(TunnelStatus())
    }

    // ---------------------------------------------------------------- state
    /**
     * Reads the live state, and starts a quick tunnel if there is none.
     *
     * The start is offered once per visit, on the state that came back: if the
     * gateway already has a tunnel, this does nothing and the section is an
     * editor from then on. That is what keeps the default honest - the button
     * is a convenience for a gateway that has never been tunnelled, not a
     * tunnel that keeps being re-created over an operator's own choice.
     *
     * A read that did not reach the gateway still gets the auto-start: the
     * service may have been killed between the dashboard opening and this
     * screen, and the app is the only thing that knows the operator asked for
     * a tunnel. Skipping it on an unreadable status would leave the section
     * showing an error on every cold open, which reads as a broken screen
     * rather than as a gateway that needs starting.
     */
    fun refresh(autoStart: Boolean = true) {
        scope.launch {
            val status = api.status()
            lastKnownLive = status.live
            render(status)
            if (autoStart && !status.live && !busy) {
                maybeStartQuick()
            }
        }
        // Read separately from the status, because the two come from different
        // routes and a settings read that fails must not take the tunnel
        // status down with it - the section still has to show whether a tunnel
        // is up when the dashboard is unreachable for a reason that has nothing
        // to do with tunnels.
        loadPasswordState()
    }

    /**
     * Reads whether the dashboard password is still the default one.
     *
     * `null` is a distinct state and is treated as "unknown", not as "no
     * password": a failed read must not claim the operator is on a default
     * password, because that would tell them to change a setting that may
     * already be set. When it is unknown the warning falls back to the plain
     * local-only line, which is true either way.
     */
    private fun loadPasswordState() {
        scope.launch {
            settings = settingsStore.load()
            renderLocalOnlyWarning(currentStatus)
        }
    }
    private fun maybeStartQuick() {
        busy = true
        renderState(R.string.tunnel_state_starting)
        scope.launch {
            when (val result = api.enable()) {
                is TunnelApiClient.Result.Ok -> {
                    Toast.makeText(host, R.string.tunnel_started, Toast.LENGTH_SHORT).show()
                    refresh(autoStart = false)
                }
                is TunnelApiClient.Result.Refused -> {
                    // The gateway's own words, kept: "enable Require login
                    // first" is the operator's next step and no reworded
                    // version of it is shorter. The stale status error is
                    // cleared rather than left above it - a cold open where
                    // the gateway is still booting would otherwise show
                    // "did not answer" under the reason the enable actually
                    // gave, which reads as two unrelated faults.
                    render(TunnelStatus(error = result.message))
                    Toast.makeText(
                        host,
                        host.getString(R.string.tunnel_failed, result.message),
                        Toast.LENGTH_LONG,
                    ).show()
                }
                is TunnelApiClient.Result.NeedsAction -> {
                    render(TunnelStatus(error = result.message))
                    offerAction(result)
                }
                is TunnelApiClient.Result.Unauthorized -> {
                    // Not a password problem and never reported as one. The
                    // gateway's data directory moved out from under the app,
                    // which regenerates the machine id the CLI token derives
                    // from. Naming the data directory is the actionable part:
                    // without it the operator goes looking for a login screen
                    // this section does not have.
                    val message = host.getString(R.string.tunnel_unauthorized)
                    render(TunnelStatus(error = message))
                    Toast.makeText(host, message, Toast.LENGTH_LONG).show()
                }
                is TunnelApiClient.Result.Unreachable -> {
                    // The gateway is not up, and a tunnel needs it: cloudflared
                    // points at the gateway's port, so starting one against a
                    // stopped gateway publishes an address that serves a 502.
                    // Say which thing to start, because the operator came here
                    // to be reachable and this is the step in the way.
                    render(TunnelStatus(error = host.getString(R.string.tunnel_unreachable)))
                }
            }
            busy = false
            // Whatever the outcome, the "Starting…" label was a promise about
            // a request that is now finished. Leaving it up after a failure
            // reads as a tunnel that is still coming up, which is the one
            // state this section must never report falsely - the operator
            // waits for an address that will never arrive. The error already
            // rendered above is kept: re-reading status here would overwrite
            // the specific reason with the generic one from the same failed
            // call.
            renderState(if (lastKnownLive) R.string.tunnel_state_on else R.string.tunnel_state_off)
            cfToggleButton.isEnabled = true
        }
    }

    /**
     * Stops or starts the tunnel the form asks for.
     *
     * One connector, one button: whether it is running decides the label.
     */
    private fun onCloudflareToggle() {
        if (busy) return
        scope.launch {
            val status = api.status()
            if (status.live) {
                stopConnector { api.disable() }
            } else {
                startCloudflareFromForm()
            }
        }
    }
    /**
     * Stops the tunnel and reports what happened.
     *
     * The failure shapes are the gateway's own: a refusal carries its reason,
     * an action-needed carries a URL to open, and an unauthorized means the CLI
     * token no longer matches the data directory.
     */
    private suspend fun stopConnector(
        stop: suspend () -> TunnelApiClient.Result,
    ) {
        busy = true
        renderState(R.string.tunnel_state_stopping)
        when (val result = stop()) {
            is TunnelApiClient.Result.Ok ->
                Toast.makeText(host, R.string.tunnel_stopped, Toast.LENGTH_SHORT).show()
            is TunnelApiClient.Result.Refused -> render(TunnelStatus(error = result.message))
            is TunnelApiClient.Result.NeedsAction -> {
                render(TunnelStatus(error = result.message))
                offerAction(result)
            }
            is TunnelApiClient.Result.Unauthorized ->
                render(TunnelStatus(error = host.getString(R.string.tunnel_unauthorized)))
            is TunnelApiClient.Result.Unreachable -> render(TunnelStatus(error = result.reason))
        }
        busy = false
        refresh(autoStart = false)
    }

    /**
     * Starts the Cloudflare tunnel the form asks for.
     *
     * The mode is read from the radios and the matching fields are sent, so an
     * empty field is a validation error here rather than an empty string the
     * server has to guess about: the server treats a blank token as "quick
     * tunnel", which would silently start the wrong mode.
     */
    private fun startCloudflareFromForm() {
        val quick = modeGroup.checkedRadioButtonId == R.id.tunnel_mode_quick
        val token = tokenField.text?.toString()?.trim().orEmpty()
        val shortId = shortIdField.text?.toString()?.trim().orEmpty()
        val cfApi = cfApiField.text?.toString()?.trim().orEmpty()
        val cfZone = cfZoneField.text?.toString()?.trim().orEmpty()
        val domain = domainField.text?.toString()?.trim().orEmpty()
        // A blank hostname is a question, not an error: the gateway owns the
        // tunnel's address, and it already knows the hostname an auto-provisioned
        // or previously-configured tunnel answers on. Sitting behind the token
        // check because it only applies once there is a tunnel to ask about.
        val domainLayout = root.findViewById<TextInputLayout>(R.id.field_domain_layout)
        if (!quick && (token.isNotBlank() || cfApi.isNotBlank()) && domain.isBlank()) {
            domainLayout.helperText = host.getString(R.string.tunnel_domain_checking)
            domainLayout.isHelperTextEnabled = true
            probeLiveDomain()
        }
        if (!quick && token.isBlank() && cfApi.isBlank()) {
            Toast.makeText(host, R.string.tunnel_token_required, Toast.LENGTH_LONG).show()
            return
        }
        if (modeGroup.checkedRadioButtonId == R.id.tunnel_mode_auto && cfApi.isBlank()) {
            Toast.makeText(host, R.string.tunnel_cfapi_required, Toast.LENGTH_LONG).show()
            return
        }
        busy = true
        renderState(R.string.tunnel_state_starting)
        scope.launch {
            val result = api.enable(
                token = token,
                shortId = shortId,
                customDomain = domain,
                cfApiToken = cfApi,
                cfZone = cfZone,
                workerUrl = workerUrlField.text?.toString()?.trim().orEmpty(),
            )
            when (result) {
                is TunnelApiClient.Result.Ok -> {
                    Toast.makeText(host, R.string.tunnel_started, Toast.LENGTH_SHORT).show()
                    refresh(autoStart = false)
                }
                is TunnelApiClient.Result.Refused -> {
                    // The gateway's own words, kept: "enable Require login
                    // first" is the operator's next step and no reworded
                    // version of it is shorter. The stale status error is
                    // cleared rather than left above it - a cold open where
                    // the gateway is still booting would otherwise show
                    // "did not answer" under the reason the enable actually
                    // gave, which reads as two unrelated faults.
                    render(TunnelStatus(error = result.message))
                    Toast.makeText(
                        host,
                        host.getString(R.string.tunnel_failed, result.message),
                        Toast.LENGTH_LONG,
                    ).show()
                }
                is TunnelApiClient.Result.NeedsAction -> {
                    render(TunnelStatus(error = result.message))
                    offerAction(result)
                }
                is TunnelApiClient.Result.Unauthorized -> {
                    // Not a password problem and never reported as one. The
                    // gateway's data directory moved out from under the app,
                    // which regenerates the machine id the CLI token derives
                    // from. Naming the data directory is the actionable part:
                    // without it the operator goes looking for a login screen
                    // this section does not have.
                    val message = host.getString(R.string.tunnel_unauthorized)
                    render(TunnelStatus(error = message))
                    Toast.makeText(host, message, Toast.LENGTH_LONG).show()
                }
                is TunnelApiClient.Result.Unreachable ->
                    render(TunnelStatus(error = host.getString(R.string.tunnel_unreachable)))
            }
            busy = false
            // Same reason as the auto-start path: "Starting…" outlived its
            // request, and a label that says a tunnel is coming up when the
            // call has already failed is worse than no label.
            renderState(if (lastKnownLive) R.string.tunnel_state_on else R.string.tunnel_state_off)
            cfToggleButton.isEnabled = true
        }
    }

    /**
     * Asks the gateway which hostname this tunnel already answers on.
     *
     * The read only: an enable with a blank customDomain is exactly what the
     * gateway's own auto-provisioning path does, so this is the same question
     * the gateway answers for itself. The helper text is the only thing that
     * changes, so an operator who left the field blank is told the address
     * rather than left to guess whether the field was required.
     *
     * A failure keeps the "checking" line rather than clearing it: the gateway
     * is mid-enable at this point, and the address is only knowable once it
     * answers. The result is not written into [domainField] - overwriting a
     * field the operator deliberately left blank is how a value they never
     * typed ends up saved as though they had.
     */
    private fun probeLiveDomain() {
        val layout = root.findViewById<TextInputLayout>(R.id.field_domain_layout)
        scope.launch {
            val status = api.status()
            val live = status.publicUrl.ifBlank { status.tunnelUrl }
            layout.helperText = if (live.isNotBlank()) {
                host.getString(R.string.tunnel_domain_live, live)
            } else {
                host.getString(R.string.tunnel_domain_unknown)
            }
        }
    }

    /**
     * Opens the URL the gateway asked the operator to visit.
     *
     * Cloudflare's enable step answers with a URL rather
     * than an error: the gateway has done everything it can from the server
     * side and the remaining action is in a browser the gateway cannot open.
     * A toast that names the URL without opening it would leave the operator
     * retyping it off a phone screen.
     */
    private fun offerAction(r: TunnelApiClient.Result.NeedsAction) {
        if (r.actionUrl.isBlank()) return
        Toast.makeText(
            host,
            host.getString(R.string.tunnel_action_required, r.message),
            Toast.LENGTH_LONG,
        ).show()
        runCatching {
            host.startActivity(
                Intent(Intent.ACTION_VIEW, Uri.parse(r.actionUrl)),
            )
        }
    }
    /**
     * Repoints the ingress rule at this gateway's own origin.
     *
     * Offered whenever a tunnel is up, because moving the gateway to a new port
     * leaves the rule pointing at the old one and the tunnel then answers from
     * a port nothing is listening on. Doing it without a stop/start keeps the
     * address stable, which is the one thing a named tunnel is for.
     */
    private fun repair() {
        if (busy) return
        busy = true
        scope.launch {
            when (val r = api.repairOrigin()) {
                is TunnelApiClient.Result.Ok ->
                    Toast.makeText(host, R.string.tunnel_repaired, Toast.LENGTH_SHORT).show()
                is TunnelApiClient.Result.Refused -> render(TunnelStatus(error = r.message))
                is TunnelApiClient.Result.NeedsAction -> {
                    render(TunnelStatus(error = r.message))
                    offerAction(r)
                }
                is TunnelApiClient.Result.Unauthorized ->
                    render(TunnelStatus(error = host.getString(R.string.tunnel_unauthorized)))
                is TunnelApiClient.Result.Unreachable -> render(TunnelStatus(error = r.reason))
            }
            busy = false
            refresh(autoStart = false)
        }
    }
    // ---------------------------------------------------------------- backup
    /** The export document the operator chose to keep, until the picker answers. */
    private var exportText = ""
    /**
     * Packs the form's fields into the export document and asks where it
     * goes: the clipboard for the chat-with-yourself move, or a file the
     * operator keeps in a place the phone's storage does not.
     *
     * The mode is read from the radios the same way [startCloudflareFromForm]
     * does, and the fields the gateway reports that the form has no boxes for
     * come from the last status read. The gate is carried from the stored
     * settings, not the form: the backup is a claim that "this gateway will
     * accept this tunnel", and the only honest source for that claim is the
     * settings row the gate actually reads.
     */
    private fun exportTunnel() {
        if (busy) return
        scope.launch {
            val status = api.status()
            val settings = settingsStore.load()
            val mode =
                when (modeGroup.checkedRadioButtonId) {
                    R.id.tunnel_mode_named -> "named"
                    R.id.tunnel_mode_auto -> "auto"
                    else -> "quick"
                }
            val fields = mapOf(
                "shortId" to shortIdField.text?.toString().orEmpty(),
                // Deliberately empty: the mapping service is fixed at
                // abc-tunnel.us for a quick tunnel, so carrying a value here
                // would export a field the app no longer shows and restore a
                // host the operator never chose in this app. Empty means the
                // gateway is not sent `tunnelWorkerUrl` at all, so an import
                // leaves an existing override untouched instead of rewriting
                // it from a screen that has no business owning it.
                "workerUrl" to "",
                "token" to tokenField.text?.toString().orEmpty(),
                "cfApiToken" to cfApiField.text?.toString().orEmpty(),
                "cfZone" to cfZoneField.text?.toString().orEmpty(),
                "customDomain" to domainField.text?.toString().orEmpty(),
            )
            exportText = TunnelBackup.build(
                mode = mode,
                fields = fields,
                status = status,
                requireLogin = settings?.requireLogin == true,
                requireApiKey = settings?.requireApiKey == true,
            ).toString(2)
            MaterialAlertDialogBuilder(host)
                .setTitle(R.string.tunnel_export_title)
                .setItems(
                    arrayOf(
                        host.getString(R.string.tunnel_export_copy),
                        host.getString(R.string.tunnel_export_save),
                    ),
                    DialogInterface.OnClickListener { _, which ->
                        if (which == 0) copyExport() else startExportPicker()
                    },
                )
                .show()
        }
    }
    /** Copies the export to the clipboard and says so. */
    private fun copyExport() {
        val clip = host.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        clip.setPrimaryClip(ClipData.newPlainText("9router tunnel backup", exportText))
        Toast.makeText(host, R.string.tunnel_export_done, Toast.LENGTH_SHORT).show()
    }
    /** Asks the document picker where to write the export. */
    private fun startExportPicker() {
        launchers.createExport { uri -> onExportPicked(uri) }
    }
    /** The export picker answered: write the document it chose. */
    fun onExportPicked(uri: Uri?) {
        if (uri == null) return
        scope.launch {
            val ok = runCatching {
                host.contentResolver.openOutputStream(uri)?.use { it.write(exportText.toByteArray(Charsets.UTF_8)) }
            }.getOrNull()
            Toast.makeText(
                host,
                if (ok != null) R.string.tunnel_export_done else R.string.tunnel_export_failed,
                if (ok != null) Toast.LENGTH_SHORT else Toast.LENGTH_LONG,
            ).show()
        }
    }
    /** Offers the two ways a backup can come back: a file or the clipboard. */
    private fun importTunnel() {
        if (busy) return
        MaterialAlertDialogBuilder(host)
            .setTitle(R.string.tunnel_import_title)
            .setItems(
                arrayOf(
                    host.getString(R.string.tunnel_import_file),
                    host.getString(R.string.tunnel_import_paste),
                ),
                DialogInterface.OnClickListener { _, which ->
                    if (which == 0) startImportPicker() else applyImport(pasteImport())
                },
            )
            .show()
    }
    /** The document the operator chose to restore. */
    private fun startImportPicker() {
        launchers.openImport { uri -> onImportPicked(uri) }
    }
    /** The backup from the clipboard, or null when it is not one. */
    private fun pasteImport(): TunnelBackup.Identity? {
        val clip = host.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        val text = clip.primaryClip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(host)?.toString()
        return text?.let(TunnelBackup::parse)
    }
    /** The import picker answered: read the file, then apply it. */
    fun onImportPicked(uri: Uri?) {
        if (uri == null) return
        scope.launch {
            val stream = host.contentResolver.openInputStream(uri)
            val text = runCatching { stream?.use { it.readBytes().toString(Charsets.UTF_8) } }.getOrNull()
            applyImport(text?.let(TunnelBackup::parse))
        }
    }
    /**
     * Applies a parsed backup.
     *
     * The order is deliberate. The gate first, because a restore that starts
     * a tunnel the gateway will not expose is a restore that looks done and
     * is not - and the gate is the one refusal an operator can act on. The
     * fields next, so the form shows what is about to start. The enable last,
     * in the mode the backup names: a named tunnel started as a quick one
     * answers on a different address, and the address is the whole point of
     * the restore.
     */
    private fun applyImport(identity: TunnelBackup.Identity?) {
        if (identity == null) {
            Toast.makeText(host, R.string.tunnel_import_not_backup, Toast.LENGTH_LONG).show()
            return
        }
        if (!identity.knownVersion) {
            Toast.makeText(host, R.string.tunnel_import_unknown_version, Toast.LENGTH_LONG).show()
            return
        }
        scope.launch {
            if (identity.requireLogin || identity.requireApiKey) {
                val gate = settingsStore.save(
                    linkedMapOf(
                        "requireLogin" to identity.requireLogin,
                        "requireApiKey" to identity.requireApiKey,
                    ),
                )
                if (gate.isFailure) {
                    Toast.makeText(host, R.string.tunnel_import_gate_failed, Toast.LENGTH_LONG).show()
                    return@launch
                }
            }
            // The radio follows the backup's mode, and the mode's fields are
            // filled only into the ones that mode shows - a named backup must
            // not leave its token sitting where the quick view would send it.
            modeGroup.check(
                when (identity.mode) {
                    "named" -> R.id.tunnel_mode_named
                    "auto" -> R.id.tunnel_mode_auto
                    else -> R.id.tunnel_mode_quick
                },
            )
            fillFromBackup(identity)
            busy = true
            renderState(R.string.tunnel_state_starting)
            when (val result = api.enable(
                token = identity.token,
                shortId = identity.shortId,
                customDomain = identity.customDomain,
                cfApiToken = identity.cfApiToken,
                cfAccountId = identity.cfAccountId,
                cfZone = identity.cfZone,
                workerUrl = identity.workerUrl,
            )) {
                is TunnelApiClient.Result.Ok ->
                    Toast.makeText(host, R.string.tunnel_import_done, Toast.LENGTH_SHORT).show()
                is TunnelApiClient.Result.Refused -> render(TunnelStatus(error = result.message))
                is TunnelApiClient.Result.NeedsAction -> {
                    render(TunnelStatus(error = result.message))
                    offerAction(result)
                }
                is TunnelApiClient.Result.Unauthorized ->
                    render(TunnelStatus(error = host.getString(R.string.tunnel_unauthorized)))
                is TunnelApiClient.Result.Unreachable -> render(TunnelStatus(error = result.reason))
            }
            busy = false
            refresh(autoStart = false)
        }
    }
    /**
     * Writes the backup into the form, only into fields the current mode
     * shows.
     */
    private fun fillFromBackup(identity: TunnelBackup.Identity) {
        val shown = modeFields(modeGroup.checkedRadioButtonId)
        if (R.id.field_shortid_layout in shown) fillIfEmpty(shortIdField, identity.shortId)
        if (R.id.field_worker_url_layout in shown) fillIfEmpty(workerUrlField, identity.workerUrl)
        if (R.id.field_token_layout in shown) fillIfEmpty(tokenField, identity.token)
        if (R.id.field_cfapi_layout in shown) fillIfEmpty(cfApiField, identity.cfApiToken)
        if (R.id.field_cfzone_layout in shown) fillIfEmpty(cfZoneField, identity.cfZone)
        if (R.id.field_domain_layout in shown) fillIfEmpty(domainField, identity.customDomain)
    }
    /**
     * The two document pickers, owned by the host fragment.
     *
     * A fragment is the only thing that can launch a result-returning intent
     * and have the answer come back to itself - an activity launch from here
     * would answer the activity, which does not forward to this screen. The
     * fragment registers its launchers before [attach] and hands them in, so
     * the section stays a view-level component with no fragment of its own.
     * Both callbacks get the document's `Uri`, or null when the operator
     * cancelled.
     */
    interface BackupLaunchers {
        fun createExport(onResult: (Uri?) -> Unit)
        fun openImport(onResult: (Uri?) -> Unit)
    }
    /** The default: the pickers do nothing. Only a host that wires them in can export to or import from a file. */
    private object NoopLaunchers : BackupLaunchers {
        override fun createExport(onResult: (Uri?) -> Unit) {}
        override fun openImport(onResult: (Uri?) -> Unit) {}
    }
    // ---------------------------------------------------------------- render
    /**
     * Draws the connector from the one status read.
     *
     * One card, one dot, one address, one button: whether it is running
     * decides what each of them says.
     */
    private fun render(status: TunnelStatus) {
        currentStatus = status
        // The gateway's own values, so a restart does not make the operator
        // re-enter them. Each field is only filled when it is empty: the
        // operator may be mid-edit, and overwriting what they typed with the
        // same value from the gateway loses the caret and reads as the field
        // fighting back.
        //
        // `workerUrl` comes back as the effective mapping service — the
        // gateway applies `tunnelWorkerUrl` on enable and reports what it
        // resolved to — so the field shows the address actually in use rather
        // than a setting the operator cannot see.
        fillIfEmpty(shortIdField, status.shortId)
        fillIfEmpty(workerUrlField, status.workerUrl)
        fillIfEmpty(tokenField, status.token)
        fillIfEmpty(cfApiField, status.cfApiToken)
        errorText.text = status.friendlyError
        errorText.visibility = if (status.error.isBlank()) View.GONE else View.VISIBLE
        renderConnector(
            dot = cfDot,
            state = cfStateText,
            url = cfUrlText,
            button = cfToggleButton,
            live = status.live,
            address = status.address,
        )
        // Only a running tunnel has an ingress rule to repoint.
        repairButton.visibility = if (status.live) View.VISIBLE else View.GONE
        renderLocalOnlyWarning(status)
        renderRotationNotice()
        renderStableUrlPreview()
    }
    /**
     * Draws the connector's card: dot, address, button label.
     */
    private fun renderConnector(
        dot: View,
        state: TextView,
        url: TextView,
        button: Button,
        live: Boolean,
        address: String,
    ) {
        state.text = host.getString(
            if (live) R.string.tunnel_connector_running else R.string.tunnel_connector_off,
        )
        dot.setBackgroundResource(
            if (live) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
        url.text = address
        url.visibility = if (address.isBlank()) View.GONE else View.VISIBLE
        button.setText(if (live) R.string.tunnel_disable else R.string.tunnel_enable)
        button.isEnabled = !busy
    }

    /**
     * The "only this device" line, and the password warning under it.
     *
     * Two different things get said here, and merging them would lose the
     * actionable half. When the dashboard password is still the default one,
     * the line names the setting that has to change and why - the gateway
     * refuses a remote login on a default password
     * (`mustChangeDefaultPassword`), so the tunnel cannot work until it is
     * set. When a password is already set, the line simply says the gateway is
     * local and a tunnel is what changes that.
     *
     * Hidden entirely when a connector is up: there is nothing local-only
     * about a gateway that is being published.
     */
    private fun renderLocalOnlyWarning(status: TunnelStatus) {
        val localOnly = !status.live
        if (!localOnly) {
            localOnlyWarning.visibility = View.GONE
            return
        }
        val hasPassword = settings?.hasPassword == true
        localOnlyWarning.setText(
            if (hasPassword) {
                R.string.tunnel_local_only_secured
            } else {
                R.string.tunnel_local_only_default_password
            },
        )
        localOnlyWarning.visibility = View.VISIBLE
    }

    /**
     * Shows a transient label while a start or stop is in flight.
     *
     * A word, not a state: `tunnel_state_on` and `tunnel_state_off` carry a
     * whole sentence about reachability, and "Off — reachable only from this
     * device" is that sentence bolted onto a label whose whole job is to say a
     * request is running.
     */
    private fun renderState(res: Int) {
        cfStateText.text = host.getString(
            when (res) {
                R.string.tunnel_state_on -> R.string.tunnel_connector_running
                R.string.tunnel_state_off -> R.string.tunnel_connector_off
                R.string.tunnel_state_starting -> R.string.tunnel_connector_starting
                else -> R.string.tunnel_connector_stopping
            },
        )
        // The transient label is a claim about the request in flight, and the
        // address the tunnel was serving is still the thing to read while it
        // runs, so the card's address line is left alone.
        cfDot.setBackgroundResource(
            if (res == R.string.tunnel_state_on) R.drawable.status_dot_running
            else R.drawable.status_dot_stopped,
        )
        cfToggleButton.isEnabled = !busy
    }

    internal companion object {
        /**
         * The stable URL the current stable ID and mapping service produce.
         *
         * The shape mirrors what the gateway serves: the mapping service
         * records `r<shortId>` as a subdomain of its own host, so
         * `https://abc-tunnel.us` with id `ajaja` becomes
         * `https://rajaja.abc-tunnel.us`. Derived from the fields the
         * operator is editing, so the preview follows what they type,
         * including a self-hosted mapping service, instead of describing an
         * address they have to assemble in their head.
         *
         * Pure, for the same reason as the rules above: the inputs are the
         * two field values and the output is the address, which is a fact
         * about them and not about the screen.
         *
         * An empty id returns `""` — the gateway then picks a random one, so
         * there is no address to preview. A scheme is added when the operator
         * typed a bare host, and trailing slashes are dropped, because
         * `https://r<id>.host/` is not the address the mapping serves.
         */
        fun stableUrl(shortId: String, workerUrl: String): String {
            val id = shortId.trim()
            if (id.isEmpty()) return ""
            // One implementation of "bare host of the mapping service" lives in
            // TunnelModel. Two copies is how the published address and the
            // previewed address drift apart, and this preview exists precisely
            // to be the address the operator will hand out.
            return "https://r$id.${TunnelModel.workerHost(workerUrl)}"
        }
        /**
         * The address the tunnel used to serve, when the gateway reports it
         * changed, or `""` when it has not.
         *
         * A quick tunnel rotates its hostname on every reconnect and the
         * stable alias absorbs it, so the only thing that breaks is an
         * address the operator copied by hand earlier. Naming it is what
         * makes that copy actionable instead of silently dead.
         *
         * The comparison is the live address against the previous one, both
         * from the same status read: `previousUrl` is only populated when a
         * rotation actually happened, and it is set to the URL the tunnel
         * served before the change, so an equal pair means "no change".
         */
        fun rotatedPreviousUrl(previousUrl: String, currentUrl: String): String {
            if (previousUrl.isBlank() || currentUrl.isBlank()) return ""
            if (previousUrl == currentUrl) return ""
            return previousUrl
        }
        /**
         * Which fields the chosen Cloudflare mode shows.
         *
         * A named tunnel needs a connector token; auto-provisioning needs a
         * Cloud API token and, to create the DNS record, the zone it lives in.
         * Quick needs neither and is the only mode with a stable ID to type,
         * because it is the only mode whose address rotates — the mapping
         * service is what turns that ID into an address that survives the
         * rotation.
         *
         * Pure, for the same reason as the connector rules below: which field
         * a mode shows is a fact about the three modes, and the old single
         * radio group proved how easily it drifts when the rule lives in a
         * listener that only an Activity can reach. Asserting it here is what
         * keeps a field from being re-parented into the wrong mode.
         */
        fun modeFields(checkedId: Int): Set<Int> = when (checkedId) {
            R.id.tunnel_mode_named -> setOf(
                R.id.field_token_layout,
                R.id.field_domain_layout,
            )
            R.id.tunnel_mode_auto -> setOf(
                R.id.field_cfapi_layout,
                R.id.field_cfzone_layout,
                R.id.field_domain_layout,
            )
            // Quick is the default, so an unselected group resolves to it.
            //
            // Only the stable ID is here. The domain is fixed at
            // abc-tunnel.us, so the mapping-service field is not a choice the
            // quick path offers: a mistyped host there produces an address that
            // resolves nowhere, and the operator has no way to tell a typo from
            // a registry problem. `workerUrlField` stays in the layout and is
            // still read - it carries the override a gateway may already have
            // from the web dashboard - it is simply not shown.
            else -> setOf(
                R.id.field_shortid_layout,
            )
        }
    }
    /** Fills [field] with [value] only when the operator has not typed into it. */
    private fun fillIfEmpty(field: TextInputEditText, value: String) {
        if (value.isNotBlank() && field.text?.toString().orEmpty().isBlank()) {
            field.setText(value)
        }
    }
    /**
     * The preview line, or hidden when there is nothing to preview.
     *
     * Hidden while the tunnel is running: the live address is already on the
     * card above, and a second line describing an address that is not the one
     * being served is worse than no line. Hidden in the two modes whose
     * address is fixed — a named tunnel's hostname and an auto-provisioned
     * DNS record are both set on the Cloudflare side, so there is no mapping
     * service to preview from.
     */
    private fun renderStableUrlPreview() {
        val quick = modeGroup.checkedRadioButtonId == R.id.tunnel_mode_quick
        val url = stableUrl(
            shortIdField.text?.toString().orEmpty(),
            workerUrlField.text?.toString().orEmpty(),
        )
        val show = quick && url.isNotEmpty() && !currentStatus.live
        stableUrlPreview.text =
            if (show) host.getString(R.string.tunnel_stable_url_preview, url) else ""
        stableUrlPreview.visibility = if (show) View.VISIBLE else View.GONE
        workerHintText.visibility = if (quick) View.VISIBLE else View.GONE
    }
    /**
     * The rotation notice, or hidden when the address has not changed.
     *
     * Only shown while the tunnel is actually running: a previous address on
     * a stopped tunnel is a stale one from an earlier session, and pointing
     * the operator at it would have them fix a client that is already gone.
     */
    private fun renderRotationNotice() {
        val previous = rotatedPreviousUrl(currentStatus.previousUrl, currentStatus.address)
        val show = currentStatus.live && previous.isNotEmpty()
        rotatedNotice.text =
            if (show) host.getString(R.string.tunnel_rotated_notice, previous) else ""
        rotatedNotice.visibility = if (show) View.VISIBLE else View.GONE
    }
    /**
     * Shows the Cloudflare fields the chosen mode needs, and its hint.
     *
     * A named tunnel needs a connector token; auto-provisioning needs a Cloud
     * API token and, to create the DNS record, the zone it lives in. Quick
     * needs neither, and hiding the fields is what makes that obvious rather
     * than a paragraph the operator has to read.
     */
    private fun applyMode() {
        val checked = modeGroup.checkedRadioButtonId
        val shown = modeFields(checked)
        // Every mode-owned field is walked rather than only the ones this mode
        // shows, so a field left visible by an earlier mode is hidden by this
        // one.
        for (id in modeFields(R.id.tunnel_mode_quick) +
            modeFields(R.id.tunnel_mode_named) +
            modeFields(R.id.tunnel_mode_auto)
        ) {
            val layout = root.findViewById<TextInputLayout>(id)
            layout.visibility = if (id in shown) View.VISIBLE else View.GONE
        }
        hintText.setText(
            when (checked) {
                R.id.tunnel_mode_named -> R.string.tunnel_hint_named
                R.id.tunnel_mode_auto -> R.string.tunnel_hint_auto
                else -> R.string.tunnel_hint_quick
            },
        )
        renderStableUrlPreview()
    }
}
