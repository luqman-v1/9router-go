package go.ninerouter.app

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Covers the derivation of the gateway's CLI token.
 *
 * This is the credential every native screen authenticates with, so the one
 * thing that must never happen is a formula that agrees with itself and with
 * nobody else: a wrong salt, a different concatenation order or a missing
 * truncation each produce a token that is a perfectly good SHA-256 of the wrong
 * bytes, and the symptom is a 401 on every native screen while the WebView
 * dashboard beside it works - which reads as "the app is not logged in" rather
 * than "the app derived a different number".
 *
 * The expected values below are computed by the gateway's own Go code
 * (`internal/auth/clitoken.go`: `sha256(machineId + "9r-cli-auth" +
 * cliSecret).hex[:16]`), not by this implementation, so the test fails when the
 * two drift apart rather than when this file changes.
 */
class CliTokenTest {
    /**
     * Pins the full formula against a vector produced by the Go side.
     *
     * `machineId` and `cliSecret` are the exact strings the gateway writes into
     * those two files (lowercase hex), and the expected token is what
     * `sha256(machineId + salt + secret).hex[:16]` returns for them.
     */
    @Test
    fun `derives the gateway token from machine id and cli secret`() {
        val machineId = "0123456789abcdef"
        val cliSecret = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
        assertEquals(
            "9f0c1508f12f88f9",
            CliTokenDerive.tokenFrom(machineId, cliSecret),
        )
    }

    /**
     * A second vector, so the first cannot pass by collision.
     *
     * Also the case that matters for the real files: both inputs are 16 and 32
     * bytes of hex respectively, which is what [GatewayService.ensureTokenFiles]
     * writes, so the length the gateway derives from is the length pinned here.
     */
    @Test
    fun `derives a different token for different inputs`() {
        val machineId = "a1b2c3d4e5f60718"
        val cliSecret = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
        assertEquals(
            "22a04292dc68c9da",
            CliTokenDerive.tokenFrom(machineId, cliSecret),
        )
        assertNotEquals(
            CliTokenDerive.tokenFrom("a1b2c3d4e5f60718", cliSecret),
            CliTokenDerive.tokenFrom("0000000000000000", cliSecret),
        )
    }

    /** 16 characters, not 64: the gateway truncates before comparing. */
    @Test
    fun `truncates to the length the gateway compares`() {
        val token = CliTokenDerive.tokenFrom("0123456789abcdef", "ff")
        assertEquals(16, token.length)
    }

    /**
     * Missing files must produce no credential, not a wrong one.
     *
     * The gateway has not finished booting when this happens: it generates
     * `machine-id` and `auth/cli-secret` on first use, so a call made in that
     * window sees one or both absent. Deriving anyway - hashing a half-empty
     * string - would send a token that can never match, and the screen would
     * report "unauthorized" about a gateway that is merely still starting.
     */
    @Test
    fun `returns empty when either file is missing`() {
        assertEquals("", CliTokenDerive.tokenFrom("", "ff"))
        assertEquals("", CliTokenDerive.tokenFrom("ff", ""))
        assertEquals("", CliTokenDerive.tokenFrom("", ""))
    }

    /** Hex output, because the gateway compares hex characters. */
    @Test
    fun `produces lowercase hex`() {
        val token = CliTokenDerive.tokenFrom("0123456789abcdef", "ff")
        assertTrue("token was $token", token.all { it in '0'..'9' || it in 'a'..'f' })
    }
}
