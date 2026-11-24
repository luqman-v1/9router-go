package go.ninerouter.app

import android.content.Intent
import android.os.Bundle
import android.text.Editable
import android.text.TextWatcher
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import android.widget.ArrayAdapter
import android.widget.AutoCompleteTextView
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import com.google.android.material.button.MaterialButton
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import androidx.core.content.ContextCompat
import com.google.android.material.color.MaterialColors
import androidx.fragment.app.Fragment
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.File

/**
 * The native settings and control screen.
 *
 * This screen owns three things the dashboard cannot: where the gateway stores
 * its data, which port it listens on, and the run/stop/restart controls. The
 * dashboard is served *by* the gateway, so it cannot configure the gateway's own
 * bind address — changing the port from inside a page that is being served on
 * that port is a change that takes the page away with it. That is why this is a
 * separate native surface rather than another tab in the WebView.
 *
 * The controls are deliberately blunt: Run starts the service, Stop drains the
 * child through the shutdown endpoint and then destroys it, Restart does both in
 * order. Each one says what it is about to do before doing it, because the
 * effect of Restart on an in-flight stream is visible to whoever is using the
 * gateway at that moment.
 */
class SettingsFragment : Fragment() {
    /**
     * The inflated layout, held as a field rather than read through the
     * fragment's own `view` property: that property is nullable and it is
     * cleared on the way out of the view lifecycle, so every findViewById in a
     * helper would have to null-check a view that the fragment only created
     * once.
     */
    private lateinit var root: View
    private lateinit var config: GatewayConfig
    private lateinit var updateConfig: UpdateConfig

    private lateinit var channelInput: AutoCompleteTextView
    private lateinit var currentPasswordInput: EditText
    private lateinit var newPasswordInput: EditText
    private lateinit var confirmPasswordInput: EditText
    private lateinit var passwordStatus: TextView
    private lateinit var autoLoginCheckbox: android.widget.CheckBox
    private lateinit var passwordStore: DashboardPasswordStore
    private lateinit var updateStatus: TextView
    private lateinit var checkUpdateButton: Button
    private lateinit var gatewayBinaryStatus: TextView
    private lateinit var updateGatewayButton: Button
    private lateinit var bindHostStatus: TextView
    private lateinit var startOnOpenSwitch: com.google.android.material.materialswitch.MaterialSwitch
    private lateinit var startOnBootSwitch: com.google.android.material.materialswitch.MaterialSwitch
    private lateinit var permissionFlow: PermissionFlow
    private lateinit var batteryExemptStatus: TextView
    private lateinit var batteryExemptButton: Button
    private lateinit var themeController: ThemeController
    private lateinit var themeGroup: android.widget.RadioGroup
    private lateinit var dashboardSettings: DashboardSettingsSection

    /** The tenant panel's rows, kept so a rebuild does not re-prompt for a credential. */
    private lateinit var displayPrefs: DashboardDisplayPrefs
    private lateinit var advancedSettingsSwitch: com.google.android.material.materialswitch.MaterialSwitch

