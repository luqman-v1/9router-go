package go.ninerouter.app
import go.ninerouter.app.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * Which Cloudflare mode shows which fields, and what the stable-ID preview says.
 *
 * The stable ID is a mapping-service identity: the gateway registers
 * `r<shortId>` against whatever `*.trycloudflare.com` address a quick tunnel
 * got on this connect, so the alias survives the reconnect that rotates the
 * address underneath it. That makes it a quick-tunnel field and nothing else -
 * a named tunnel's hostname is fixed on the Cloudflare side, and an
 * auto-provisioned one is created by the gateway, so neither has an address to
 * map. It used to sit in the named group, where it read as the tunnel's own id
 * and did nothing.
 *
 * [ReachabilitySection.modeFields], [ReachabilitySection.stableUrl] and
 * [ReachabilitySection.rotatedPreviousUrl] are asserted directly, because they
 * are where the rules live. Asserting the views instead would mean a gateway,
 * a coroutine and a screen behind them, for a decision that is a fact about
 * three radio buttons and two strings.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ReachabilityModeFieldsTest {
    // ------------------------------------------------------------ per mode
    @Test
    fun `quick shows the stable id and nothing else`() {
        val shown = ReachabilitySection.modeFields(R.id.tunnel_mode_quick)
        assertTrue(
            "the stable ID is quick-tunnel's identity - the domain is fixed upstream",
            R.id.field_shortid_layout in shown,
        )
        // The mapping service is abc-tunnel.us, not a choice. Leaving the field
        // on screen only offered a way to type a host the worker does not
        // serve, and a typo there produces an address that resolves nowhere
        // with no error to explain it.
        assertTrue(
            "quick has one fixed mapping service, so it offers no field for it",
            R.id.field_worker_url_layout !in shown,
        )
        assertTrue(
            "a quick tunnel needs no Cloudflare credential at all",
            R.id.field_token_layout !in shown,
        )
        assertTrue(R.id.field_cfapi_layout !in shown)
    }

    @Test
    fun `named shows the connector token and not the stable id`() {
        val shown = ReachabilitySection.modeFields(R.id.tunnel_mode_named)
        assertTrue(R.id.field_token_layout in shown)
        assertTrue(
            "the stable ID maps a rotating address, and a named tunnel has none",
            R.id.field_shortid_layout !in shown,
        )
        assertTrue(R.id.field_worker_url_layout !in shown)
    }

    @Test
    fun `auto shows the api token and zone and not the stable id`() {
        val shown = ReachabilitySection.modeFields(R.id.tunnel_mode_auto)
        assertTrue(R.id.field_cfapi_layout in shown)
        assertTrue(R.id.field_cfzone_layout in shown)
        assertTrue(R.id.field_shortid_layout !in shown)
        assertTrue(R.id.field_worker_url_layout !in shown)
    }

    @Test
    fun `an unselected group is quick`() {
        // -1 is RadioGroup's "nothing checked", which is the state between
        // inflation and attach() because the layout pins no default. Quick is
        // the mode attach() selects, so resolving to it is what keeps a brief
        // unselected window from hiding the stable ID the default mode needs.
        assertEquals(
            ReachabilitySection.modeFields(R.id.tunnel_mode_quick),
            ReachabilitySection.modeFields(-1),
        )
    }

    @Test
    fun `the tailscale key is in no mode`() {
        // The whole point of the split: it belongs to Tailscale's own group,
        // and no Cloudflare mode has a say in it. A mode that hid it is what
        // once blanked the key a headless gateway needs.
        for (id in listOf(R.id.tunnel_mode_quick, R.id.tunnel_mode_named, R.id.tunnel_mode_auto)) {
            assertTrue(
                "$id must not touch the Tailscale key",
                R.id.field_tailscale_key_layout !in ReachabilitySection.modeFields(id),
            )
        }
    }

    // ----------------------------------------------------------- the address
    @Test
    fun `stable url prefixes the id onto the mapping service host`() {
        assertEquals(
            "https://rajaja.abc-tunnel.us",
            ReachabilitySection.stableUrl("ajaja", "https://abc-tunnel.us"),
        )
    }

    @Test
    fun `stable url falls back to the default mapping service`() {
        assertEquals(
            "https://rajaja.abc-tunnel.us",
            ReachabilitySection.stableUrl("ajaja", ""),
        )
    }

    @Test
    fun `stable url adds a scheme to a bare host and drops trailing slashes`() {
        assertEquals(
            "https://rmine.tunnel.example.com",
            ReachabilitySection.stableUrl("mine", "tunnel.example.com/"),
        )
    }

    @Test
    fun `no stable id means no address to preview`() {
        // The gateway then picks a random id, so there is nothing to show.
        // Showing one would describe an address the operator is not getting.
        assertEquals("", ReachabilitySection.stableUrl("", "https://abc-tunnel.us"))
        assertEquals("", ReachabilitySection.stableUrl("   ", "https://abc-tunnel.us"))
    }

    @Test
    fun `stable url is trimmed at the edges`() {
        assertEquals(
            "https://rmine.abc-tunnel.us",
            ReachabilitySection.stableUrl("  mine  ", "  https://abc-tunnel.us  "),
        )
    }

    // ------------------------------------------------------------ the notice
    @Test
    fun `a changed address is reported as the previous one`() {
        assertEquals(
            "https://old.trycloudflare.com",
            ReachabilitySection.rotatedPreviousUrl(
                "https://old.trycloudflare.com",
                "https://new.trycloudflare.com",
            ),
        )
    }

    @Test
    fun `an unchanged address is not a rotation`() {
        assertEquals(
            "",
            ReachabilitySection.rotatedPreviousUrl(
                "https://same.trycloudflare.com",
                "https://same.trycloudflare.com",
            ),
        )
    }

    @Test
    fun `a blank previous address is not a rotation`() {
        // `previousUrl` is only populated when the gateway saw a change, so a
        // blank one means the field was never set - claiming a rotation from
        // it would name an address that never existed.
        assertEquals("", ReachabilitySection.rotatedPreviousUrl("", "https://new.trycloudflare.com"))
    }

    @Test
    fun `a blank current address is not a rotation`() {
        // The tunnel is down. A previous address on a stopped tunnel is a
        // stale one from an earlier session, and pointing the operator at it
        // would have them fix a client that is already gone.
        assertEquals("", ReachabilitySection.rotatedPreviousUrl("https://old.trycloudflare.com", ""))
    }
}
