package go.ninerouter.app

import android.os.Bundle
import android.view.View
import android.widget.Button
import android.widget.RadioButton
import android.widget.RadioGroup
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AppCompatActivity
import androidx.lifecycle.lifecycleScope
import com.google.android.material.appbar.MaterialToolbar
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout
import kotlinx.coroutines.launch

/**
 * The tunnels screen, driven by the gateway's own tunnel API.
 *
 * This screen used to hold a list of local profile *choices* and started
 * cloudflared itself. That was a second copy of state the gateway already
 * owned, and the two could disagree: the dashboard would report a running
 * tunnel while this screen showed a disabled one, and neither was wrong about
 * its own world. It now reads and writes [TunnelApiClient] - the same routes
 * the dashboard uses - so there is one tunnel and one description of it.
 *
 * Three modes, one route each. Quick needs nothing from Cloudflare and is the
 * default, because it is the only mode that can be made to work on the first
 * visit without an account. Named reuses a connector token the operator
 * already made, which keeps the address stable across restarts. Auto hands the
 * gateway a Cloudflare API token and lets it create the tunnel, the ingress
 * rule and the DNS record, leaving no dashboard step. See
 * [TunnelApiClient.enable] for how the request picks between them.
 *
 * Quick tunnel is started on open when nothing is running yet - see
 * [maybeStartQuick]. The screen is opened to make the gateway reachable, and
 * making the operator press a second button for the mode that needs nothing
 * from them is a step that exists only because the screen was built as an
 * editor.
 */
class TunnelsActivity : AppCompatActivity() {
    private lateinit var api: TunnelApiClient
    private lateinit var drawer: NavDrawer

    private lateinit var dot: View
    private lateinit var stateText: TextView
    private lateinit var urlText: TextView
    private lateinit var errorText: TextView
    private lateinit var toggleButton: Button
    private lateinit var repairButton: Button
    private lateinit var modeGroup: RadioGroup
    private lateinit var tokenField: TextInputEditText
    private lateinit var shortIdField: TextInputEditText
    private lateinit var cfApiField: TextInputEditText
    private lateinit var cfZoneField: TextInputEditText
    private lateinit var domainField: TextInputEditText
    private lateinit var tailscaleKeyField: TextInputEditText
    private lateinit var hintText: TextView

    private lateinit var tokenLayout: TextInputLayout
    private lateinit var shortIdLayout: TextInputLayout
    private lateinit var cfApiLayout: TextInputLayout
    private lateinit var cfZoneLayout: TextInputLayout
    private lateinit var domainLayout: TextInputLayout
    private lateinit var tailscaleKeyLayout: TextInputLayout