    override fun onCreateView(
        inflater: LayoutInflater,
        container: ViewGroup?,
        savedInstanceState: Bundle?,
    ): View {
        val view = inflater.inflate(R.layout.fragment_settings, container, false)
        // Every helper in this fragment reaches for the inflated layout
        // through `root`, and the field is declared lateinit because the
        // fragment's own `view` property is nullable and cleared on the way
        // out of the view lifecycle. It has to be assigned here, before any
        // helper runs: reflectBindHost() below is the first of them, and an
        // unassigned `root` is an UninitializedPropertyAccessException that
        // takes the whole Settings screen down on open.
        root = view
        config = GatewayConfig(requireContext())
        updateConfig = UpdateConfig(requireContext())

        channelInput = view.findViewById(R.id.input_channel)
        updateStatus = view.findViewById(R.id.update_status)
        checkUpdateButton = view.findViewById(R.id.button_check_update)
        gatewayBinaryStatus = view.findViewById(R.id.gateway_binary_status)
        updateGatewayButton = view.findViewById(R.id.button_update_gateway)
        bindHostStatus = view.findViewById(R.id.bind_host_status)
        startOnOpenSwitch = view.findViewById(R.id.switch_start_on_open)
        startOnBootSwitch = view.findViewById(R.id.switch_start_on_boot)
        permissionFlow = PermissionFlow(requireContext())
        batteryExemptStatus = view.findViewById(R.id.battery_exempt_status)
        batteryExemptButton = view.findViewById(R.id.button_battery_exempt)
        currentPasswordInput = view.findViewById(R.id.input_current_password)
        newPasswordInput = view.findViewById(R.id.input_new_password)
        confirmPasswordInput = view.findViewById(R.id.input_confirm_password)
        passwordStatus = view.findViewById(R.id.password_status)
        passwordStore = DashboardPasswordStore(requireContext())
        autoLoginCheckbox = view.findViewById(R.id.checkbox_auto_login)
        // The checkbox shows what is stored, not what the app will do: the
        // toggle can be on while no credential has been typed yet, which is the
        // state a fresh install is in. isChecked is the toggle; hasCredential is
        // the thing it toggles.
        autoLoginCheckbox.isChecked = passwordStore.autoLogin
        autoLoginCheckbox.setOnCheckedChangeListener { _, checked ->
            passwordStore.autoLogin = checked
        }
        // The dashboard's own Display preference, read and written through the
        // gateway's settings row. The switch renders from the local copy so it
        // can say what it is before the first load resolves, and the listener
        // writes the tap straight to the server: the dashboard reads the same
        // key, so both surfaces agree without a WebView in between.
        displayPrefs = DashboardDisplayPrefs(
            requireContext(),
            DashboardSettingsStore(ApiClient(requireContext())),
            viewLifecycleOwner.lifecycleScope,
        )
        advancedSettingsSwitch = view.findViewById(R.id.switch_advanced_settings)
        advancedSettingsSwitch.isChecked = displayPrefs.advancedSettingsVisible
        advancedSettingsSwitch.setOnCheckedChangeListener { _, checked ->
            displayPrefs.set(checked)
        }

        val channels = arrayOf(
            UpdateConfig.CHANNEL_STABLE,
            UpdateConfig.CHANNEL_EXPERIMENTAL,
        )
        channelInput.setAdapter(
            ArrayAdapter(requireContext(), android.R.layout.simple_list_item_1, channels),
        )
        channelInput.setText(updateConfig.channel, false)

        checkUpdateButton.setOnClickListener { checkForUpdate() }
        updateGatewayButton.setOnClickListener { checkGatewayBinaryUpdate() }
        reflectBindHost()
        // Each switch writes its own setting on the press and nothing else:
        // the app-open one takes effect on the next open, and the boot one on
        // the next boot, so there is no action to run here. The listener is
        // set after isChecked so the initial render does not write back a
        // value the operator never chose.
        startOnOpenSwitch.isChecked = config.startOnAppOpen
        startOnBootSwitch.isChecked = config.startOnBoot
        startOnOpenSwitch.setOnCheckedChangeListener { _, checked ->
            config.startOnAppOpen = checked
        }
        startOnBootSwitch.setOnCheckedChangeListener { _, checked ->
            config.startOnBoot = checked
        }
        batteryExemptButton.setOnClickListener { requestBatteryExemption() }
        refreshBatteryExemption()
        view.findViewById<Button>(R.id.button_change_password).setOnClickListener { changePassword() }

        themeController = ThemeController(requireContext())
        themeGroup = view.findViewById(R.id.theme_group)
        when (themeController.mode) {
            ThemeController.MODE_LIGHT -> themeGroup.check(R.id.theme_light)
            ThemeController.MODE_DARK -> themeGroup.check(R.id.theme_dark)
            else -> themeGroup.check(R.id.theme_system)
        }
        themeGroup.setOnCheckedChangeListener { _, checkedId ->
            val mode = when (checkedId) {
                R.id.theme_light -> ThemeController.MODE_LIGHT
                R.id.theme_dark -> ThemeController.MODE_DARK
                else -> ThemeController.MODE_SYSTEM
            }
            if (mode == themeController.mode) return@setOnCheckedChangeListener
            themeController.mode = mode
            // Applies the mode to this process, which recreates every resumed
            // activity — the only way a theme change reaches surfaces already
            // inflated with the old palette.
            themeController.apply()
            view.findViewById<TextView>(R.id.theme_note).text = themeController.dashboardThemeNote()
        }
        attachDashboardSettings()
        return root
    }

