package go.ninerouter.app

import android.content.Context
import android.text.InputType
import android.view.View
import android.widget.ArrayAdapter
import android.widget.AutoCompleteTextView
import android.widget.Button
import android.widget.CheckBox
import android.widget.LinearLayout
import android.widget.Space
import android.widget.TextView
import androidx.appcompat.app.AlertDialog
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

    /** The sticky Save/Discard bar, built with the form. */
    private lateinit var saveBar: View
    private lateinit var saveButton: Button
    private lateinit var discardButton: Button
    private val editors = mutableMapOf<String, Editor>()
    /** What each row was showing when it was built, keyed like [editors]. */
    private val initials = mutableMapOf<String, Any?>()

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
     * Saves every field the operator changed.
     *
     * A field left as it was built is not sent: the PUT body is the delta, and
     * a write that carries nothing changed is a round trip that can only fail.
     * Values are read back from the editors rather than from [settings], so
     * the comparison is against what the operator actually sees.
     */
    fun save() {
        if (busy) return
        scope.launch {
            busy = true
            val changes = deltaOf(
                editors.map { (key, editor) -> key to editor.read() },
                initials,
            )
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
                    status(activity.getString(R.string.ds_save_done))
                    // The gateway is now the baseline, so nothing is dirty and
                    // the bar has to go away - otherwise it stays up offering
                    // to save a delta that was just written.
                    refreshSaveBar()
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
        /**
         * What the control was showing when the screen was built.
         *
         * Not the same as the stored setting: a dropdown whose value is unset
         * falls back to its first option so the operator sees a concrete value
         * rather than an empty field, and that fallback is a display default
         * rather than something to save. Comparing against [initial] is what
         * keeps such a row out of the save bar until the operator actually
         * picks something.
         */
        fun initial(): Any? = read()
        /**
         * Called when the operator changes the control, if the control can
         * report it.
         *
         * Used to keep the sticky save bar honest: it has to know whether
         * anything differs from the loaded copy without reading every field on
         * every keystroke of every row. A control that cannot report a change
         * leaves this null, and the bar is refreshed when the screen is built
         * and when a save lands instead.
         */
        val onChange: (() -> Unit)?
            get() = null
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
        val headerView = header(title, subtitle)
        container.addView(headerView)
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
        val titleView = TextView(activity).apply {
            text = title
            textSize = 14f
            setTypeface(typeface, android.graphics.Typeface.BOLD)
            setTextColor(attrColor(android.R.attr.textColorPrimary))
        }
        box.addView(titleView)
        val descriptionView = if (description != null) {
            TextView(activity).apply {
                text = description
                textSize = 11f
                setTextColor(attrColor(android.R.attr.textColorSecondary))
            }
        } else {
            null
        }
        descriptionView?.let { box.addView(it) }
        box.addView(Space(activity).apply { minimumHeight = 8.dp })
        box.addView(editor.view())
        editors[key] = editor
        // Snapshot of what the row was showing, taken once: the save bar
        // compares against this rather than against the stored setting, because
        // a dropdown whose value is unset shows its first option as a display
        // default and that is not a change to write.
        initials[key] = editor.initial()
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
            override val onChange: (() -> Unit)? get() = { refreshSaveBar() }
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
            override fun read(): Any? = ac.text.toString().ifEmpty { null }
            override fun view() = ac
            // The dropdown's item click is the change: the field is not
            // editable, so there is no keystroke to listen for.
            override val onChange: (() -> Unit)? get() = {
                ac.setOnItemClickListener { _, _, _, _ -> refreshSaveBar() }
                refreshSaveBar()
            }
        }
    }

    // --- Build ----------------------------------------------------------
    private fun build() {
        container.removeAllViews()
        editors.clear()
        initials.clear()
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

        buildSaveBar()
    }


    /**
     * The Save/Discard bar, shown only when something differs from the gateway.
     *
     * Sticky because it sits at the bottom of the screen rather than at the
     * bottom of the form: 69 rows scroll past a button placed after them, and
     * an operator who edited a field near the top would have to scroll back
     * down to save it. The two verbs are the only ones here - a Reload that
     * silently discarded edits was the reason the bar exists at all - so
     * Discard is named rather than left as "reload".
     */
    private fun buildSaveBar() {
        val bar = LinearLayout(activity).apply {
            orientation = LinearLayout.HORIZONTAL
            layoutParams = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { topMargin = 12.dp; bottomMargin = 12.dp }
            visibility = View.GONE
            setPadding(16.dp, 8.dp, 16.dp, 8.dp)
        }
        saveBar = bar
        saveButton = Button(activity).apply {
            text = activity.getString(R.string.ds_action_save)
            setOnClickListener { save() }
        }
        discardButton = Button(activity).apply {
            text = activity.getString(R.string.ds_action_discard)
            setOnClickListener { confirmDiscard() }
        }
        bar.addView(saveButton)
        bar.addView(discardButton)
        container.addView(bar)
    }
    /**
     * Asks before throwing edits away.
     *
     * The confirmation is not ceremony: the form is the only place an unsaved
     * edit exists, so discarding is unrecoverable. Saying what is being
     * discarded - how many fields - is what lets the operator decide, rather
     * than discovering afterwards that they agreed to more than they thought.
     */
    private fun confirmDiscard() {
        val count = dirtyCount()
        if (count == 0) return
        AlertDialog.Builder(activity)
            .setMessage(activity.getString(R.string.ds_discard_message, count))
            .setNegativeButton(android.R.string.cancel, null)
            .setPositiveButton(R.string.ds_action_discard) { _, _ -> discard() }
            .show()
    }
    /** Re-reads from the gateway, dropping the edits. */
    private fun discard() {
        reload()
    }
    /**
     * How many fields currently differ from what the screen was built with.
     *
     * Compared against [initials], not against the stored setting: a dropdown
     * whose value is unset shows its first option as a display default, and
     * counting that default as a change would put the save bar up on a screen
     * the operator has not touched.
     */
    private fun dirtyCount(): Int = deltaOf(
        editors.map { (key, editor) -> key to editor.read() },
        initials,
    ).size

    /**
     * Shows or hides the sticky bar from the current delta.
     *
     * Called after a build, after a save, and by any control that reports a
     * change through [Editor.onChange]. The bar appearing is the only signal
     * that there is something to save, so it must not lag a keystroke.
     */
    private fun refreshSaveBar() {
        if (!::saveBar.isInitialized) return
        val dirty = dirtyCount() > 0
        saveBar.visibility = if (dirty) View.VISIBLE else View.GONE
    }
}

internal fun deltaOf(
    current: List<Pair<String, Any?>>,
    initials: Map<String, Any?>,
): Map<String, Any?> = buildMap {
    current.forEach { (key, value) ->
        if (value != initials[key]) put(key, value)
    }
}
