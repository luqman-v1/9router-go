package go.ninerouter.app
import android.content.Intent
import android.net.Uri
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.RadioGroup
import android.widget.TextView
import android.widget.Toast
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import androidx.core.widget.doAfterTextChanged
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
 * Tailscale is the second connector, and it is not a fourth Cloudflare mode. It
 * publishes to the operator's own tailnet rather than the open internet, its
 * routes are its own, and it runs at the same time as a Cloudflare tunnel:
 * neither's stop touches the other. Its settings are therefore a separate
 * radio group, so choosing a Cloudflare mode never hides the auth key a
 * headless host needs and starting one connector never starts the other. What
 * varies on this side is only how the node logs in - a link the gateway hands
 * back to open once, or an auth key that authenticates without a browser.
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
) {
    private val api = TunnelApiClient(host)
    private val cfDot: View = root.findViewById(R.id.cf_dot)
    private val cfStateText: TextView = root.findViewById(R.id.cf_state)
    private val cfUrlText: TextView = root.findViewById(R.id.cf_url)
    private val cfToggleButton: Button = root.findViewById(R.id.button_cf_toggle)
    private val tsDot: View = root.findViewById(R.id.ts_dot)
    private val tsStateText: TextView = root.findViewById(R.id.ts_state)
    private val tsUrlText: TextView = root.findViewById(R.id.ts_url)
    private val tsNoteText: TextView = root.findViewById(R.id.ts_note)
    private val tsToggleButton: Button = root.findViewById(R.id.button_ts_toggle)
    private val errorText: TextView = root.findViewById(R.id.tunnel_error)
    private val repairButton: Button = root.findViewById(R.id.button_tunnel_repair)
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
    /**
     * Tailscale's own radio group: how the node logs in.
     *
     * Separate from [modeGroup] because the two groups answer different
     * questions. Cloudflare's group picks a tunnel shape - quick, named, or
     * auto-provisioned - and its fields are that shape's credentials.
     * Tailscale's group picks an authentication method, and the funnel it
     * serves through is the same either way. Holding both in one group made
     * Tailscale a fourth Cloudflare shape, and the two connectors are not a
     * choice between each other: neither's stop route touches the other, so
     * both run at once and both are configured at once.
     */
    private val tailscaleLoginGroup: RadioGroup = root.findViewById(R.id.tunnel_tailscale_group)
    private val tokenField: TextInputEditText = root.findViewById(R.id.field_token)
    private val shortIdField: TextInputEditText = root.findViewById(R.id.field_shortid)
    private val cfApiField: TextInputEditText = root.findViewById(R.id.field_cfapi)
    private val cfZoneField: TextInputEditText = root.findViewById(R.id.field_cfzone)
    private val domainField: TextInputEditText = root.findViewById(R.id.field_domain)
    private val tailscaleKeyField: TextInputEditText = root.findViewById(R.id.field_tailscale_key)
    private val hintText: TextView = root.findViewById(R.id.tunnel_hint)
    private val workerUrlField: TextInputEditText = root.findViewById(R.id.field_worker_url)
    private val stableUrlPreview: TextView = root.findViewById(R.id.tunnel_stable_url_preview)
    private val workerHintText: TextView = root.findViewById(R.id.tunnel_worker_hint)
    private val rotatedNotice: TextView = root.findViewById(R.id.tunnel_rotated_notice)
    private val tailscaleKeyLayout: TextInputLayout = root.findViewById(R.id.field_tailscale_key_layout)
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
     * Whether the gateway's host has a Tailscale CLI and a logged-in node.
     *
     * Held apart from [currentStatus] because it is a fact about a different
     * question: `status` reports whether a funnel is *up*, this reports why one
     * cannot be. On a phone the two never coincide — the gateway host here is
     * the phone itself, which has no `tailscale` on its PATH — so the card
     * would otherwise say "off" over a host that can never start it.
     *
     * `null` is "unknown", which is the state until the check answers and the
     * state again if it fails. It draws no note, because a note written from a
     * guess is a claim about the operator's host.
     */
    private var tailscaleHost: TailscaleHostState? = null
    /**
     * What the gateway said about its own Tailscale install.
     *
     * A fact about the host the gateway runs on, not about this screen: the
     * `tailscale` binary is looked up on that machine, and a phone cannot
     * install it. Reporting it here is what lets the operator act on the
     * host instead of retrying a button that cannot work.
     */
    private data class TailscaleHostState(
        val installed: Boolean,
        val loggedIn: Boolean,
        val daemonRunning: Boolean,
    )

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
        tailscaleLoginGroup.setOnCheckedChangeListener { _, _ -> applyTailscaleLoginMode() }
        cfToggleButton.setOnClickListener { onCloudflareToggle() }
        tsToggleButton.setOnClickListener { onTailscaleToggle() }
        repairButton.setOnClickListener { repair() }
        // The preview follows the two fields it is derived from, so typing in
        // either one redraws it. Without this the line would describe the
        // last value it saw and the operator would read an address the
        // gateway is not about to serve.
        shortIdField.doAfterTextChanged { renderStableUrlPreview() }
        workerUrlField.doAfterTextChanged { renderStableUrlPreview() }
        render(TunnelStatus())
        hintText.setText(R.string.tunnel_hint_quick)
        modeGroup.check(R.id.tunnel_mode_quick)
        tailscaleLoginGroup.check(R.id.tunnel_ts_login_link)
        // The one auto-start this section is allowed: a visit, not a resume.
        // onResume refreshes with autoStart = false so an operator who stopped
        // the tunnel and came back does not find it published again.
        refresh()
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
            lastKnownLive = status.live || status.tailscaleLive
            render(status)
            if (autoStart && !status.live && !status.tailscaleLive && !busy) {
                maybeStartQuick()
            }
        }
        // Read separately from the status, because the two come from different
        // routes and a settings read that fails must not take the tunnel
        // status down with it - the section still has to show whether a tunnel
        // is up when the dashboard is unreachable for a reason that has nothing
        // to do with tunnels.
        loadPasswordState()
        probeTailscaleHost(currentStatus.tailscaleAuthKey)
    }
    /**
     * Asks the gateway whether its host can run Tailscale at all.
     *
     * [authKey] is the stored key, passed so the field can be repopulated in
     * the same round trip: the operator's own key is returned by `status` and
     * re-filling it here means a restart does not force them to find it again
     * for a connector that will not start without it on a headless host.
     *
     * A failed check leaves [tailscaleHost] null, which draws no note. The
     * connector card then says only what the status said, which is true and is
     * not made truer by a guess about the host.
     */
    private fun probeTailscaleHost(authKey: String) {
        if (authKey.isNotBlank() && tailscaleKeyField.text?.toString().orEmpty().isBlank()) {
            tailscaleKeyField.setText(authKey)
        }
        scope.launch {
            val body = api.tailscaleProbe() ?: run {
                tailscaleHost = null
                renderTailscaleNote()
                return@launch
            }
            tailscaleHost = TailscaleHostState(
                installed = body.optBoolean("installed"),
                loggedIn = body.optBoolean("loggedIn"),
                daemonRunning = body.optBoolean("daemonRunning"),
            )
            renderTailscaleNote()
        }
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
        renderState(R.string.tunnel_state_starting, Connector.Cloudflare)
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
            tsToggleButton.isEnabled = true
        }
    }
    /**
     * Stops or starts Cloudflare, leaving Tailscale alone.
     *
     * Two connectors, two buttons. The gateway's stop routes are separate -
     * `api/tunnel/disable` stops cloudflared, `api/tunnel/tailscale-disable`
     * stops Funnel - and one button that stopped whichever it could left a
     * Cloudflare tunnel serving with nothing on screen to say so once
     * Tailscale was started. Each connector now has its own button, and
     * neither's action reaches the other's route.
     */
    private fun onCloudflareToggle() {
        if (busy) return
        scope.launch {
            val status = api.status()
            if (status.live) {
                stopConnector(Connector.Cloudflare) { api.disable() }
            } else {
                startCloudflareFromForm()
            }
        }
    }
    /**
     * Stops or starts Tailscale, leaving Cloudflare alone.
     *
     * The symmetric half of [onCloudflareToggle]. Starting Tailscale while a
     * Cloudflare tunnel is up is a supported state - two addresses for one
     * gateway, one public and one on the tailnet - so nothing here reads or
     * writes the Cloudflare side.
     */
    private fun onTailscaleToggle() {
        if (busy) return
        scope.launch {
            val status = api.status()
            if (status.tailscaleLive) {
                stopConnector(Connector.Tailscale) { api.tailscaleDisable() }
            } else {
                startTailscaleFromForm()
            }
        }
    }
    /**
     * Stops whichever connector [stop] names, and reports what happened.
     *
     * The result handling is shared because the failures are the same shape
     * for both connectors: a refusal carries the gateway's own reason, an
     * action-needed carries a URL to open, and an unauthorized means the CLI
     * token no longer matches the data directory. What differs is only which
     * route was called, and that is already inside [stop].
     */
    private suspend fun stopConnector(
        connector: Connector,
        stop: suspend () -> TunnelApiClient.Result,
    ) {
        busy = true
        renderState(R.string.tunnel_state_stopping, connector)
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
        if (!quick && token.isBlank() && cfApi.isBlank()) {
            Toast.makeText(host, R.string.tunnel_token_required, Toast.LENGTH_LONG).show()
            return
        }
        if (modeGroup.checkedRadioButtonId == R.id.tunnel_mode_auto && cfApi.isBlank()) {
            Toast.makeText(host, R.string.tunnel_cfapi_required, Toast.LENGTH_LONG).show()
            return
        }
        busy = true
        renderState(R.string.tunnel_state_starting, Connector.Cloudflare)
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
            tsToggleButton.isEnabled = true
        }
    }
    /**
     * Starts the gateway's Tailscale Funnel, using its own login group.
     *
     * A different connector, not a fourth Cloudflare shape: it runs on the
     * gateway's host, authenticates against Tailscale's own directory, and
     * serves through Funnel. Sending its auth key to the Cloudflare enable
     * route would start a tunnel nobody asked for, which is why this is a
     * separate call rather than a branch inside [startCloudflareFromForm].
     *
     * The key is optional and its absence is not an error: the gateway answers
     * a blank one with the login URL to open once, which is the only path on a
     * desktop operator's own machine.
     */
    private fun startTailscaleFromForm() {
        busy = true
        renderState(R.string.tunnel_state_starting, Connector.Tailscale)
        scope.launch {
            val result = api.tailscaleEnable(
                authKey = tailscaleKeyField.text?.toString()?.trim().orEmpty(),
            )
            when (result) {
                is TunnelApiClient.Result.Ok ->
                    Toast.makeText(host, R.string.tunnel_started, Toast.LENGTH_SHORT).show()
                is TunnelApiClient.Result.Refused -> {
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
                    val message = host.getString(R.string.tunnel_unauthorized)
                    render(TunnelStatus(error = message))
                    Toast.makeText(host, message, Toast.LENGTH_LONG).show()
                }
                is TunnelApiClient.Result.Unreachable ->
                    render(TunnelStatus(error = host.getString(R.string.tunnel_unreachable)))
            }
            busy = false
            renderState(
                if (currentStatus.tailscaleLive) R.string.tunnel_state_on else R.string.tunnel_state_off,
                Connector.Tailscale,
            )
            cfToggleButton.isEnabled = true
            tsToggleButton.isEnabled = true
            refresh(autoStart = false)
        }
    }
    /**
     * Opens the URL the gateway asked the operator to visit.
     *
     * Tailscale's login and Funnel-enable steps both answer with a URL rather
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
    // ---------------------------------------------------------------- render
    /**
     * Draws both connectors from the one status read.
     *
     * Each card answers for itself: its own dot, its own address, its own
     * button label. A Cloudflare tunnel that is up while Tailscale is off is
     * shown as exactly that, which is the state the single-row surface could
     * not express - it showed one row and one address, so the operator saw
     * whichever connector they had last touched and had to assume the other.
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
            nameRes = R.string.tunnel_connector_cloudflare,
            live = status.live,
            address = status.address,
        )
        renderConnector(
            dot = tsDot,
            state = tsStateText,
            url = tsUrlText,
            button = tsToggleButton,
            nameRes = R.string.tunnel_connector_tailscale,
            live = status.tailscaleLive,
            address = status.tailscaleUrl,
        )
        renderTailscaleNote()
        // Only the Cloudflare connector has an ingress rule to repoint.
        repairButton.visibility = if (status.live) View.VISIBLE else View.GONE
        renderLocalOnlyWarning(status)
        renderRotationNotice()
        renderStableUrlPreview()
    }
    /**
     * Draws one connector's card.
     *
     * [nameRes] is the connector's own phrasing rather than a shared one,
     * because Tailscale publishes to the tailnet and Cloudflare to the open
     * internet, and "the gateway is reachable from the internet" is wrong
     * about a funnel.
     */
    private fun renderConnector(
        dot: View,
        state: TextView,
        url: TextView,
        button: Button,
        nameRes: Int,
        live: Boolean,
        address: String,
    ) {
        val name = host.getString(nameRes)
        state.text = "$name — " + host.getString(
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
     * Says why the Tailscale card is off, when the host check knows.
     *
     * The card's own line is "Tailscale — off", which on this connector is
     * three different situations: the host has no CLI, the host's node is not
     * logged in, or the node is fine and only Funnel is off. The next step is
     * different for each, so the note picks the one the gateway reported.
     *
     * Hidden while a funnel is up: there is nothing left to act on, and a note
     * under a running address reads as a warning about it. Hidden when the
     * check never answered, because a note written from a guess is a claim
     * about the operator's host.
     */
    private fun renderTailscaleNote() {
        val state = tailscaleHost
        if (state == null) {
            tsNoteText.visibility = View.GONE
            return
        }
        val note = tailscaleNoteRes(state.installed, state.loggedIn, currentStatus.tailscaleLive)
        if (note == null) {
            tsNoteText.visibility = View.GONE
            return
        }
        tsNoteText.setText(note)
        tsNoteText.visibility = View.VISIBLE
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
        val localOnly = !status.live && !status.tailscaleLive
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
     * Shows a transient label on the connector being acted on.
     *
     * "Starting…" and "Stopping…" are promises about a request in flight, so
     * they belong on the connector whose button was pressed. Writing them to
     * the other card would report a connector that is not being touched, which
     * is the same falsehood the single-row surface produced - just in a new
     * place.
     */
    private fun renderState(res: Int, connector: Connector = Connector.Cloudflare) {
        val (state, dot) = when (connector) {
            Connector.Cloudflare -> cfStateText to cfDot
            Connector.Tailscale -> tsStateText to tsDot
        }
        val name = host.getString(
            if (connector == Connector.Cloudflare) {
                R.string.tunnel_connector_cloudflare
            } else {
                R.string.tunnel_connector_tailscale
            },
        )
        // A transient word, not a state: `tunnel_state_off` and
        // `tunnel_state_on` carry a whole sentence about reachability, and
        // "Cloudflare — Off — reachable only from this device" is that sentence
        // bolted onto a connector name where it is at best redundant and at
        // worst wrong - Tailscale is off the whole time Cloudflare runs.
        state.text = "$name — " + host.getString(
            when (res) {
                R.string.tunnel_state_on -> R.string.tunnel_connector_running
                R.string.tunnel_state_off -> R.string.tunnel_connector_off
                R.string.tunnel_state_starting -> R.string.tunnel_connector_starting
                else -> R.string.tunnel_connector_stopping
            },
        )
        // The transient label is a claim about this connector only, and the
        // address it was serving is still the thing to read while the request
        // is in flight, so the card's address line is left alone.
        dot.setBackgroundResource(
            if (res == R.string.tunnel_state_on) R.drawable.status_dot_running
            else R.drawable.status_dot_stopped,
        )
        cfToggleButton.isEnabled = !busy
        tsToggleButton.isEnabled = !busy
    }
    /** Which connector a transient label or action belongs to. */
    private enum class Connector { Cloudflare, Tailscale }
    internal companion object {
        /**
         * Which note the Tailscale card shows, or `null` for none.
         *
         * Pure so the three-way decision is testable without a gateway, a
         * network call, or a host: the inputs are exactly what the check
         * reported, and the output is the string resource to draw. A phone is
         * the case this exists for — the gateway host has no `tailscale` on
         * its PATH, so `installed` is false there and the operator has to be
         * told the host is the thing to fix.
         *
         * A running funnel wins over everything else: there is nothing left to
         * act on, and a note under a live address reads as a warning about it.
         */
        fun tailscaleNoteRes(installed: Boolean, loggedIn: Boolean, live: Boolean): Int? = when {
            !installed -> R.string.tunnel_ts_note_no_cli
            live -> null
            !loggedIn -> R.string.tunnel_ts_note_not_logged_in
            else -> R.string.tunnel_ts_note_logged_in
        }
        /**
         * Whether the Tailscale auth key field is shown for the chosen login
         * row, or `null` when the group has no selection yet.
         *
         * Pure, for the same reason [tailscaleNoteRes] is: the decision is
         * "does this row need a key", which is a fact about the two rows and
         * not about the screen. Kept out of the listener so the rule can be
         * asserted without an Activity, a coroutine, or a gateway behind it.
         *
         * `null` for an unselected group rather than a guess: the layout pins
         * no default and `attach()` sets one, so between inflation and
         * `attach()` there is genuinely no answer, and rendering one would
         * draw a field the operator did not ask for.
         */
        fun tailscaleKeyVisible(checkedId: Int): Boolean? = when (checkedId) {
            R.id.tunnel_ts_login_key -> true
            R.id.tunnel_ts_login_link -> false
            else -> null
        }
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
         * Pure, for the same reason as [tailscaleNoteRes]: the inputs are the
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
            val raw = workerUrl.trim().ifEmpty { "https://abc-tunnel.us" }
            val withScheme = if (raw.contains("://")) raw else "https://$raw"
            val host = withScheme
                .replace(Regex("^[a-zA-Z][a-zA-Z0-9+.-]*://"), "")
                .trimEnd('/')
            if (host.isEmpty()) return ""
            return "https://r$id.$host"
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
         * Pure, for the same reason as [tailscaleKeyVisible]: which field a
         * mode shows is a fact about the three modes, and the old single
         * radio group proved how easily it drifts when the rule lives in a
         * listener that only an Activity can reach. Asserting it here is what
         * keeps a field from being re-parented into the wrong mode.
         *
         * The Tailscale key is not a key of this map and never is: it belongs
         * to Tailscale's own group, and no Cloudflare mode has a say in it.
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
            else -> setOf(
                R.id.field_shortid_layout,
                R.id.field_worker_url_layout,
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
     *
     * The Tailscale key is never touched here: it belongs to Tailscale's own
     * group ([applyTailscaleLoginMode]), and hiding it from a Cloudflare mode
     * is what once made the two connectors one choice. Selecting Named used to
     * blank the auth key a headless gateway needs.
     */
    private fun applyMode() {
        val checked = modeGroup.checkedRadioButtonId
        val shown = modeFields(checked)
        // Every mode-owned field is walked rather than only the ones this mode
        // shows, so a field left visible by an earlier mode is hidden by this
        // one. The Tailscale key is not in the list and is not touched: it
        // belongs to Tailscale's own group, and hiding it from a Cloudflare
        // mode is what once made the two connectors one choice.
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
    /**
     * Shows the Tailscale auth key only when the operator asked for a key.
     *
     * The key is optional in the other direction too, which is why the field is
     * tied to this group rather than always shown: without one the gateway
     * answers with the login URL to open in a browser, and a field that looks
     * mandatory is one an operator with an interactive login will hunt for a
     * value to put in. Choosing "auth key" shows it because that is the path
     * that needs it.
     *
     * [hintText] is left alone: the hint describes the Cloudflare mode, and
     * overwriting it from here would make the hint change when a Tailscale row
     * is picked - the operator would see a Cloudflare hint vanish for a reason
     * that has nothing to do with the Cloudflare tunnel.
     */
    private fun applyTailscaleLoginMode() {
        tailscaleKeyLayout.visibility =
            if (tailscaleKeyVisible(tailscaleLoginGroup.checkedRadioButtonId) == true) {
                View.VISIBLE
            } else {
                View.GONE
            }
    }
}