    /**
     * Adds the dashboard's own settings below the gateway's.
     *
     * The dashboard is the source of truth for these fields: the screen reads
     * them over `GET /api/settings` and writes them with `PUT /api/settings`, so
     * an edit made on a desktop dashboard and one made here land on the same
     * row and the last write wins. Nothing is cached locally, which is what
     * keeps the two surfaces from disagreeing — there is no second copy to fall
     * out of date.
     *
     * Appended rather than inflated into its own screen because these are the
     * gateway's settings, not a separate feature: the operator scrolling for
     * the bind host should find the token savers in the same list.
     */
    /**
     * Asks the system to stop suspending the gateway when the screen is off.
     *
     * The dialog is the system's own and it names this app, so the operator
     * grants something they can read rather than a setting the app toggles
     * behind them. The app-details page is the fallback: several OEM builds
     * ship without the dialog, and a tap that silently does nothing is worse
     * than one that lands on the page where the same decision can be made.
     *
     * Nothing is retried after the dialog: the state is re-read on every
     * resume, so the row shows the outcome without the app having to track
     * whether the operator said yes.
     */
    private fun requestBatteryExemption() {
        if (permissionFlow.isBatteryExempt()) {
            Toast.makeText(requireContext(), R.string.battery_exempt_granted, Toast.LENGTH_SHORT).show()
            return
        }
        runCatching { startActivity(permissionFlow.batteryExemptIntent()) }
            .onFailure { openBatterySettings() }
    }

    /** The app-details Settings page, where the exemption can be granted or revoked. */
    private fun openBatterySettings() {
        runCatching { startActivity(permissionFlow.batterySettingsIntent()) }
            .onFailure {
                // Says what failed. The folder-picker message that used to sit
                // here described an action this method does not perform.
                Toast.makeText(requireContext(), R.string.battery_settings_unavailable, Toast.LENGTH_LONG).show()
            }
    }

    /**
     * Reports the current exemption state, which the system owns.
     *
     * Read live rather than cached: the operator can revoke it from Settings
     * at any time, and a cached "exempt" would have this row promising the
     * gateway survives while the platform is killing it.
     */
    private fun refreshBatteryExemption() {
        val exempt = permissionFlow.isBatteryExempt()
        batteryExemptStatus.text = getString(
            if (exempt) R.string.battery_exempt_granted else R.string.battery_exempt_denied,
        )
        batteryExemptButton.setText(
            if (exempt) R.string.battery_exempt_settings else R.string.battery_exempt_action,
        )
    }

    private fun attachDashboardSettings() {
        val host = root.findViewById<LinearLayout>(R.id.settings_container)
        dashboardSettings = DashboardSettingsSection(
            activity = requireContext(),
            scope = viewLifecycleOwner.lifecycleScope,
            store = DashboardSettingsStore(ApiClient(requireContext())),
        )
        host.addView(dashboardSettings.view)
        dashboardSettings.start()
    }

    override fun onResume() {
        super.onResume()
        // The battery exemption is granted in a system dialog that takes the
        // operator out of this screen, so the state it changed is only
        // observable on the way back. Reading it here rather than caching it
        // is what keeps the row honest after the operator revokes it from
        // Settings without opening the app.
        if (::permissionFlow.isInitialized) refreshBatteryExemption()
        // The dashboard's Display preference is the dashboard's own: the
        // operator may have flipped it there while this screen was
        // backgrounded, and a switch that still showed the app's last write
        // would be a control lying about what the other surface is set to.
        if (::displayPrefs.isInitialized) refreshDisplayPrefs()
        // Dashboard settings are read fresh on every resume: the dashboard on a
        // desktop can have changed them while this screen was backgrounded, and
        // a stale form saved back would overwrite that change.
        if (::dashboardSettings.isInitialized) dashboardSettings.reload()
    }

