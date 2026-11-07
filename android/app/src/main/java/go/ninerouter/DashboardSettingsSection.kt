package go.ninerouter.app

import android.content.Context
import android.text.InputType
import android.view.View
import android.view.ViewGroup
import android.widget.ArrayAdapter
import android.widget.AutoCompleteTextView
import android.widget.Button
import android.widget.CheckBox
import android.widget.CompoundButton
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.RadioButton
import android.widget.RadioGroup
import android.widget.ScrollView
import android.widget.Space
import android.widget.TextView
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * The dashboard's settings, edited natively.
 *
 * Built in code rather than XML because the field list is the dashboard's own:
 * 69 writable keys, several of them nested objects, and a layout resource per
 * screen would have to be re-declared every time a key is added upstream. The
 * tradeoff is that this file carries the row-construction the XML used to, so
 * the helpers are shared and a new category is a call to [category] plus rows.
 *
 * The dashboard remains the source of truth. [DashboardSettingsStore.save]
 * reads the stored row before writing, so an edit made here lands on top of
 * whatever the dashboard last wrote, and a field this screen does not render is
 * never dropped by it. There is no local cache to reconcile and no last-writer
 * conflict to resolve: a save is a round trip, not a merge of two histories.
 */
class DashboardSettingsSection(
    private val activity: Context,
    private val scope: CoroutineScope,
    private val store: DashboardSettingsStore,
    private val onChange: () -> Unit,
) {
    private val container = LinearLayout(activity).apply {
        orientation = LinearLayout.VERTICAL
        layoutParams = LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT,
            LinearLayout.LayoutParams.WRAP_CONTENT
        )
    }

    /** The screen's working copy. A save writes only what differs from it. */
    private var settings = DashboardSettings()

    /** True while [reload] is in flight, so a second tap cannot double-write. */
    private var busy = false

    /** Views that must be rebuilt when the model changes, keyed by field name. */
    private val editors = mutableMapOf<String, Editor>()

    val view: View get() = container

    /**
     * Loads the stored settings and builds the screen.
     *
     * On failure the screen is not built: an empty form saved back would send
     * every field as unset, which the server would read as "clear these". The
     * operator sees the reason and the fields keep their last known values.
     */
    fun start() {
        scope.launch {
            busy = true
            // The status line is attached before the load resolves, so the
            // failure path has somewhere to write. Adding it only in [build]
            // left a failed load with no visible reason at all: the form was
            // never built, and the toast that used to carry the message was
            // gone before it could be read. The guard is for [reload]: the
            // view is already attached from the previous pass, and
            // addView on a child with a parent throws.
            if (statusView.parent == null) container.addView(statusView)
            val loaded = withContext(Dispatchers.IO) { store.load() }
            busy = false
            if (loaded == null) {
                status(activity.getString(R.string.ds_load_failed))
                return@launch
            }
            settings = loaded
            build()
            status(null)
        }
    }

    /** Re-reads from the gateway, discarding unsaved edits. */
    fun reload() {
        start()
    }

    /**
     * Saves every field whose value differs from the loaded copy.
     *
     * A field edited back to its stored value is not sent: the PUT body is the
     * delta, and a write that carries nothing changed is a round trip that can
     * only fail. Values are read back from the editors rather than from
     * [settings], so the comparison is against what the operator actually sees.
     */
    fun save() {
        if (busy) return
        scope.launch {
            busy = true
            val changes = editors.mapNotNull { (key, editor) ->
                val value = editor.read()
                if (value != settings.valueOf(key)) key to value else null
            }.toMap()
            busy = false
            if (changes.isEmpty()) {
                status(activity.getString(R.string.ds_save_nothing))
                return@launch
            }
            busy = true
            val result = withContext(Dispatchers.IO) { store.save(changes) }
            busy = false
            when {
                result.isSuccess -> {
                    settings = result.getOrThrow()
                    onChange()
                    status(activity.getString(R.string.ds_save_done))
                }
                else -> status(
                    activity.getString(R.string.ds_save_failed, result.exceptionOrNull()?.message ?: ""),
                )
            }
        }
    }

    /** One control bound to one dashboard setting key. */
    private interface Editor {
        /** The value to send, or `null` when the field is unset. */
        fun read(): Any?
        /** The control itself, added to the row by the caller. */
        fun view(): View
    }

    /**
     * The one line that says what the last load or save did.
     *
     * A view rather than a [Toast]: every message this class emits is about a
     * form the operator is looking at, and a load failure is the one that must
     * not vanish - the form is empty when it fails, so a toast that disappears
     * leaves a blank screen with no stated reason. Kept in the container so it
     * scrolls with the rows it describes.
     */
    private val statusView = TextView(activity).apply {
        textSize = 13f
        setTextColor(attrColor(android.R.attr.textColorSecondary))
        visibility = View.GONE
        setPadding(4.dp, 8.dp, 4.dp, 8.dp)
    }
    private fun status(message: String?) {
        statusView.text = message.orEmpty()
        statusView.visibility = if (message.isNullOrBlank()) View.GONE else View.VISIBLE
    }

    // --- Layout helpers -------------------------------------------------

    private fun category(title: String, subtitle: String? = null) {
        container.addView(header(title, subtitle))
    }

    private fun header(title: String, subtitle: String?): View {
        val box = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            layoutParams = cardParams()
            setPadding(16.dp, 16.dp, 16.dp, 16.dp)
        }
        box.addView(TextView(activity).apply {
            text = title
            textSize = 16f
            setTypeface(typeface, android.graphics.Typeface.BOLD)
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        })
        if (subtitle != null) {
            box.addView(TextView(activity).apply {
                text = subtitle
                textSize = 12f
                setTextColor(attrColor(android.R.attr.textColorSecondary))
            })
        }
        return box
    }

    /** A labelled row: title, optional description, and the control itself. */
    private fun row(
        key: String,
        title: String,
        description: String? = null,
        editor: Editor
    ): View {
        val box = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            layoutParams = cardParams()
            setPadding(16.dp, 14.dp, 16.dp, 14.dp)
        }
        box.addView(TextView(activity).apply {
            text = title
            textSize = 14f
            setTypeface(typeface, android.graphics.Typeface.BOLD)
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        })
        if (description != null) {
            box.addView(TextView(activity).apply {
                text = description
                textSize = 11f
                setTextColor(attrColor(android.R.attr.textColorSecondary))
            })
        }
        box.addView(Space(activity).apply { minimumHeight = 8.dp })
        box.addView(editor.view())
        editors[key] = editor
        return box
    }

    private fun cardParams() = LinearLayout.LayoutParams(
        LinearLayout.LayoutParams.MATCH_PARENT,
        LinearLayout.LayoutParams.WRAP_CONTENT
    ).apply { topMargin = 12.dp; bottomMargin = 12.dp }

    private fun attrColor(attr: Int): Int {
        val typed = activity.obtainStyledAttributes(intArrayOf(attr))
        val color = typed.getColor(0, 0xFF000000.toInt())
        typed.recycle()
        return color
    }

    private val Int.dp: Int get() = (this * activity.resources.displayMetrics.density).toInt()

    // --- Controls -------------------------------------------------------

    private fun checkbox(
        initial: Boolean?,
        onChange: (Boolean) -> Unit
    ): Editor {
        val cb = CheckBox(activity)
        cb.isChecked = initial == true
        cb.setOnCheckedChangeListener { _, checked -> onChange(checked) }
        return object : Editor {
            override fun read() = cb.isChecked
            override fun view() = cb
        }
    }

    private fun text(
        key: String,
        initial: String?,
        hint: String? = null,
        numeric: Boolean = false,
        multiline: Boolean = false,
        password: Boolean = false
    ): Editor {
        val et = EditText(activity).apply {
            setText(initial ?: "")
            this.hint = hint
            inputType = when {
                password -> InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
                numeric -> InputType.TYPE_CLASS_NUMBER
                multiline -> InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_MULTI_LINE
                else -> InputType.TYPE_CLASS_TEXT
            }
            if (multiline) {
                minLines = 3
                setHorizontallyScrolling(false)
            }
            setTextColor(attrColor(android.R.attr.textColorPrimary))
            setHintTextColor(attrColor(android.R.attr.textColorSecondary))
        }
        return object : Editor {
            override fun read(): Any? {
                val raw = et.text.toString()
                if (numeric) {
                    // A blank numeric field means "unset", not zero: sending 0
                    // would set a limit of zero, which locks the dashboard out.
                    return if (raw.isBlank()) null else raw.toIntOrNull()
                }
                return raw
            }
            override fun view() = et
        }
    }

    /** A dropdown over a closed set, matching the dashboard's own options. */
    private fun choice(
        key: String,
        initial: String?,
        options: List<String>
    ): Editor {
        val ac = AutoCompleteTextView(activity).apply {
            setAdapter(ArrayAdapter(activity, android.R.layout.simple_list_item_1, options))
            setText(initial ?: options.firstOrNull() ?: "", false)
            inputType = InputType.TYPE_NULL
            setOnClickListener { showDropDown() }
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        }
        return object : Editor {
            override fun read() = ac.text.toString()
            override fun view() = ac
        }
    }

    private fun radio(
        initial: String?,
        options: List<Pair<String, String>>,
        onChange: (String) -> Unit
    ): Editor {
        val group = RadioGroup(activity).apply { orientation = RadioGroup.VERTICAL }
        options.forEach { (value, label) ->
            val rb = RadioButton(activity).apply {
                text = label
                tag = value
                isChecked = initial == value
                setTextColor(attrColor(android.R.attr.textColorPrimary))
            }
            group.addView(rb)
        }
        group.setOnCheckedChangeListener { _, checkedId ->
            val rb = group.findViewById<RadioButton>(checkedId)
            onChange(rb?.tag as? String ?: "")
        }
        return object : Editor {
            override fun read(): Any? =
                group.findViewById<RadioButton>(group.checkedRadioButtonId)?.tag as? String
            override fun view() = group
        }
    }

    // --- Build ----------------------------------------------------------

    private fun build() {
        container.removeAllViews()
        editors.clear()
        // The status line is re-attached with the rows: it is the one element
        // that belongs to the form as a whole rather than to any category, and
        // it has to sit above the first category so a load failure is the first
        // thing read rather than something below the fold.
        container.addView(statusView)

        // --- Security ----------------------------------------------------
        category(activity.getString(R.string.ds_cat_security), activity.getString(R.string.ds_cat_security_sub))
        container.addView(row("requireLogin", activity.getString(R.string.ds_require_login),
            activity.getString(R.string.ds_hint_require_login),
            checkbox(settings.requireLogin) { }))
        container.addView(row("requireApiKey", activity.getString(R.string.ds_require_api_key),
            activity.getString(R.string.ds_hint_require_api_key),
            checkbox(settings.requireApiKey) { }))
        container.addView(row("authMode", activity.getString(R.string.ds_auth_mode), null,
            choice("authMode", settings.authMode, listOf("password", "none", "oidc", "saml"))))
        container.addView(row("ssoType", activity.getString(R.string.ds_sso_type), null,
            choice("ssoType", settings.ssoType, listOf("none", "oidc", "saml"))))
        container.addView(row("oidcIssuerUrl", activity.getString(R.string.ds_oidc_issuer_url), null,
            text("oidcIssuerUrl", settings.oidcIssuerUrl)))
        container.addView(row("oidcClientId", activity.getString(R.string.ds_oidc_client_id), null,
            text("oidcClientId", settings.oidcClientId)))
        container.addView(row("oidcScopes", activity.getString(R.string.ds_oidc_scopes), null,
            text("oidcScopes", settings.oidcScopes)))
        container.addView(row("oidcLoginLabel", activity.getString(R.string.ds_oidc_login_label), null,
            text("oidcLoginLabel", settings.oidcLoginLabel)))
        container.addView(row("samlEntryPoint", activity.getString(R.string.ds_saml_entry_point), null,
            text("samlEntryPoint", settings.samlEntryPoint)))
        container.addView(row("samlIssuer", activity.getString(R.string.ds_saml_issuer), null,
            text("samlIssuer", settings.samlIssuer)))
        container.addView(row("samlCert", activity.getString(R.string.ds_saml_cert),
            activity.getString(R.string.ds_hint_saml_cert),
            text("samlCert", settings.samlCert, multiline = true)))
        container.addView(row("samlLoginLabel", activity.getString(R.string.ds_saml_login_label), null,
            text("samlLoginLabel", settings.samlLoginLabel)))
        container.addView(row("samlAttributeEmail", activity.getString(R.string.ds_saml_attribute_email), null,
            text("samlAttributeEmail", settings.samlAttributeEmail)))
        container.addView(row("samlAttributeName", activity.getString(R.string.ds_saml_attribute_name), null,
            text("samlAttributeName", settings.samlAttributeName)))
        container.addView(row("sessionTimeout", activity.getString(R.string.ds_session_timeout),
            activity.getString(R.string.ds_hint_session_timeout),
            text("sessionTimeout", settings.sessionTimeout)))
        container.addView(passwordCard())

        // --- Routing -----------------------------------------------------
        category(activity.getString(R.string.ds_cat_routing), activity.getString(R.string.ds_cat_routing_sub))
        container.addView(row("fallbackStrategy", activity.getString(R.string.ds_fallback_strategy), null,
            choice("fallbackStrategy", settings.fallbackStrategy, listOf("failover", "round-robin", "sticky"))))
        container.addView(row("comboStrategy", activity.getString(R.string.ds_combo_strategy), null,
            choice("comboStrategy", settings.comboStrategy, listOf("first-model", "all", "fastest"))))
        container.addView(row("stickyRoundRobinLimit", activity.getString(R.string.ds_sticky_limit),
            activity.getString(R.string.ds_blank_unset),
            text("stickyRoundRobinLimit", settings.stickyRoundRobinLimit?.toString(), numeric = true)))
        container.addView(row("comboStickyRoundRobinLimit", activity.getString(R.string.ds_combo_sticky_limit),
            activity.getString(R.string.ds_blank_unset),
            text("comboStickyRoundRobinLimit", settings.comboStickyRoundRobinLimit?.toString(), numeric = true)))
        container.addView(row("forceFallback", activity.getString(R.string.ds_force_fallback),
            activity.getString(R.string.ds_hint_force_fallback),
            checkbox(settings.forceFallback) { }))
        container.addView(row("enableObservability", activity.getString(R.string.ds_observability), null,
            checkbox(settings.enableObservability) { }))
        container.addView(row("observabilityMode", activity.getString(R.string.ds_observability_mode), null,
            choice("observabilityMode", settings.observabilityMode, listOf("full", "minimal"))))

        // --- Data --------------------------------------------------------
        category(activity.getString(R.string.ds_cat_data), activity.getString(R.string.ds_cat_data_sub))
        container.addView(row("retentionDays", activity.getString(R.string.ds_retention_days),
            activity.getString(R.string.ds_blank_unset),
            text("retentionDays", settings.retentionDays?.toString(), numeric = true)))
        container.addView(row("maxRequestRecords", activity.getString(R.string.ds_max_request_records),
            activity.getString(R.string.ds_blank_unset),
            text("maxRequestRecords", settings.maxRequestRecords?.toString(), numeric = true)))
        container.addView(row("usageHistoryRetentionDays", activity.getString(R.string.ds_usage_retention_days),
            activity.getString(R.string.ds_blank_unset),
            text("usageHistoryRetentionDays", settings.usageHistoryRetentionDays?.toString(), numeric = true)))

        // --- System prompt ----------------------------------------------
        category(activity.getString(R.string.ds_cat_prompt), activity.getString(R.string.ds_cat_prompt_sub))
        container.addView(row("systemPromptEnabled", activity.getString(R.string.ds_system_prompt_enabled), null,
            checkbox(settings.systemPromptEnabled) { }))
        container.addView(row("systemPromptPrefix", activity.getString(R.string.ds_system_prompt_prefix),
            activity.getString(R.string.ds_hint_system_prompt_prefix),
            text("systemPromptPrefix", settings.systemPromptPrefix, multiline = true)))
        container.addView(row("systemPromptSuffix", activity.getString(R.string.ds_system_prompt_suffix),
            activity.getString(R.string.ds_hint_system_prompt_suffix),
            text("systemPromptSuffix", settings.systemPromptSuffix, multiline = true)))

        // --- Network -----------------------------------------------------
        category(activity.getString(R.string.ds_cat_network), activity.getString(R.string.ds_cat_network_sub))
        container.addView(row("tunnelDashboardAccess", activity.getString(R.string.ds_tunnel_dashboard_access), null,
            checkbox(settings.tunnelDashboardAccess) { }))
        container.addView(row("tunnelWatchdogEnabled", activity.getString(R.string.ds_tunnel_watchdog), null,
            checkbox(settings.tunnelWatchdogEnabled) { }))
        container.addView(row("tailscaleWatchdogEnabled", activity.getString(R.string.ds_tailscale_watchdog), null,
            checkbox(settings.tailscaleWatchdogEnabled) { }))
        container.addView(row("hideUnusedTunnel", activity.getString(R.string.ds_hide_unused_tunnel), null,
            checkbox(settings.hideUnusedTunnel) { }))
        container.addView(row("tunnelWorkerUrl", activity.getString(R.string.ds_tunnel_worker_url), null,
            text("tunnelWorkerUrl", settings.tunnelWorkerUrl)))
        container.addView(row("outboundProxyEnabled", activity.getString(R.string.ds_outbound_proxy), null,
            checkbox(settings.outboundProxyEnabled) { }))
        container.addView(row("outboundProxyUrl", activity.getString(R.string.ds_outbound_proxy_url), null,
            text("outboundProxyUrl", settings.outboundProxyUrl)))
        container.addView(row("outboundNoProxy", activity.getString(R.string.ds_outbound_no_proxy),
            activity.getString(R.string.ds_hint_outbound_no_proxy),
            text("outboundNoProxy", settings.outboundNoProxy)))

        // --- Branding ----------------------------------------------------
        category(activity.getString(R.string.ds_cat_branding), activity.getString(R.string.ds_cat_branding_sub))
        container.addView(row("appName", activity.getString(R.string.ds_app_name), null,
            text("appName", settings.appName)))
        container.addView(row("appLogoUrl", activity.getString(R.string.ds_app_logo_url),
            activity.getString(R.string.ds_hint_app_logo_url),
            text("appLogoUrl", settings.appLogoUrl)))

        // --- Updates -----------------------------------------------------
        category(activity.getString(R.string.ds_cat_updates), activity.getString(R.string.ds_cat_updates_sub))
        container.addView(row("autoUpdate", activity.getString(R.string.ds_auto_update), null,
            checkbox(settings.autoUpdate) { }))

        buildSaveBar()
    }

    /** The two buttons both screens end with. */
    private fun buildSaveBar() {
        val saveBar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            layoutParams = cardParams()
        }
        val saveButton = Button(activity).apply {
            text = activity.getString(R.string.ds_action_save)
            setOnClickListener { save() }
        }
        val reloadButton = Button(activity).apply {
            text = activity.getString(R.string.ds_action_reload)
            setOnClickListener { reload() }
        }
        saveBar.addView(saveButton)
        saveBar.addView(reloadButton)
        container.addView(saveBar)
    }
    /**
     * The password card is separate from [row] because it is the one field that
     * cannot round-trip: the GET response strips it and answers with
     * `hasPassword` instead, so the field is written through the
     * change-password call rather than through the settings row.
     */
    private fun passwordCard(): View {
        val box = LinearLayout(activity).apply {
            orientation = LinearLayout.VERTICAL
            layoutParams = cardParams()
            setPadding(16.dp, 14.dp, 16.dp, 14.dp)
        }
        box.addView(TextView(activity).apply {
            text = activity.getString(R.string.ds_password_title)
            textSize = 14f
            setTypeface(typeface, android.graphics.Typeface.BOLD)
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        })
        box.addView(TextView(activity).apply {
            text = activity.getString(
                if (settings.hasPassword == true) R.string.ds_password_set else R.string.ds_password_unset,
            )
            textSize = 11f
            setTextColor(attrColor(android.R.attr.textColorSecondary))
        })
        val current = EditText(activity).apply {
            hint = activity.getString(R.string.ds_hint_current_password)
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        }
        val next = EditText(activity).apply {
            hint = activity.getString(R.string.ds_hint_new_password)
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        }
        val confirm = EditText(activity).apply {
            hint = activity.getString(R.string.ds_hint_repeat_password)
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        }
        val button = Button(activity).apply {
            text = activity.getString(R.string.ds_action_change_password)
            setOnClickListener {
                val new = next.text.toString()
                when {
                    new.isEmpty() -> status(activity.getString(R.string.ds_password_required))
                    new != confirm.text.toString() -> status(activity.getString(R.string.ds_password_mismatch))
                    else -> scope.launch {
                        val r = withContext(Dispatchers.IO) {
                            store.changePassword(current.text.toString(), new)
                        }
                        if (r.isSuccess) {
                            current.setText(""); next.setText(""); confirm.setText("")
                            settings = settings.copy(hasPassword = true)
                            onChange()
                            status(activity.getString(R.string.ds_password_changed))
                        } else {
                            status(
                                activity.getString(
                                    R.string.ds_password_change_failed,
                                    r.exceptionOrNull()?.message ?: "",
                                ),
                            )
                        }
                    }
                }
            }
        }
        box.addView(current); box.addView(next); box.addView(confirm); box.addView(button)
        return box
    }
}
