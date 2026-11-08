package go.ninerouter.app
import android.app.Activity

import android.content.Intent
import android.net.Uri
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
import android.widget.TextView
import android.widget.Toast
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

    private lateinit var statusText: TextView
    private lateinit var statusDot: View
    private lateinit var channelInput: AutoCompleteTextView
    private lateinit var localAddressValue: TextView
    private lateinit var dataDirStore: DataDirStore
    private lateinit var dataDirList: LinearLayout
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
    private lateinit var bindHostGroup: android.widget.RadioGroup
    private lateinit var bindHostStatus: TextView
    private lateinit var startOnOpenSwitch: com.google.android.material.materialswitch.MaterialSwitch
    private lateinit var startOnBootSwitch: com.google.android.material.materialswitch.MaterialSwitch
    private lateinit var permissionFlow: PermissionFlow
    private lateinit var batteryExemptStatus: TextView
    private lateinit var batteryExemptButton: Button
    private lateinit var themeController: ThemeController
    private lateinit var themeGroup: android.widget.RadioGroup
    private lateinit var dashboardSettings: DashboardSettingsSection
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

        statusText = view.findViewById(R.id.status_text)
        statusDot = view.findViewById(R.id.status_dot)
        channelInput = view.findViewById(R.id.input_channel)
        updateStatus = view.findViewById(R.id.update_status)
        checkUpdateButton = view.findViewById(R.id.button_check_update)
        gatewayBinaryStatus = view.findViewById(R.id.gateway_binary_status)
        updateGatewayButton = view.findViewById(R.id.button_update_gateway)
        bindHostGroup = view.findViewById(R.id.bind_host_group)
        bindHostStatus = view.findViewById(R.id.bind_host_status)
        startOnOpenSwitch = view.findViewById(R.id.switch_start_on_open)
        startOnBootSwitch = view.findViewById(R.id.switch_start_on_boot)
        permissionFlow = PermissionFlow(requireContext())
        batteryExemptStatus = view.findViewById(R.id.battery_exempt_status)
        batteryExemptButton = view.findViewById(R.id.button_battery_exempt)
        localAddressValue = view.findViewById(R.id.address_local_value)
        dataDirStore = DataDirStore(requireContext())
        dataDirList = view.findViewById(R.id.data_dir_list)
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
        bindHostGroup.setOnCheckedChangeListener { _, _ -> applyBindHost() }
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
        view.findViewById<Button>(R.id.button_add_data_dir).setOnClickListener { addDataDir() }
        view.findViewById<Button>(R.id.button_backup_db).setOnClickListener { confirmBackup() }
        view.findViewById<Button>(R.id.button_restore_db).setOnClickListener { confirmRestore() }
        view.findViewById<Button>(R.id.button_reset_password).setOnClickListener { confirmResetPassword() }
        // A tap anywhere on the row copies the address. selectableItemBackground
        // gives the ripple; textIsSelectable already offers long-press selection,
        // which is a second way to do the same thing.
        view.findViewById<View>(R.id.address_local_row).setOnClickListener {
            copyAddress(getString(R.string.address_local), localAddressValue.text.toString())
        }

        refreshAddresses()
        refreshDataDirList()
        // The validation row was removed with the address fields: nothing on this
        // screen can be invalid now.
        refreshStatus()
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
        view.findViewById<TextView>(R.id.theme_note).text = themeController.dashboardThemeNote()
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
                Toast.makeText(requireContext(), R.string.settings_no_folder_picker, Toast.LENGTH_LONG).show()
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
            onChange = { refreshStatus() }
        )
        host.addView(dashboardSettings.view)
        dashboardSettings.start()
    }

    override fun onResume() {
        super.onResume()
        refreshStatus()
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
        refreshStatus()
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
     * Confirms a backup before the gateway is stopped for it.
     *
     * The stop is the reason for the dialog: the operator is about to lose the
     * gateway for the duration of the copy, and an unexpected pause on a button
     * labelled "Back up database" reads as a hang.
     */
    private fun confirmBackup() {
        val dbDir = activeDbDir()
        if (dbDir == null || !java.io.File(dbDir, "data.sqlite").isFile) {
            Toast.makeText(requireContext(), R.string.data_dir_no_db, Toast.LENGTH_LONG).show()
            return
        }
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.data_dir_backup_title)
            .setMessage(R.string.data_dir_backup_message)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.data_dir_backup) { _, _ -> pickBackupTarget() }
            .show()
    }

    /**
     * Asks where to write the backup, then runs the export.
     *
     * `ACTION_CREATE_DOCUMENT` rather than a path field for the same reason the
     * folder picker is used: the app has no permission to write an arbitrary
     * absolute path on Android 11 and above, and the document picker is the way
     * to reach one the operator chose.
     */
    private fun pickBackupTarget() {
        val intent = Intent(Intent.ACTION_CREATE_DOCUMENT).apply {
            addCategory(Intent.CATEGORY_OPENABLE)
            type = "application/zip"
            putExtra(Intent.EXTRA_TITLE, DataDirBackup.suggestedName())
        }
        runCatching { startActivityForResult(intent, REQUEST_CREATE_BACKUP) }
            .onFailure {
                Toast.makeText(requireContext(), R.string.settings_no_file_picker, Toast.LENGTH_LONG).show()
            }
    }

    /**
     * Confirms a restore. This is the destructive one, so the dialog names what
     * is lost rather than what is gained.
     */
    private fun confirmRestore() {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.data_dir_restore_title)
            .setMessage(R.string.data_dir_restore_message)
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.data_dir_restore_confirm) { _, _ -> pickRestoreSource() }
            .show()
    }

    private fun pickRestoreSource() {
        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
            addCategory(Intent.CATEGORY_OPENABLE)
            type = "*/*"
        }
        runCatching { startActivityForResult(intent, REQUEST_OPEN_BACKUP) }
            .onFailure {
                Toast.makeText(requireContext(), R.string.settings_no_file_picker, Toast.LENGTH_LONG).show()
            }
    }

    /** The active folder's database directory, or null when it cannot be resolved. */
    private fun activeDbDir(): java.io.File? =
        dataDirStore.active()?.resolveDir(requireContext())?.let { java.io.File(it, "db") }

    /**
     * Handles the document picker results.
     *
     * Both halves stop the gateway first, and both restart it afterwards through
     * [waitForGatewayStop] rather than immediately: a copy taken while SQLite is
     * writing its WAL is an archive that opens and is corrupt.
     */
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (resultCode != Activity.RESULT_OK) return
        when (requestCode) {
            REQUEST_PICK_DIR -> handleFolderPicked(data)
            REQUEST_CREATE_BACKUP -> {
                val uri = data?.data ?: return
                val wasRunning = GatewayService.isRunning.get()
                if (wasRunning) requireContext().stopService(Intent(requireContext(), GatewayService::class.java))
                waitForGatewayStop { runExport(uri, wasRunning) }
            }
            REQUEST_OPEN_BACKUP -> {
                val uri = data?.data ?: return
                val wasRunning = GatewayService.isRunning.get()
                if (wasRunning) requireContext().stopService(Intent(requireContext(), GatewayService::class.java))
                waitForGatewayStop { runRestore(uri, wasRunning) }
            }
        }
    }

    /**
     * Writes the database into the document at [uri].
     *
     * The stream is opened by the content resolver and closed by it, not here:
     * `DataDirBackup` closes the zip it writes, and the descriptor belongs to
     * the document the operator picked.
     */
    private fun runExport(uri: android.net.Uri, wasRunning: Boolean) {
        val dbDir = activeDbDir()
        if (dbDir == null) {
            reportBackupFailure("no active folder", wasRunning)
            return
        }
        val executor = java.util.concurrent.Executors.newSingleThreadExecutor()
        executor.execute {
            val result = requireContext().contentResolver.openOutputStream(uri)?.use { out ->
                DataDirBackup.export(dbDir, out)
            } ?: DataDirBackup.Result.Failed("could not open that file")
            requireActivity().runOnUiThread {
                when (result) {
                    is DataDirBackup.Result.Exported -> {
                        val size = android.text.format.Formatter.formatShortFileSize(requireContext(), result.bytes)
                        Toast.makeText(
                            requireContext(),
                            getString(R.string.data_dir_backup_done, result.files, size),
                            Toast.LENGTH_LONG,
                        ).show()
                    }
                    is DataDirBackup.Result.Failed -> reportBackupFailure(result.reason, wasRunning)
                    DataDirBackup.Result.Restored -> Unit
                }
                restartIfNeeded(wasRunning)
            }
            executor.shutdown()
        }
    }

    /** Replaces the active database with the archive at [uri]. */
    private fun runRestore(uri: android.net.Uri, wasRunning: Boolean) {
        val dbDir = activeDbDir()
        if (dbDir == null) {
            Toast.makeText(requireContext(), R.string.data_dir_unusable, Toast.LENGTH_LONG).show()
            return
        }
        val executor = java.util.concurrent.Executors.newSingleThreadExecutor()
        executor.execute {
            val result = requireContext().contentResolver.openInputStream(uri)?.use { input ->
                DataDirBackup.restore(input, dbDir)
            } ?: DataDirBackup.Result.Failed("could not open that file")
            requireActivity().runOnUiThread {
                when (result) {
                    DataDirBackup.Result.Restored ->
                        Toast.makeText(requireContext(), R.string.data_dir_restore_done, Toast.LENGTH_LONG).show()
                    is DataDirBackup.Result.Failed ->
                        Toast.makeText(
                            requireContext(),
                            getString(R.string.data_dir_move_failed, result.reason),
                            Toast.LENGTH_LONG,
                        ).show()
                    is DataDirBackup.Result.Exported -> Unit
                }
                restartIfNeeded(wasRunning)
            }
            executor.shutdown()
        }
    }

    private fun reportBackupFailure(reason: String, wasRunning: Boolean) {
        Toast.makeText(
            requireContext(),
            getString(R.string.data_dir_move_failed, reason),
            Toast.LENGTH_LONG,
        ).show()
        restartIfNeeded(wasRunning)
    }

    /**
     * Starts the gateway again when it was running before the operation.
     *
     * Reading `isRunning` here would always be false - the stop above cleared it
     * - so the pre-operation state is carried in and decided once, in the one
     * place that still knows it.
     */
    private fun restartIfNeeded(wasRunning: Boolean) {
        if (wasRunning) requireContext().startService(Intent(requireContext(), GatewayService::class.java))
    }

    /**
     * Opens the system folder picker to add another data folder.
     *
     * `ACTION_OPEN_DOCUMENT_TREE` rather than a path field, because the two are
     * not interchangeable on Android 11 and above: the app has no permission to
     * list or create arbitrary absolute paths outside its own sandbox, so a
     * typed path can only name a location the app already owns. The picker is
     * the way to reach anywhere else.
     *
     * The flags matter as much as the action. `FLAG_GRANT_PERSISTABLE_URI_PERMISSION`
     * is what lets [onActivityResult] take the grant for longer than this
     * activity's lifetime; without it the folder would be usable only while this
     * screen is open, and the gateway would fail to open its database on the
     * next start with nothing pointing at the cause.
     */
    private fun addDataDir() {
        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT_TREE).apply {
            addFlags(
                Intent.FLAG_GRANT_READ_URI_PERMISSION or
                    Intent.FLAG_GRANT_WRITE_URI_PERMISSION or
                    Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION,
            )
        }
        runCatching { startActivityForResult(intent, REQUEST_PICK_DIR) }
            .onFailure {
                // Some OEM builds ship without a document provider. A silent
                // no-op would leave the operator wondering why the button does
                // nothing.
                Toast.makeText(requireContext(), R.string.settings_no_folder_picker, Toast.LENGTH_LONG).show()
            }
    }

    /**
     * Stores the picked tree as another data folder, and makes it the active one.
     *
     * The grant is taken persistable so it outlives this activity; that call is
     * what makes the chosen folder usable later, rather than only by this screen
     * while it is open.
     *
     * What is stored is the tree's document id, not a filesystem path. The
     * gateway process cannot call back into the content resolver, so a
     * content-URI entry is resolved to the app's own external folder at launch
     * ([DataDirEntry.resolveDir]) and the picked name is carried across. Stating
     * that here rather than in the store is deliberate: it is the place an
     * operator reading the code looks for what the picker actually did.
     */
    /**
     * Stores a picked tree as another data folder, and makes it the active one.
     *
     * The grant is taken persistable so it outlives this activity; that call is
     * what makes the chosen folder usable later, rather than only by this screen
     * while it is open.
     *
     * What is stored is the tree's document id, not a filesystem path. The
     * gateway process cannot call back into the content resolver, so a
     * content-URI entry is resolved to the app's own external folder at launch
     * ([DataDirEntry.resolveDir]) and the picked name is carried across. Stating
     * that here rather than in the store is deliberate: it is the place an
     * operator reading the code looks for what the picker actually did.
     */
    private fun handleFolderPicked(data: Intent?) {
        val tree = data?.data ?: return
        val takeFlags = Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
        val persisted = runCatching {
            requireContext().contentResolver.takePersistableUriPermission(tree, takeFlags)
        }.isSuccess
        if (!persisted) {
            Toast.makeText(requireContext(), R.string.settings_no_folder_access, Toast.LENGTH_LONG).show()
            return
        }
        val docId = treeDocumentId(tree)
        // The label is the folder's own name, not the document id: a SAF id is
        // a grant identifier the operator never sees again, and storing it as
        // the label makes every row read as a URI fragment.
        val name = Uri.decode(tree.lastPathSegment ?: docId).substringAfterLast('/')
            .substringAfterLast(':')
            .ifBlank { docId }
        val entry = dataDirStore.add(name, docId, isContentUri = true)
        refreshDataDirList()
        Toast.makeText(
            requireContext(),
            getString(R.string.data_dir_picked, entry.displayLabel()),
            Toast.LENGTH_SHORT,
        ).show()
    }

    /**
     * Waits for the gateway process to exit, then runs [onStopped].
     *
     * The service exposes a flag, not a completion callback: `isRunning` is
     * cleared by whichever path tears the process down, and there is no
     * broadcast. Polling it is therefore the only signal available without
     * adding one to the service.
     *
     * The timeout is the honest part. If the process has not exited by then the
     * callback still runs - refusing to move would leave the operator stuck with
     * a folder they cannot switch away from - and the copy proceeds against a
     * gateway that may still be writing. That is the wrong trade in principle,
     * and in practice the stop path drains its listener and its streams before
     * it clears the flag, so the window is small. The alternative (no wait at
     * all) is worse: it races the copy against every in-flight request.
     */
    private fun waitForGatewayStop(onStopped: () -> Unit) {
        val deadline = System.currentTimeMillis() + STOP_TIMEOUT_MS
        val handler = android.os.Handler(android.os.Looper.getMainLooper())
        // The runnable is a lambda that posts itself, rather than an anonymous
        // object that has to refer to the variable it is being assigned to: a
        // `postDelayed(poll, ...)` inside `object : Runnable` reads the local
        // before the assignment has produced it, which Kotlin rejects.
        fun poll() {
            if (!GatewayService.isRunning.get() ||
                System.currentTimeMillis() >= deadline
            ) {
                onStopped()
            } else {
                handler.postDelayed(::poll, STOP_POLL_MS)
            }
        }
        poll()
    }

    /**
     * Confirms a folder switch before anything is moved.
     *
     * The confirmation is not ceremony: switching carries the gateway's data -
     * database, CLI secret, uploads - to the new folder, and the gateway has to
     * be stopped for the copy to be safe. An operator who expected a pointer
     * change would otherwise lose their connections to a folder they never
     * opened, with no way back except re-picking it.
     *
     * The dialog says what will happen, not just "are you sure".
     */
    private fun confirmSwitchTo(entry: DataDirEntry) {
        MaterialAlertDialogBuilder(requireContext())
            .setTitle(R.string.data_dir_switch_title)
            .setMessage(
                getString(
                    R.string.data_dir_switch_message,
                    entry.displayLabel(),
                ),
            )
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.data_dir_switch_confirm) { _, _ ->
                switchToDataDir(entry)
            }
            .show()
    }

    /**
     * Makes [entry] the active folder, moving the gateway's data into it.
     *
     * The order is the part that matters. The gateway is stopped first, because
     * copying a live SQLite database produces a file that opens but is corrupt -
     * the WAL sidecar is part of the database's current state and is only
     * consistent while no writer is running. Then the data is moved, then the
     * entry is made active, and the gateway is started again against it.
     *
     * If the move fails the gateway is still restarted, but on the *old* folder:
     * the entry was never made active, so the service resolves the previous
     * one. An operator whose switch failed ends up where they were, which is
     * the only safe outcome.
     */
    private fun switchToDataDir(entry: DataDirEntry) {
        val from = dataDirStore.effectiveDir(requireContext())
        val to = entry.resolveDir(requireContext())
        if (to == null) {
            Toast.makeText(requireContext(), R.string.data_dir_unusable, Toast.LENGTH_LONG).show()
            return
        }
        val wasRunning = GatewayService.isRunning.get()
        if (wasRunning) {
            requireContext().stopService(Intent(requireContext(), GatewayService::class.java))
            // The stop path drains its listener before it returns, but the
            // service's own teardown is on a worker thread. A fixed wait is not
            // a synchronization, and pretending otherwise would race the copy.
            waitForGatewayStop {
                runMove(entry, from, to, wasRunning)
            }
        } else {
            runMove(entry, from, to, wasRunning)
        }
    }

    /**
     * Performs the move and reports it.
     *
     * Returns [Unit] and takes a callback rather than blocking: the copy is a
     * file operation over the whole database directory, and doing it on the main
     * thread would drop frames on a phone for the duration.
     */
    private fun runMove(
        entry: DataDirEntry,
        from: File,
        to: File,
        wasRunning: Boolean,
    ) {
        // The copy walks the whole database directory, which on a phone can be
        // tens of megabytes. Doing it on the main thread would drop frames for
        // the duration, so it runs on a worker and the result comes back on the
        // main thread - the only place that may touch views or Toast.
        val executor = java.util.concurrent.Executors.newSingleThreadExecutor()
        executor.execute {
            val result = DataDirMigrator.migrate(from, to)
            requireActivity().runOnUiThread {
                reportMove(entry, result, wasRunning)
            }
            executor.shutdown()
        }
    }

    /** Shows the outcome of a folder switch and restarts the gateway if it was running. */
    private fun reportMove(
        entry: DataDirEntry,
        result: DataDirMigrator.Result,
        wasRunning: Boolean,
    ) {
        when (result) {
            is DataDirMigrator.Result.Failed -> {
                // The source is intact - the migrator rolls the destination
                // back - so the operator is told it did not happen, not that
                // data was lost.
                Toast.makeText(
                    requireContext(),
                    getString(R.string.data_dir_move_failed, result.reason),
                    Toast.LENGTH_LONG,
                ).show()
            }
            DataDirMigrator.Result.NothingToMove -> {
                // The old folder was never used. Switching is still correct:
                // the new folder starts empty, which is what picking a new
                // folder means.
                dataDirStore.setActive(entry.id)
            }
            DataDirMigrator.Result.Moved -> {
                dataDirStore.setActive(entry.id)
                Toast.makeText(
                    requireContext(),
                    getString(R.string.data_dir_moved, entry.displayLabel()),
                    Toast.LENGTH_LONG,
                ).show()
            }
        }
        refreshDataDirList()
        refreshStatus()
        // Only restart when it *was* running. Reading isRunning here would always
        // be false - the stop above cleared it - so a gateway the operator had
        // running would silently stay down after the switch.
        if (wasRunning) {
            requireContext().startService(Intent(requireContext(), GatewayService::class.java))
        }
    }

    /**
     * Rebuilds the data folder list from the store.
     *
     * Built in code rather than a RecyclerView, the same choice and reason as
     * the tunnel list: the set is a handful of rows, and an adapter here would
     * be more code than the list it adapts.
     *
     * The active row's control is a label rather than a button, so there is
     * nothing to press on the folder that is already in use. Removing it hands
     * the active slot to another entry rather than leaving the gateway with no
     * folder at all.
     */
    private fun refreshDataDirList() {
        dataDirList.removeAllViews()
        val entries = dataDirStore.entries()
        if (entries.isEmpty()) {
            val empty = TextView(requireContext()).apply {
                setText(R.string.data_dir_none)
                setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_BodySmall)
            }
            dataDirList.addView(empty)
            return
        }
        entries.forEach { entry ->
            val row = LinearLayout(requireContext()).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = android.view.Gravity.CENTER_VERTICAL
                setPadding(0, 12, 0, 12)
            }
            val label = TextView(requireContext()).apply {
                text = entry.displayLabel()
                textSize = 14f
                layoutParams = LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f)
                maxLines = 2
                ellipsize = android.text.TextUtils.TruncateAt.END
            }
            row.addView(label)
            if (entry.active) {
                val tag = TextView(requireContext()).apply {
                    setText(R.string.data_dir_active)
                    setTextAppearance(com.google.android.material.R.style.TextAppearance_Material3_LabelSmall)
                    setTextColor(ContextCompat.getColor(requireContext(), R.color.brand_terracotta))
                }
                row.addView(tag)
            } else {
                val use = Button(requireContext(), null, android.R.attr.borderlessButtonStyle).apply {
                    setText(R.string.data_dir_use)
                    setOnClickListener { confirmSwitchTo(entry) }
                }
                row.addView(use)
            }
            val remove = Button(requireContext(), null, android.R.attr.borderlessButtonStyle).apply {
                setText(R.string.data_dir_remove)
                setTextColor(
                    MaterialColors.getColor(requireContext(), com.google.android.material.R.attr.colorError, 0),
                )
                setOnClickListener {
                    dataDirStore.remove(entry.id)
                    refreshDataDirList()
                }
            }
            row.addView(remove)
            dataDirList.addView(row)
        }
    }

    /**
     * Copies an address to the clipboard and says which one.
     *
     * The label names the row, not the value: "Cloudflare copied" tells the
     * operator which of the three addresses just landed on the clipboard,
     * which is the only ambiguity a tap can leave.
     */
    private fun copyAddress(label: String, value: String) {
        if (value.isBlank() || value == getString(R.string.address_none)) return
        val clipboard = requireContext().getSystemService(android.content.Context.CLIPBOARD_SERVICE)
            as android.content.ClipboardManager
        clipboard.setPrimaryClip(
            android.content.ClipData.newPlainText(label, value),
        )
        Toast.makeText(requireContext(), getString(R.string.address_copied, label), Toast.LENGTH_SHORT).show()
    }

    /**
     * Fills the address row from what is actually reachable now.
     *
     * The local address is always shown, even with the gateway down: it is the
     * address the operator configured, and hiding it would take away the one
     * row that explains why nothing else is there.
     *
     * The local address is always shown, even with the gateway down: it is the
     * address the operator configured, and hiding it would take away the one
     * row that explains why the other two are empty.
     */
    private fun refreshAddresses() {
        localAddressValue.text = config.dashboardUrl()
    }


    /**
     * Reflects the real state of the child process, not the intent that was
     * sent. The status dot is the only place the operator can tell a gateway
     * that is starting from one that failed, so it reads the process rather
     * than remembering what was requested.
     */
    private fun refreshStatus() {
        val alive = GatewayService.isRunning.get()
        val config_ = config
        statusText.text = buildString {
            append(if (alive) "Running" else "Stopped")
            append(" · ")
            append(config_.host)
            append(":")
            append(config_.portOrDefault())
            append("\n")
            append("Data: ")
            append(dataDirStore.active()?.displayLabel() ?: "(app default)")
        }
        statusDot.setBackgroundResource(
            if (alive) R.drawable.status_dot_running else R.drawable.status_dot_stopped,
        )
    }

    /**
     * Reports what the tunnel selection actually does on this device.
     *
     * The status is a sentence, not a toggle: Tailscale in particular has an
     * account-side prerequisite (`tailscale funnel` must be enabled on the
     * tailnet from the admin console) that no amount of app code can satisfy,
     * and an operator deserves to read that here rather than discover it from a
     * daemon that starts and then serves nothing.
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
                    updateStatus.text = getString(
                        R.string.update_no_apk,
                        result.channel,
                        result.newestOnChannel,
                    )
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
        val config = GatewayConfig(requireContext())
        val all = config.host == "0.0.0.0"
        root.findViewById<android.widget.RadioButton>(R.id.bind_host_all).isChecked = all
        root.findViewById<android.widget.RadioButton>(R.id.bind_host_loopback).isChecked = !all
        bindHostStatus.text = if (all) {
            val ip = lanAddress()
            if (ip != null) {
                getString(R.string.bind_host_lan_url, "http://$ip:${config.portOrDefault()}/")
            } else {
                getString(R.string.bind_host_lan_warning)
            }
        } else {
            ""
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
        val config = GatewayConfig(requireContext())
        val all = root.findViewById<android.widget.RadioButton>(R.id.bind_host_all).isChecked
        val next = if (all) "0.0.0.0" else GatewayConfig.DEFAULT_HOST
        if (config.host == next) return
        config.host = next
        reflectBindHost()
        if (GatewayService.isRunning.get()) {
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
            when (val result = updater.check(current)) {
                is GatewayBinaryUpdater.Check.UpToDate ->
                    gatewayBinaryStatus.text = getString(R.string.gateway_binary_up_to_date, current)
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
                    gatewayBinaryStatus.text =
                        getString(R.string.gateway_binary_installed, update.version)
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
     * Asks before clearing the stored password.
     *
     * Reset is destructive in a way a typo is not: it drops the operator back to
     * the well-known default, on a dashboard that then refuses remote access
     * until the password is changed again. The dialog says all of that, because
     * the consequence is not visible from the button.
     */
    private fun confirmResetPassword() {
        if (!GatewayService.isRunning.get()) {
            passwordStatus.setText(R.string.password_reset_needs_gateway)
            return
        }
        androidx.appcompat.app.AlertDialog.Builder(requireContext())
            .setTitle(R.string.action_reset_password)
            .setMessage(R.string.password_reset_confirm)
            .setPositiveButton(R.string.action_reset_password) { _, _ -> resetPassword() }
            .setNegativeButton(android.R.string.cancel, null)
            .show()
    }

    /**
     * Clears the stored password hash, returning the dashboard to the default.
     *
     * Done by writing an empty string to the `password` setting, which is what
     * [internal/handlers/dashboard.verifyDashboardPassword] treats as "no
     * password set" and falls back to `INITIAL_PASSWORD` or the default. It needs
     * a running gateway because the settings row lives in the gateway's own
     * database, and this app has no second copy of it to write to.
     */
    /**
     * Clears the stored password hash, returning the dashboard to the default.
     *
     * The gateway refuses this from anywhere but this device: a caller arriving
     * through a tunnel is exactly who must not be able to lock the operator out
     * of their own dashboard. It needs a running gateway because the settings
     * row lives in the gateway's own database, and this app has no second copy
     * of it to write to.
     */
    private fun resetPassword() {
        passwordStatus.text = getString(R.string.password_resetting)
        viewLifecycleOwner.lifecycleScope.launch {
            val url = GatewayConfig(requireContext()).dashboardUrl() + "api/auth/reset-password"
            val body = "{}".toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(url).post(body).build()
            val outcome = runCatching {
                OkHttpClient().newCall(request).execute().use { resp ->
                    if (resp.isSuccessful) {
                        "Password reset. The dashboard is back to the default."
                    } else {
                        "Reset failed (HTTP ${resp.code})."
                    }
                }
            }
            passwordStatus.text = outcome.getOrElse { "Reset failed: ${it.message}" }
            // The reset drops the operator back to the default, so whatever was
            // stored here is now a password the gateway will reject. Leaving it
            // would make the next dashboard open spend one of the gateway's five
            // login attempts discovering that, and a second one discovering it
            // again.
            if (outcome.isSuccess) passwordStore.clear()
        }
    }

    private fun afterTextChanged(block: () -> Unit): TextWatcher {
        return object : TextWatcher {
            override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit
            override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) = Unit
            override fun afterTextChanged(s: Editable?) = block()
        }
    }
    companion object {
        // Request code for the folder picker. Arbitrary but unique within this
        // activity, which is the only scope that sees it.
        private const val REQUEST_PICK_DIR = 4101
        private const val REQUEST_CREATE_BACKUP = 4102
        private const val REQUEST_OPEN_BACKUP = 4103
        private const val STOP_TIMEOUT_MS = 10_000L
        private const val STOP_POLL_MS = 100L
    }
}