    /**
     * Re-reads the stored display preference into the switch.
     *
     * The dashboard writes the same setting on its own toggle, so the native
     * row is a reader as well as a writer. Without this, an operator who
     * turned the setting on in the dashboard would come back to a switch that
     * still said off, and the next native toggle would flip it back.
     */
    private fun refreshDisplayPrefs() {
        displayPrefs.load { value ->
            view?.post {
                if (!::advancedSettingsSwitch.isInitialized) return@post
                advancedSettingsSwitch.isChecked = value
            }
        }
    }

    private fun save() {
        updateConfig.channel = channelInput.text.toString().trim()
        Toast.makeText(requireContext(), R.string.settings_saved, Toast.LENGTH_SHORT).show()
    }
    /**
     * Reveals the save bar only while there is something unsaved.
     *
     * Compared against the persisted configuration rather than a dirty flag,
     * because a dirty flag would have to be set and cleared from every field
     * and would go stale the moment a value was restored. This also stays correct
     * when a field is edited back to what it already was: the bar disappears,
     * which is the honest answer.
     */

    /**
     * Asks the release feed whether a newer build exists on the current channel.
     *
     * The version compared is the one baked into this APK at build time, not the
     * package's `versionName`: the Go binary carries the `-exp` marker that
     * decides which channel a build belongs to, and the two would otherwise
     * disagree.
     *
     * The install itself is deliberately not automatic. A new APK replaces this
     * one, which means the gateway restarts and every in-flight stream drops, so
     * the operator is asked first with the release notes in front of them.
     */
    private fun checkForUpdate() {
        checkUpdateButton.isEnabled = false
        updateStatus.text = getString(R.string.update_checking)
        val current = BuildConfig.GATEWAY_VERSION

        viewLifecycleOwner.lifecycleScope.launch {
            val result = InAppUpdater(requireContext()).check(current)
            checkUpdateButton.isEnabled = true
            when (result) {
                is UpdateCheck.UpToDate ->
                    updateStatus.text = getString(R.string.update_up_to_date, current)
                is UpdateCheck.NoApkOnThisChannel ->
                    updateStatus.text = if (result.gatewayOnly != null) {
                        getString(
                            R.string.update_no_apk_gateway_only,
                            result.channel,
                            result.gatewayOnly,
                        )
                    } else {
                        getString(
                            R.string.update_no_apk,
                            result.channel,
                            result.newestOnChannel,
                        )
                    }
                is UpdateCheck.Failed ->
                    updateStatus.text = getString(R.string.update_check_failed, result.reason)
                is UpdateCheck.Available ->
                    offerUpdate(result)
            }
        }
    }

    /**
     * Shows which bind address is in force, and the address other devices can
     * use when it is the shared one.
     *
     * The address shown is the device's own Wi-Fi address rather than a
     * placeholder: an operator who is told to "open http://0.0.0.0:20130" has
     * been told nothing, and the one thing they need to paste into another
     * device is the real host.
     */
    private fun reflectBindHost() {
        applyBindHost()
        val config = GatewayConfig(requireContext())
        val ip = lanAddress()
        bindHostStatus.text = if (ip != null) {
            getString(R.string.bind_host_lan_url, "http://$ip:${config.portOrDefault()}/")
        } else {
            getString(R.string.bind_host_lan_warning)
        }
    }

    /**
     * Persists the chosen bind address and restarts the gateway so it takes
     * effect.
     *
     * The restart is not optional: the listen socket was bound with the old
     * address, and nothing short of a new start makes the gateway answer on the
     * new one. A gateway that is not running is left alone, because starting
     * one here would be a side effect the operator did not ask for.
     */
    private fun applyBindHost() {
        // Nothing to choose: the gateway binds every interface. The old radio
        // group's listener is gone, so the only caller left is the migration an
        // older install runs the first time it opens Settings - the stored
        // choice is upgraded to the only value the app now has, and the
        // gateway is restarted once so the live socket follows it.
        val config = GatewayConfig(requireContext())
        if (config.host == "0.0.0.0") return
        config.host = "0.0.0.0"
        reflectBindHost()
        if (GatewayService.isRunning()) {
            GatewayService.restart(requireContext())
        }
    }

