package go.ninerouter.app
import org.junit.Assert.assertEquals
import org.junit.Test
import go.ninerouter.app.R
/**
 * The three-way decision behind the Tailscale card's note.
 *
 * The card says "off" for three different reasons, and each one has a
 * different next step: install the CLI on the host, log the node in, or
 * switch Funnel on in the admin console. A gateway on a phone is the reason
 * this matters — there is no `tailscale` on an Android PATH, so the host can
 * never start a funnel and the operator has to be told that instead of being
 * handed a button that cannot work.
 *
 * The function is pure, so these are assertions about the decision rather
 * than about a screen: no host, no network, no Robolectric.
 */
class ReachabilityTailscaleNoteTest {
    @Test
    fun `no CLI on the host is the one note that wins even over a live funnel`() {
        // A gateway reporting "running" with no binary is a state the operator
        // must still act on, and the note is the only place that says so.
        assertEquals(
            R.string.tunnel_ts_note_no_cli,
            ReachabilitySection.tailscaleNoteRes(
                installed = false,
                loggedIn = false,
                live = true,
            ),
        )
    }
    @Test
    fun `a live funnel shows no note`() {
        // Nothing is left to act on, and a note under a live address reads as
        // a warning about it.
        assertEquals(
            null,
            ReachabilitySection.tailscaleNoteRes(
                installed = true,
                loggedIn = true,
                live = true,
            ),
        )
    }
    @Test
    fun `a logged-in node that is not serving points at Funnel`() {
        assertEquals(
            R.string.tunnel_ts_note_logged_in,
            ReachabilitySection.tailscaleNoteRes(
                installed = true,
                loggedIn = true,
                live = false,
            ),
        )
    }
    @Test
    fun `an unlogged-in node offers the login link or a key`() {
        assertEquals(
            R.string.tunnel_ts_note_not_logged_in,
            ReachabilitySection.tailscaleNoteRes(
                installed = true,
                loggedIn = false,
                live = false,
            ),
        )
    }
}
