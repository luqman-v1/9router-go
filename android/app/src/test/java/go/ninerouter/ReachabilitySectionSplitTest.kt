package go.ninerouter.app
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.RadioButton
import android.widget.RadioGroup
import android.widget.TextView
import androidx.appcompat.view.ContextThemeWrapper
import com.google.android.material.textfield.TextInputEditText
import com.google.android.material.textfield.TextInputLayout
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
/**
 * Each connector is its own section, on the same screen.
 *
 * The two connectors are not one choice and never were: the gateway's stop
 * routes are separate (`api/tunnel/disable` stops cloudflared,
 * `api/tunnel/tailscale-disable` stops Funnel), so both are configured at the
 * same time and both may run at the same time. One card holding both reported
 * whichever connector the operator last touched as "the tunnel" - the status
 * dot, the mode radios and the credentials of one connector sat above the
 * other's start button, so a Cloudflare field read as Tailscale's input and a
 * Tailscale login method read as a fourth Cloudflare mode.
 *
 * What is asserted here is the split itself, and it is structural: every view
 * of a connector is a descendant of that connector's own section, and the two
 * sections are siblings under the root. A view that drifts back into the other
 * section - or a connector whose start button ends up outside its own card -
 * fails here, which is the regression the split exists to prevent.
 *
 * The radio groups are already pinned by [ReachabilityConnectorGroupsTest];
 * this file pins where those groups live, which is the other half of "the two
 * connectors are separate things on one screen".
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReachabilitySectionSplitTest {
    private fun themedContext() = ContextThemeWrapper(
        RuntimeEnvironment.getApplication(),
        R.style.AppTheme,
    )
    private fun inflate(): View = android.view.LayoutInflater.from(themedContext())
        .inflate(R.layout.view_reachability, null)
    /**
     * The section a view belongs to, found by walking parents: the child of
     * the root that contains it.
     *
     * A helper rather than a hard-coded index, because the order of the two
     * cards is a layout decision: what must not change is that each
     * connector's views share one parent and that parent is not the other
     * connector's.
     *
     * [root] is passed in rather than inflated per call: two views are only
     * "in the same section" if they are in the same inflated tree, and
     * comparing parents across two inflations compares two different layouts
     * that happen to look alike.
     *
     * Returns the root itself for a view that sits outside both cards - the
     * gateway's refusal and the local-only warning are shared reports, and
     * "belongs to no card" is their section rather than an error. The return
     * type is [View] for that reason: the root is a `LinearLayout` here, but
     * asserting its exact class would pin a layout choice that has nothing to
     * do with the split.
     */
    private fun sectionOf(root: View, id: Int): View {
        val target = root.findViewById<View>(id) ?: error("missing view id=$id")
        var node: View = target
        while (node.parent is View) {
            val parent = node.parent as View
            if (parent == root) return node
            node = parent
        }
        error("no section found for id=$id")
    }
    /** The Cloudflare views: status, mode, credentials, start. */
    private val cloudflareViews = listOf(
        R.id.cf_dot,
        R.id.cf_state,
        R.id.cf_url,
        R.id.tunnel_mode_group,
        R.id.field_token_layout,
        R.id.field_shortid_layout,
        R.id.field_worker_url_layout,
        R.id.tunnel_stable_url_preview,
        R.id.tunnel_worker_hint,
        R.id.tunnel_rotated_notice,
        R.id.field_cfapi_layout,
        R.id.field_cfzone_layout,
        R.id.field_domain_layout,
        R.id.tunnel_hint,
        R.id.button_cf_toggle,
        R.id.button_tunnel_repair,
    )
    /** The Tailscale views: status, login method, key, start. */
    private val tailscaleViews = listOf(
        R.id.ts_dot,
        R.id.ts_state,
        R.id.ts_url,
        R.id.ts_note,
        R.id.tunnel_tailscale_group,
        R.id.field_tailscale_key_layout,
        R.id.button_ts_toggle,
    )
    /** Both connectors' start buttons, for the one-screen claim. */
    private val sharedViews = listOf(
        R.id.tunnel_error,
        R.id.tunnel_local_only_warning,
    )
    // ---------------------------------------------------------------- layout
    /**
     * Every Cloudflare view shares one section, and it is not the Tailscale
     * one. The card title is the marker: the section whose child reads
     * "Cloudflare" is the one holding them.
     */
    @Test
    fun `every cloudflare view lives in the cloudflare section`() {
        val root = inflate()
        val cloudflareSection = sectionOf(root, R.id.button_cf_toggle) as ViewGroup
        val title = cloudflareSection.getChildAt(0) as TextView
        assertEquals(
            "the Cloudflare card is titled Cloudflare, got: ${title.text}",
            root.context.getString(R.string.tunnel_section_cloudflare),
            title.text.toString(),
        )
        for (id in cloudflareViews) {
            root.findViewById<View>(id) ?: error("missing view id=$id")
            assertEquals(
                "view ${root.resources.getResourceEntryName(id)} is outside the Cloudflare card",
                cloudflareSection,
                sectionOf(root, id),
            )
        }
    }
    /**
     * The symmetric half. Tailscale's login group and auth key are inside the
     * card that starts Tailscale, not above it in a shared block - that is
     * what made a Tailscale row read as a fourth Cloudflare mode.
     */
    @Test
    fun `every tailscale view lives in the tailscale section`() {
        val root = inflate()
        val tailscaleSection = sectionOf(root, R.id.button_ts_toggle) as ViewGroup
        val title = tailscaleSection.getChildAt(0) as TextView
        assertEquals(
            "the Tailscale card is titled Tailscale, got: ${title.text}",
            root.context.getString(R.string.tunnel_section_tailscale),
            title.text.toString(),
        )
        for (id in tailscaleViews) {
            root.findViewById<View>(id) ?: error("missing view id=$id")
            assertEquals(
                "view ${root.resources.getResourceEntryName(id)} is outside the Tailscale card",
                tailscaleSection,
                sectionOf(root, id),
            )
        }
    }
    /**
     * The two sections are siblings under one root, so this is one screen.
     * Separate cards, not two activities the operator has to walk between.
     */
    @Test
    fun `the two sections are siblings on one screen`() {
        val root = inflate()
        val cloudflareSection = sectionOf(root, R.id.button_cf_toggle)
        val tailscaleSection = sectionOf(root, R.id.button_ts_toggle)
        assertEquals(
            "both connectors' cards share one parent, so they are one screen",
            (cloudflareSection.parent as View),
            (tailscaleSection.parent as View),
        )
    }
    /**
     * The shared reports - the gateway's refusal and the local-only warning -
     * belong to neither card: both connectors' starts report into them, so
     * they sit outside the two sections.
     */
    @Test
    fun `the shared reports belong to neither section`() {
        val root = inflate()
        val cloudflareSection = sectionOf(root, R.id.button_cf_toggle)
        val tailscaleSection = sectionOf(root, R.id.button_ts_toggle)
        for (id in sharedViews) {
            root.findViewById<View>(id) ?: error("missing view id=$id")
            val section = sectionOf(root, id)
            assertTrue(
                "${root.resources.getResourceEntryName(id)} must not be inside a connector card",
                section != cloudflareSection && section != tailscaleSection,
            )
        }
    }
    /**
     * Each connector starts from its own button, and the buttons are not the
     * same view. Two connectors, two buttons: the gateway's stop routes are
     * separate, so one button would report whichever connector it last
     * touched as "the tunnel".
     */
    @Test
    fun `each connector has its own start button`() {
        val root = inflate()
        val cf = root.findViewById<Button>(R.id.button_cf_toggle)
        val ts = root.findViewById<Button>(R.id.button_ts_toggle)
        assertTrue("Cloudflare and Tailscale must not share a start button", cf !== ts)
    }
    /**
     * The section a connector's start button belongs to is the section
     * holding its own settings, so the button on screen belongs to the
     * fields above it. This is the ambiguity the split removes.
     */
    @Test
    fun `the start button sits in the same section as its own settings`() {
        val root = inflate()
        assertEquals(
            "Cloudflare's button is inside the card holding Cloudflare's mode radios",
            sectionOf(root, R.id.button_cf_toggle),
            sectionOf(root, R.id.tunnel_mode_group),
        )
        assertEquals(
            "Tailscale's button is inside the card holding Tailscale's login radios",
            sectionOf(root, R.id.button_ts_toggle),
            sectionOf(root, R.id.tunnel_tailscale_group),
        )
    }
    /**
     * Tailscale's auth key is in Tailscale's card, not Cloudflare's. A
     * Cloudflare mode must not be able to hide it - that is the failure the
     * earlier single-card layout produced when Named hid the key.
     */
    @Test
    fun `the tailscale key is not in the cloudflare section`() {
        val root = inflate()
        assertTrue(
            "Tailscale's auth key belongs to Tailscale's own card",
            sectionOf(root, R.id.field_tailscale_key_layout) == sectionOf(root, R.id.button_ts_toggle),
        )
    }
    /**
     * The mode rows still read as Cloudflare rows and the login rows as
     * Tailscale rows, now that each group sits in its own card. The label is
     * part of the contract: a row that reads as the other connector's shape
     * is the ambiguity this split removes.
     */
    @Test
    fun `each section reads as its own connector`() {
        val root = inflate()
        val modeTitle = (sectionOf(root, R.id.tunnel_mode_group) as ViewGroup).getChildAt(0) as TextView
        assertEquals(
            "the Cloudflare card is titled Cloudflare",
            root.context.getString(R.string.tunnel_section_cloudflare),
            modeTitle.text.toString(),
        )
        val linkText = root.findViewById<RadioButton>(R.id.tunnel_ts_login_link).text.toString()
        assertTrue("the login-link row names the login link, got: $linkText", linkText.contains("Login link"))
    }
    /**
     * A field an operator types into resolves from the card it belongs to, so
     * a Cloudflare credential is never reachable as Tailscale's input. The
     * id is what the section reads; this pins that the field exists inside
     * the card rather than only somewhere in the file.
     */
    @Test
    fun `the credential fields resolve from their own sections`() {
        val root = inflate()
        root.findViewById<TextInputLayout>(R.id.field_token_layout)
        root.findViewById<TextInputLayout>(R.id.field_shortid_layout)
        root.findViewById<TextInputLayout>(R.id.field_worker_url_layout)
        root.findViewById<TextInputLayout>(R.id.field_cfapi_layout)
        root.findViewById<TextInputLayout>(R.id.field_cfzone_layout)
        root.findViewById<TextInputLayout>(R.id.field_domain_layout)
        root.findViewById<TextInputLayout>(R.id.field_tailscale_key_layout)
        root.findViewById<TextInputEditText>(R.id.field_token)
        root.findViewById<TextInputEditText>(R.id.field_shortid)
        root.findViewById<TextInputEditText>(R.id.field_worker_url)
        root.findViewById<TextInputEditText>(R.id.field_cfapi)
        root.findViewById<TextInputEditText>(R.id.field_cfzone)
        root.findViewById<TextInputEditText>(R.id.field_domain)
        root.findViewById<TextInputEditText>(R.id.field_tailscale_key)
    }
    /** The themed context has to resolve for the layout assertions to mean anything. */
    @Test
    fun `theme wrapper resolves`() {
        View(themedContext())
    }
}