    /**
     * This device's address on the Wi-Fi network, or null when there is none.
     *
     * The IPv4 one is preferred over IPv6 because a link-local `fe80::` address
     * needs a scope id to be usable, and an operator pasting it into another
     * device's browser gets a failure with nothing to indicate why.
     */
    private fun lanAddress(): String? {
        try {
            val interfaces = java.util.Collections.list(
                java.net.NetworkInterface.getNetworkInterfaces(),
            )
            for (iface in interfaces) {
                if (!iface.isUp || iface.isLoopback) continue
                for (addr in java.util.Collections.list(iface.inetAddresses)) {
                    if (addr is java.net.Inet4Address && !addr.isLoopbackAddress()) {
                        return addr.hostAddress
                    }
                }
            }
        } catch (_: Exception) {
        }
        return null
    }

    /**
     * Checks for a newer gateway binary and offers to install it in place.
     *
     * This is the second of the two update paths and the one that does not
     * touch the APK: it replaces `<filesDir>/bin/lib9router.so`, which
     * [GatewayBinary.resolve] prefers over the bundled library, so the new
     * binary is what the next gateway start runs. The operator is still asked
     * first, because the gateway restarts to pick it up and that drops every
     * in-flight stream.
     */
    private fun checkGatewayBinaryUpdate() {
        updateGatewayButton.isEnabled = false
        gatewayBinaryStatus.text = getString(R.string.update_checking)
        val current = BuildConfig.GATEWAY_VERSION
        viewLifecycleOwner.lifecycleScope.launch {
            val updater = GatewayBinaryUpdater(requireContext())
            val installed = updater.installedVersion(current)
            when (val result = updater.check(current)) {
                is GatewayBinaryUpdater.Check.UpToDate ->
                    gatewayBinaryStatus.text = getString(R.string.gateway_binary_up_to_date, installed)
                is GatewayBinaryUpdater.Check.Unsupported ->
                    gatewayBinaryStatus.text = getString(
                        R.string.gateway_binary_unsupported,
                        result.channel,
                        result.newestOnChannel,
                    )
                is GatewayBinaryUpdater.Check.Failed ->
                    gatewayBinaryStatus.text = getString(R.string.gateway_binary_failed, result.reason)
                is GatewayBinaryUpdater.Check.Available -> {
                    val sizeMb = result.sizeBytes / 1_000_000.0
                    gatewayBinaryStatus.text = getString(
                        R.string.gateway_binary_available,
                        result.version,
                        "%.1f MB".format(sizeMb),
                    )
                    offerGatewayBinaryUpdate(updater, result)
                }
            }
            updateGatewayButton.isEnabled = true
        }
    }

    /**
     * Confirms an in-place gateway update, then applies it.
     *
     * The confirmation states the consequence the operator cares about — the
     * gateway restarts — and the digest situation up front, because a release
     * without a checksum is refused and finding that out after a download is a
     * wasted wait.
     */
    private fun offerGatewayBinaryUpdate(
        updater: GatewayBinaryUpdater,
        update: GatewayBinaryUpdater.Check.Available,
    ) {
        val message = buildString {
            append(getString(R.string.update_gateway_body, update.version))
            if (update.sha256 == null) {
                append("\n\n")
                append(getString(R.string.update_gateway_body_no_checksum))
            }
        }
        androidx.appcompat.app.AlertDialog.Builder(requireContext())
            .setTitle(getString(R.string.update_gateway_title, update.version))
            .setMessage(message)
            .setPositiveButton(R.string.update_action_install) { _, _ ->
                applyGatewayBinaryUpdate(updater, update)
            }
            .setNegativeButton(R.string.update_action_later, null)
            .show()
    }

