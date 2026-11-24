package go.ninerouter.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.json.JSONObject

/**
 * The tunnel backup document as the screen writes it and as a restore reads
 * it back.
 *
 * The whole feature is one round trip: the export packs the tunnel's mode,
 * credential and address into a document, the import unpacks it and starts
 * the tunnel in the same mode with the same values. A tunnel's public URL is
 * a pure function of those values, so the round trip is *exactly* the claim
 * "the buyer's phone answers on the address the seller's phone had" - and
 * the only part of that claim that can be wrong is this document. The live
 * e2e (real phone, real Cloudflare) exercises the transport; these tests pin
 * the contract the transport carries.
 *
 * The form values are passed as a raw [Map] rather than as widgets for the
 * reason the [TunnelBackup] class states: which values reach the document is
 * a decision about a value, and it is exercised here without a live form.
 *
 * Robolectric supplies the Android `org.json` implementation; no gateway is
 * involved, so the suite is deterministic and offline.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class TunnelBackupTest {
    // ---------------------------------------------------------------- quick
    /**
     * A quick tunnel's export travels and comes back intact.
     *
     * The short ID and the mapping worker URL are the two values that, fed
     * back into `enable`, make the gateway start the same stable tunnel -
     * the one whose address is already published. Losing either one is the
     * import that "succeeds" and then serves a different URL.
     */
    @Test
    fun `quick tunnel round trip keeps shortId and workerUrl`() {
        val built = TunnelBackup.build(
            mode = "quick",
            fields = mapOf(
                "shortId" to "stable-shop-42",
                "workerUrl" to "https://map.example.workers.dev",
                "token" to "",
                "cfApiToken" to "",
                "cfZone" to "",
                "customDomain" to "",
            ),
            status = TunnelStatus(),
            requireLogin = false,
            requireApiKey = false,
        )
        val read = TunnelBackup.parse(built.toString())
        assertNotNull(read)
        assertTrue(read!!.knownVersion)
        assertEquals("quick", read.mode)
        assertEquals("stable-shop-42", read.shortId)
        assertEquals("https://map.example.workers.dev", read.workerUrl)
        assertEquals("", read.token)
        assertEquals("", read.cfApiToken)
        assertEquals("", read.cfZone)
        assertFalse(read.requireLogin)
        assertFalse(read.requireApiKey)
    }
    // ---------------------------------------------------------------- named
    /**
     * A named tunnel's connector token is the credential the restore must
     * replay verbatim; a truncated or dropped token starts a different
     * tunnel and the address is gone.
     */
    @Test
    fun `named tunnel round trip keeps the connector token and domain`() {
        val built = TunnelBackup.build(
            mode = "named",
            fields = mapOf(
                "shortId" to "",
                "workerUrl" to "",
                "token" to "QVFBQUFBQUFBQUFBQmxvcmVh...",
                "cfApiToken" to "",
                "cfZone" to "",
                "customDomain" to "shop.example.com",
            ),
            status = TunnelStatus(),
            requireLogin = false,
            requireApiKey = false,
        )
        val read = TunnelBackup.parse(built.toString())!!
        assertEquals("named", read.mode)
        assertEquals("QVFBQUFBQUFBQUFBQmxvcmVh...", read.token)
        assertEquals("shop.example.com", read.customDomain)
    }
    // ---------------------------------------------------------------- auto
    /**
     * An auto-provisioned tunnel is recreated from the Cloudflare API token,
     * and it must land in the same account: the zone the form leaves blank
     * comes from the gateway's report, and the account id the form has no box
     * for comes from the gateway too. A restore into a different account is a
     * restore that provisions a tunnel nobody can see.
     */
    @Test
    fun `auto tunnel round trip fills zone and account from the gateway`() {
        val built = TunnelBackup.build(
            mode = "auto",
            fields = mapOf(
                "shortId" to "",
                "workerUrl" to "",
                "token" to "",
                "cfApiToken" to "cfat_real_token",
                "cfZone" to "",
                "customDomain" to "shop.example.com",
            ),
            status = TunnelStatus(cfZone = "example.com", cfAccountId = "acct-7788"),
            requireLogin = true,
            requireApiKey = false,
        )
        // The form left the zone blank, so the gateway's value is what ships.
        val raw = JSONObject(built.toString())
        assertEquals("example.com", raw.getString("cfZone"))
        assertEquals("acct-7788", raw.getString("cfAccountId"))
        val read = TunnelBackup.parse(built.toString())!!
        assertEquals("auto", read.mode)
        assertEquals("cfat_real_token", read.cfApiToken)
        assertEquals("example.com", read.cfZone)
        assertEquals("acct-7788", read.cfAccountId)
        assertTrue(read.requireLogin)
    }
    /**
     * When the operator has typed a zone into the form, that is the value the
     * gateway is about to use, and it must win over the last reported one -
     * the same rule that keeps the address honest on the way out.
     */
    @Test
    fun `form zone wins over the gateway's last reported zone`() {
        val built = TunnelBackup.build(
            mode = "auto",
            fields = mapOf(
                "shortId" to "",
                "workerUrl" to "",
                "token" to "",
                "cfApiToken" to "cfat_real_token",
                "cfZone" to "renamed.example.com",
                "customDomain" to "shop.example.com",
            ),
            status = TunnelStatus(cfZone = "old.example.com"),
            requireLogin = false,
            requireApiKey = false,
        )
        assertEquals(
            "renamed.example.com",
            JSONObject(built.toString()).getString("cfZone"),
        )
    }
    // ---------------------------------------------------------------- gate
    /**
     * The safety switches the gateway's tunnel gate refuses to lift without
     * are carried in the document, so the restore can re-apply them on the
     * other device instead of starting a tunnel the gateway will not expose.
     */
    @Test
    fun `the tunnel gate flags survive the round trip`() {
        val built = TunnelBackup.build(
            mode = "quick",
            fields = mapOf("shortId" to "stable-shop-42"),
            status = TunnelStatus(),
            requireLogin = true,
            requireApiKey = true,
        )
        val read = TunnelBackup.parse(built.toString())!!
        assertTrue(read.requireLogin)
        assertTrue(read.requireApiKey)
    }
    // ---------------------------------------------------------------- shape
    /**
     * Blank boxes do not ship as empty strings: the document carries only what
     * the tunnel actually has, so a restore can tell "the form was empty" from
     * "the field is a required empty" and never pads a credential with noise.
     */
    @Test
    fun `blank values are dropped from the document`() {
        val built = TunnelBackup.build(
            mode = "quick",
            fields = mapOf(
                "shortId" to "stable-shop-42",
                "workerUrl" to "",
                "token" to "   ",
            ),
            status = TunnelStatus(),
            requireLogin = false,
            requireApiKey = false,
        )
        val raw = JSONObject(built.toString())
        assertFalse(raw.has("workerUrl"))
        assertFalse(raw.has("token"))
        assertEquals("stable-shop-42", raw.getString("shortId"))
    }
    /**
     * A document that is not a tunnel backup is rejected outright, so pasting
     * the wrong thing in cannot be applied as if it were one.
     */
    @Test
    fun `a document that is not a tunnel backup does not parse`() {
        assertNull(TunnelBackup.parse("{ \"version\": 1 }"))
        assertNull(TunnelBackup.parse("{ \"kind\": \"other\" }"))
        assertNull(TunnelBackup.parse("not json at all"))
        assertNull(TunnelBackup.parse(""))
    }
    /**
     * A backup whose version this app does not understand still parses - so
     * the operator can see what the file carries - but it is flagged, and the
     * caller refuses to apply it rather than guess what a newer or older
     * version meant by the fields.
     */
    @Test
    fun `an unknown version parses but is flagged as unknown`() {
        val unknown = JSONObject(TunnelBackup.build(
            mode = "quick",
            fields = mapOf("shortId" to "x"),
            status = TunnelStatus(),
            requireLogin = false,
            requireApiKey = false,
        ).toString()).put("version", 99)
        val read = TunnelBackup.parse(unknown.toString())
        assertNotNull(read)
        assertFalse(read!!.knownVersion)
        assertEquals("quick", read.mode)
    }
}
