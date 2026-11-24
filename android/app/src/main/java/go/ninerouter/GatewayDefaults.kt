/**
 * The values this app hands to a gateway it launches, in one place.
 *
 * The gateway has its own fallbacks for the same settings, and they are not the
 * values an operator wants: with no bcrypt hash stored and `INITIAL_PASSWORD`
 * unset, `verifyDashboardPassword` accepts upstream's well-known `123456` —
 * a published credential the dashboard refuses for remote access. Passing an
 * explicit value is what makes a fresh install's credential the operator's own,
 * so it lives here rather than as a literal repeated in every launcher.
 *
 * [GatewayLaunch] reads it for every launch and the reset-password flow reports
 * it back. One copy is what keeps those two from drifting into two different
 * "defaults".
 */
object GatewayDefaults {
    /** The password a gateway with no stored hash and no env value falls back to. */
    const val INITIAL_PASSWORD = "12345678"
}