    private fun applyGatewayBinaryUpdate(
        updater: GatewayBinaryUpdater,
        update: GatewayBinaryUpdater.Check.Available,
    ) {
        gatewayBinaryStatus.text = getString(R.string.gateway_binary_downloading, update.version)
        viewLifecycleOwner.lifecycleScope.launch {
            updater.apply(update).fold(
                onSuccess = {
                    // The new file only takes effect on the next start, because a
                    // process cannot swap the binary it is executing from. A
                    // running gateway is therefore restarted here; one that is
                    // stopped is left alone, so the update does not start a
                    // server the operator had deliberately turned off.
                    if (GatewayService.isRunning()) {
                        GatewayService.restart(requireContext())
                        gatewayBinaryStatus.text =
                            getString(R.string.gateway_binary_installed_restarted, update.version)
                    } else {
                        gatewayBinaryStatus.text =
                            getString(R.string.gateway_binary_installed, update.version)
                    }
                },
                onFailure = {
                    gatewayBinaryStatus.text =
                        getString(R.string.gateway_binary_failed, it.message ?: "unknown error")
                },
            )
        }
    }

    private fun offerUpdate(update: UpdateCheck.Available) {
        val sizeMb = update.sizeBytes / 1_000_000.0
        updateStatus.text = buildString {
            append(getString(R.string.update_apk_available, update.version))
            if (update.sizeBytes > 0) append(" (%.1f MB)".format(sizeMb))
            append(".\n")
            if (update.sha256 == null) {
                append("\n\n")
                append(getString(R.string.update_apk_body_no_checksum))
            }
        }
        androidx.appcompat.app.AlertDialog.Builder(requireContext())
            .setTitle(getString(R.string.update_apk_title, update.version))
            .setMessage(
                buildString {
                    append(update.notes.take(1200))
                    append("\n\n")
                    append(getString(R.string.update_apk_body_restart))
                },
            )
            .setPositiveButton(R.string.update_action_install) { _, _ ->
                installUpdate(update)
            }
            .setNegativeButton(R.string.update_action_later, null)
            .show()
    }

    private fun installUpdate(update: UpdateCheck.Available) {
        updateStatus.text = getString(R.string.update_downloading, update.version)
        viewLifecycleOwner.lifecycleScope.launch {
            val outcome = InAppUpdater(requireContext())
                .downloadAndInstall(update.downloadUrl, update.sha256)
            updateStatus.text = outcome.fold(
                onSuccess = { "Installer opened. Confirm it to finish." },
                onFailure = { "Install failed: ${it.message}" },
            )
        }
    }



    /**
     * Rotates the dashboard password through the gateway's own login endpoint.
     *
     * There is no separate change-password route: `POST /api/auth/login` accepts
     * a `newPassword` next to the current one and performs the rotation as part
     * of the same successful login. Sending the current password is what makes
     * this work whether or not one has been set - the server falls back to
     * `INITIAL_PASSWORD` or the default when the stored hash is empty.
     */
    private fun changePassword() {
        val current = currentPasswordInput.text.toString()
        val newPassword = newPasswordInput.text.toString()
        val confirm = confirmPasswordInput.text.toString()
        if (newPassword != confirm) {
            passwordStatus.setText(R.string.password_mismatch)
            return
        }
        // No length floor. The gateway has none: changeDashboardPassword takes
        // the new password straight to bcrypt, and the dashboard's own form
        // enforces six. An eight-character minimum here was this app inventing a
        // rule, and the effect was a password the gateway would accept being
        // refused by the screen that was supposed to set it. An empty one is
        // still refused, because the gateway rejects it and the error it
        // returns would read like a wrong current password.
        if (newPassword.isEmpty()) {
            passwordStatus.setText(R.string.password_empty)
            return
        }
        passwordStatus.text = getString(R.string.password_changing)
        viewLifecycleOwner.lifecycleScope.launch {
            when (val result = DashboardAuthClient(requireContext()).changePassword(current, newPassword)) {
                is DashboardAuthClient.Result.Done -> {
                    passwordStatus.text = getString(R.string.password_changed)
                    // The rotation is the only moment the app learns a password
                    // that works, so it is the only moment it stores one. A
                    // credential written from anywhere else would be one the
                    // gateway has not confirmed.
                    if (passwordStore.autoLogin) passwordStore.remember(newPassword)
                    currentPasswordInput.text.clear()
                    newPasswordInput.text.clear()
                    confirmPasswordInput.text.clear()
                }
                is DashboardAuthClient.Result.Rejected ->
                    passwordStatus.text = result.message
                is DashboardAuthClient.Result.Unreachable ->
                    passwordStatus.text = getString(R.string.password_unreachable, result.reason)
            }
        }
    }

