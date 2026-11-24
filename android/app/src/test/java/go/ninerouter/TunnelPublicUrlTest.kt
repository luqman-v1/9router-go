package go.ninerouter.app

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * The public address is the mapping service's host with `r<shortId>` as a
 * subdomain — not two strings glued together.
 *
 * This pins a defect that shipped: `publicUrlFor` concatenated the shortId
 * with the full origin, producing `https://rajajahttps://abc-tunnel.us/`. The
 * scheme sits inside the hostname, so nothing resolves; and because the value
 * was never compared against the shape the Go gateway serves, every test passed
 * while the address handed to a buyer was dead.
 *
 * The Go side has the same contract (`internal/tunnel.publicURL`), so these
 * expectations are its output verbatim.
 */
class TunnelPublicUrlTest {

    @Test
    fun `a public address puts the id in front of the mapping service host`() {
        assertEquals(
            "https://rajaja.abc-tunnel.us",
            TunnelModel.publicUrlFor("ajaja"),
        )
    }

    @Test
    fun `the id carries the r prefix the worker routes on`() {
        // The worker answers r<id>.abc-tunnel.us and 404s <id>.abc-tunnel.us,
        // so a missing prefix is a dead address, not a cosmetic difference.
        assertEquals(
            "https://rabc123.abc-tunnel.us",
            TunnelModel.publicUrlFor("abc123"),
        )
    }

    @Test
    fun `no id means no address`() {
        assertEquals("", TunnelModel.publicUrlFor(""))
    }

    @Test
    fun `the host is never the origin with its scheme inside`() {
        // The exact shipped value: scheme duplicated into the hostname.
        val url = TunnelModel.publicUrlFor("ajaja")
        assertEquals("a public URL carries one scheme", 1, Regex("://").findAll(url).count())
        assertEquals("no scheme appears inside the host", false, url.substring(8).contains("://"))
    }

    @Test
    fun `a bare host is accepted without a scheme`() {
        assertEquals("abc-tunnel.us", TunnelModel.workerHost("abc-tunnel.us"))
    }

    @Test
    fun `a host with a scheme and a trailing slash reduces to the bare host`() {
        assertEquals("abc-tunnel.us", TunnelModel.workerHost("https://abc-tunnel.us/"))
    }

    @Test
    fun `a host with a path reduces to the bare host`() {
        assertEquals(
            "tunnel.example.com",
            TunnelModel.workerHost("https://tunnel.example.com/some/path"),
        )
    }

    @Test
    fun `a blank mapping service falls back to the upstream host`() {
        assertEquals("abc-tunnel.us", TunnelModel.workerHost("   "))
    }
}