    /** True while a start/stop is in flight, so a second tap cannot race it. */
    private var busy = false
    /**
     * The last liveness this screen actually saw, for the label after a
     * failure.
     *
     * A failed start has no live state of its own to show, and guessing
     * "off" would be wrong if a tunnel were already up when the screen
     * opened. This is what the last status read said, so it is the one
     * honest answer available at the moment the request ends.
     */
    private var lastKnownLive = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_tunnels)
        api = TunnelApiClient(this)
        dot = findViewById(R.id.tunnel_dot)
        stateText = findViewById(R.id.tunnel_state)
        urlText = findViewById(R.id.tunnel_url)
        errorText = findViewById(R.id.tunnel_error)
        toggleButton = findViewById(R.id.button_tunnel_toggle)
        repairButton = findViewById(R.id.button_tunnel_repair)
        modeGroup = findViewById(R.id.tunnel_mode_group)
        tokenField = findViewById(R.id.field_token)
        shortIdField = findViewById(R.id.field_shortid)
        cfApiField = findViewById(R.id.field_cfapi)
        cfZoneField = findViewById(R.id.field_cfzone)
        domainField = findViewById(R.id.field_domain)
        tailscaleKeyField = findViewById(R.id.field_tailscale_key)
        hintText = findViewById(R.id.tunnel_hint)
        tokenLayout = findViewById(R.id.field_token_layout)
        shortIdLayout = findViewById(R.id.field_shortid_layout)
        cfApiLayout = findViewById(R.id.field_cfapi_layout)
        cfZoneLayout = findViewById(R.id.field_cfzone_layout)
        domainLayout = findViewById(R.id.field_domain_layout)
        tailscaleKeyLayout = findViewById(R.id.field_tailscale_key_layout)

        // The app bar's title, hamburger and header come from NavDrawer.attach.
        drawer = NavDrawer(
            host = this,
            drawer = findViewById(R.id.drawer_layout),
            toolbar = findViewById(R.id.app_bar),
            navigation = findViewById(R.id.nav_view),
            current = NavDrawer.Destination.Tunnels,
        )
        drawer.attach()

        modeGroup.setOnCheckedChangeListener { _, _ -> applyMode() }
        toggleButton.setOnClickListener { onToggle() }
        repairButton.setOnClickListener { repair() }

        render(TunnelStatus())
        hintText.setText(R.string.tunnel_hint_quick)
        modeGroup.check(R.id.tunnel_mode_quick)
    }

    override fun onResume() {
        super.onResume()
        drawer.refreshStatus()
        refresh()
    }

    // ---------------------------------------------------------------- state

    /**
     * Reads the live state, and starts a quick tunnel if there is none.
     *
     * The start is offered once per visit, on the state that came back: if the
     * gateway already has a tunnel, this does nothing and the screen is an
     * editor from then on. That is what keeps the default honest - the button
     * is a convenience for a gateway that has never been tunnelled, not a
     * tunnel that keeps being re-created over an operator's own choice.
     *
     * A read that did not reach the gateway still gets the auto-start: the
     * service may have been killed between the dashboard opening and this
     * screen, and the app is the only thing that knows the operator asked for
     * a tunnel. Skipping it on an unreadable status would leave the screen
     * showing an error on every cold open, which reads as a broken screen
     * rather than as a gateway that needs starting.
     */
    private fun refresh(autoStart: Boolean = true) {
        lifecycleScope.launch {
            val status = api.status()
            lastKnownLive = status.live || status.tailscaleLive
            render(status)
            if (autoStart && !status.live && !status.tailscaleLive && !busy) {
                maybeStartQuick()
            }
        }
    }

    private fun maybeStartQuick() {
        busy = true
        renderState(R.string.tunnel_state_starting)
        lifecycleScope.launch {
            when (val result = api.enable()) {
                is TunnelApiClient.Result.Ok -> {
                    Toast.makeText(this@TunnelsActivity, R.string.tunnel_started, Toast.LENGTH_SHORT).show()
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
                        this@TunnelsActivity,
                        getString(R.string.tunnel_failed, result.message),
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
                    // that this screen does not have.
                    val message = getString(R.string.tunnel_unauthorized)
                    render(TunnelStatus(error = message))
                    Toast.makeText(this@TunnelsActivity, message, Toast.LENGTH_LONG).show()
                }
                is TunnelApiClient.Result.Unreachable -> {
                    // The gateway is not up, and a tunnel needs it: cloudflared
                    // points at the gateway's port, so starting one against a
                    // stopped gateway publishes an address that serves a 502.
                    // Say which thing to start, because the operator came here
                    // to be reachable and this is the step in the way.
                    render(TunnelStatus(error = getString(R.string.tunnel_unreachable)))
                }
            }
            busy = false
            // Whatever the outcome, the "Starting…" label was a promise about
            // a request that is now finished. Leaving it up after a failure
            // reads as a tunnel that is still coming up, which is the one
            // state this screen must never report falsely - the operator
            // waits for an address that will never arrive. The error already
            // rendered above is kept: re-reading status here would overwrite
            // the specific reason with the generic one from the same failed
            // call.
            renderState(if (lastKnownLive) R.string.tunnel_state_on else R.string.tunnel_state_off)
            toggleButton.isEnabled = true
        }
    }

    private fun onToggle() {
        if (busy) return
        lifecycleScope.launch {
            val status = api.status()
            if (status.live || status.tailscaleLive) {
                busy = true
                renderState(R.string.tunnel_state_stopping)
                // Each connector has its own stop route, and stopping the
                // wrong one is a no-op that reads as a broken button: a
                // Tailscale funnel keeps serving after a Cloudflare disable.
                val result = if (status.tailscaleLive && !status.live) {
                    api.tailscaleDisable()
                } else {
                    api.disable()
                }
                when (result) {
                    is TunnelApiClient.Result.Ok ->
                        Toast.makeText(this@TunnelsActivity, R.string.tunnel_stopped, Toast.LENGTH_SHORT).show()
                    is TunnelApiClient.Result.Refused -> render(TunnelStatus(error = result.message))
                    is TunnelApiClient.Result.NeedsAction -> {
                        render(TunnelStatus(error = result.message))
                        offerAction(result)
                    }
                    is TunnelApiClient.Result.Unauthorized ->
                        render(TunnelStatus(error = getString(R.string.tunnel_unauthorized)))
                    is TunnelApiClient.Result.Unreachable -> render(TunnelStatus(error = result.reason))
                }
                busy = false
                refresh(autoStart = false)
                return@launch
            }
            startFromForm()
        }
    }

    /**
     * Starts the tunnel the form asks for.
     *
     * The mode is read from the radios and the matching fields are sent, so an
     * empty field is a validation error here rather than an empty string the
     * server has to guess about: the server treats a blank token as "quick
     * tunnel", which would silently start the wrong mode.
     */
    private fun startFromForm() {
        val quick = modeGroup.checkedRadioButtonId == R.id.tunnel_mode_quick
        val token = tokenField.text?.toString()?.trim().orEmpty()
        val shortId = shortIdField.text?.toString()?.trim().orEmpty()
        val cfApi = cfApiField.text?.toString()?.trim().orEmpty()
        val cfZone = cfZoneField.text?.toString()?.trim().orEmpty()
        val domain = domainField.text?.toString()?.trim().orEmpty()
        val tailscale = modeGroup.checkedRadioButtonId == R.id.tunnel_mode_tailscale
        if (!quick && !tailscale && token.isBlank() && cfApi.isBlank()) {
            Toast.makeText(this, R.string.tunnel_token_required, Toast.LENGTH_LONG).show()
            return
        }
        if (modeGroup.checkedRadioButtonId == R.id.tunnel_mode_auto && cfApi.isBlank()) {
            Toast.makeText(this, R.string.tunnel_cfapi_required, Toast.LENGTH_LONG).show()
            return
        }
        busy = true
        renderState(R.string.tunnel_state_starting)
        lifecycleScope.launch {
            // Tailscale is a different connector with its own routes, not a
            // fourth shape of Cloudflare request: it runs on the gateway's
            // host, logs in against Tailscale's own directory, and serves
            // through Funnel. Sending its auth key to the Cloudflare enable
            // route would start a tunnel nobody asked for.
            val result = if (tailscale) {
                api.tailscaleEnable(authKey = tailscaleKeyField.text?.toString()?.trim().orEmpty())
            } else {
                api.enable(
                    token = token,
                    shortId = shortId,
                    customDomain = domain,
                    cfApiToken = cfApi,
                    cfZone = cfZone,
                )
            }
            when (result) {
                is TunnelApiClient.Result.Ok -> {
                    Toast.makeText(this@TunnelsActivity, R.string.tunnel_started, Toast.LENGTH_SHORT).show()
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
                        this@TunnelsActivity,
                        getString(R.string.tunnel_failed, result.message),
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
                    // that this screen does not have.
                    val message = getString(R.string.tunnel_unauthorized)
                    render(TunnelStatus(error = message))
                    Toast.makeText(this@TunnelsActivity, message, Toast.LENGTH_LONG).show()
                }
                is TunnelApiClient.Result.Unreachable ->
                    render(TunnelStatus(error = getString(R.string.tunnel_unreachable)))
            }
            busy = false
            // Same reason as the auto-start path: "Starting…" outlived its
            // request, and a label that says a tunnel is coming up when the
            // call has already failed is worse than no label.
            renderState(if (lastKnownLive) R.string.tunnel_state_on else R.string.tunnel_state_off)
            toggleButton.isEnabled = true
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
            this,
            getString(R.string.tunnel_action_required, r.message),
            Toast.LENGTH_LONG,
        ).show()
        runCatching {
            startActivity(
                android.content.Intent(
                    android.content.Intent.ACTION_VIEW,
                    android.net.Uri.parse(r.actionUrl),
                ),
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
        lifecycleScope.launch {
            when (val r = api.repairOrigin()) {
                is TunnelApiClient.Result.Ok ->
                    Toast.makeText(this@TunnelsActivity, R.string.tunnel_repaired, Toast.LENGTH_SHORT).show()
                is TunnelApiClient.Result.Refused -> render(TunnelStatus(error = r.message))
                is TunnelApiClient.Result.NeedsAction -> {
                    render(TunnelStatus(error = r.message))
                    offerAction(r)
                }
                is TunnelApiClient.Result.Unauthorized ->
                    render(TunnelStatus(error = getString(R.string.tunnel_unauthorized)))
                is TunnelApiClient.Result.Unreachable -> render(TunnelStatus(error = r.reason))
            }
            busy = false
            refresh(autoStart = false)
        }
    }

    // ---------------------------------------------------------------- render

    private fun render(status: TunnelStatus) {
        errorText.text = status.friendlyError
        errorText.visibility = if (status.error.isBlank()) View.GONE else View.VISIBLE
        // Either connector's address answers "what do I open", so the tunnel
        // URL falls back to the Tailscale one rather than showing blank over a
        // funnel that is serving.
        val address = status.address.ifBlank { status.tailscaleUrl }
        urlText.text = if (address.isBlank()) "" else address
        urlText.visibility = if (address.isBlank()) View.GONE else View.VISIBLE
        repairButton.visibility = if (status.live) View.VISIBLE else View.GONE
        val live = status.live || status.tailscaleLive
        toggleButton.setText(if (live) R.string.tunnel_disable else R.string.tunnel_enable)
        toggleButton.isEnabled = !busy
        if (!busy) renderState(if (live) R.string.tunnel_state_on else R.string.tunnel_state_off)
    }

    private fun renderState(res: Int) {
        stateText.setText(res)
        dot.setBackgroundResource(
            if (res == R.string.tunnel_state_on) R.drawable.status_dot_running
            else R.drawable.status_dot_stopped,
        )
    }

    /**
     * Shows the fields the chosen mode needs, and its hint.
     *
     * A named tunnel needs a connector token; auto-provisioning needs a Cloud
     * API token and, to create the DNS record, the zone it lives in. Quick
     * needs neither, and hiding the fields is what makes that obvious rather
     * than a paragraph the operator has to read.
     */
    private fun applyMode() {
        when (modeGroup.checkedRadioButtonId) {
            R.id.tunnel_mode_tailscale -> {
                // The key is optional: without one the gateway answers with a
                // login URL to open in a browser, which is the only path on a
                // desktop operator's own machine. Showing the field anyway
                // keeps the headless case - a gateway nobody can reach a
                // browser on - reachable without hunting for it.
                tokenLayout.visibility = View.GONE
                shortIdLayout.visibility = View.GONE
                cfApiLayout.visibility = View.GONE
                cfZoneLayout.visibility = View.GONE
                domainLayout.visibility = View.GONE
                tailscaleKeyLayout.visibility = View.VISIBLE
                hintText.setText(R.string.tunnel_hint_tailscale)
            }
            R.id.tunnel_mode_named -> {
                tokenLayout.visibility = View.VISIBLE
                shortIdLayout.visibility = View.VISIBLE
                cfApiLayout.visibility = View.GONE
                cfZoneLayout.visibility = View.GONE
                domainLayout.visibility = View.VISIBLE
                tailscaleKeyLayout.visibility = View.GONE
                hintText.setText(R.string.tunnel_hint_named)
            }
            R.id.tunnel_mode_auto -> {
                tokenLayout.visibility = View.GONE
                shortIdLayout.visibility = View.GONE
                cfApiLayout.visibility = View.VISIBLE
                cfZoneLayout.visibility = View.VISIBLE
                domainLayout.visibility = View.VISIBLE
                tailscaleKeyLayout.visibility = View.GONE
                hintText.setText(R.string.tunnel_hint_auto)
            }
            else -> {
                tokenLayout.visibility = View.GONE
                shortIdLayout.visibility = View.GONE
                cfApiLayout.visibility = View.GONE
                cfZoneLayout.visibility = View.GONE
                domainLayout.visibility = View.GONE
                tailscaleKeyLayout.visibility = View.GONE
                hintText.setText(R.string.tunnel_hint_quick)
            }
        }
    }
}