    /**
     * Runs the password reset as the gateway's own CLI does: Settings → Reset
     * Password to Default.
     *
     * The transcript is the interface, not a log of one. The operator's real
     * question after a forgotten password is "which credential is live now",
     * and a terminal that names the command, runs it, and states the fallback
     * answers it without a guess. Every line is appended only as the step it
     * describes actually happens, so what the screen says is the state of the
     * call.
     *
     * The gateway deletes the stored bcrypt hash, which returns
     * `verifyDashboardPassword` to its no-password state: `INITIAL_PASSWORD`
     * when one is set, otherwise the default this app passes to every instance
     * it launches. The app does not choose the credential and must not pretend
     * to - it reports whichever the gateway confirms.
     *
     * The instance is the running one, not the first in the list: a panel with
     * two gateways open reset the first one's password while the operator was
     * reading the second one's status, so the row is aimed at the gateway
     * whose dashboard the operator is actually signed into.
     */
    private fun resetPassword() = showResetCli()

    /**
     * The terminal for the reset. One dedicated action; Run performs it and
     * Close never does.
     */
    private fun showResetCli() {
        // A local client rather than a field: the reset runs once from a
        // dialog, and holding a DashboardApi for the whole fragment's life
        // would be a dependency the page does not otherwise need.
        //
        val resetApi = DashboardApi(ApiClient(requireContext()))
        val view = layoutInflater.inflate(R.layout.dialog_password_reset_cli, null)
        val dot = view.findViewById<View>(R.id.reset_dot)
        val transcript = view.findViewById<TextView>(R.id.reset_transcript)
        val scroll = view.findViewById<ScrollView>(R.id.reset_scroll)
        val run = view.findViewById<MaterialButton>(R.id.reset_run)
        val close = view.findViewById<MaterialButton>(R.id.reset_close)

        val lines = mutableListOf<String>()
        fun append(line: String) {
            lines += line
            transcript.text = lines.joinToString("\n")
            // The newest line is the one being acted on, so it is the one the
            // operator must not have to scroll to find.
            scroll.post { scroll.fullScroll(ScrollView.FOCUS_DOWN) }
        }

        append(getString(R.string.password_reset_cli_step_settings))
        append(getString(R.string.password_reset_cli_step_run))
        append(getString(R.string.password_reset_cli_step_confirm))

        val dialog = MaterialAlertDialogBuilder(requireContext())
            .setView(view)
            .create()

        run.setOnClickListener {
            run.isEnabled = false
            run.text = getString(R.string.password_resetting)
            append(getString(R.string.password_reset_cli_step_gateway))
            viewLifecycleOwner.lifecycleScope.launch {
                val outcome = resetApi.resetPassword()
                when (outcome) {
                    is ApiClient.Result.Ok -> {
                        dot.setBackgroundResource(R.drawable.bg_status_dot_ok)
                        append(getString(R.string.password_reset_cli_ok))
                        append(getString(R.string.password_reset_cli_next))
                        // The default password is now the live one, so any
                        // stored credential is one the gateway would reject.
                        // Keeping it would spend a login attempt discovering
                        // that, and a second one confirming it.
                        passwordStore.clear()
                    }
                    else -> {
                        dot.setBackgroundResource(R.drawable.bg_status_dot_error)
                        val why = (outcome as? ApiClient.Result.Refused)?.message
                            ?: getString(R.string.password_reset_needs_gateway)
                        append(getString(R.string.password_reset_cli_failed, why))
                    }
                }
                run.isEnabled = true
                run.text = getString(R.string.action_reset_password)
            }
        }
        close.setOnClickListener { dialog.dismiss() }
        dialog.show()
    }

    private fun afterTextChanged(block: () -> Unit): TextWatcher {
        return object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) = block()
        }
    }
}
