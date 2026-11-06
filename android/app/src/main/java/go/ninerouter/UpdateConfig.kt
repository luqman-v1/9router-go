package go.ninerouter.app

import android.content.Context
import android.content.SharedPreferences

/**
 * Which build channel the operator is following, and how the app checks it.
 *
 * A channel is a *release tag prefix*, not a separate manifest. The Go side
 * already encodes the distinction in its version string — `1.9.15-exp.16` is an
 * experimental build, `1.9.14` is a stable one — and the upstream release feed
 * publishes both under the same repository. So switching channels is a filter
 * over that feed, and nothing else.
 *
 * This is deliberately not a second source of truth for versions. The Go
 * gateway still runs its own `updater.CheckUpdate` against
 * `version.json` + GitHub Releases; that one is the desktop path and it
 * self-replaces the binary, which an APK cannot do. This class exists because
 * an Android update is an APK install, not a file swap, and the two paths must
 * not pretend to be the same thing.
 */
class UpdateConfig(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("update_config", Context.MODE_PRIVATE)

    /**
     * The channel to follow. One of [CHANNEL_STABLE] or [CHANNEL_EXPERIMENTAL].
     *
     * Stored as a string rather than a boolean because a third channel added
     * later must not be silently coerced into one of the two existing ones.
     */
    var channel: String
        get() = prefs.getString(KEY_CHANNEL, CHANNEL_STABLE) ?: CHANNEL_STABLE
        set(value) = prefs.edit().putString(KEY_CHANNEL, value).apply()

    /**
     * Whether the app should look for updates on its own.
     *
     * Off by default. An automatic download on a metered connection is the
     * kind of thing an operator has to opt into, and the check itself costs
     * nothing to run on demand.
     */
    var autoCheck: Boolean
        get() = prefs.getBoolean(KEY_AUTO_CHECK, false)
        set(value) = prefs.edit().putBoolean(KEY_AUTO_CHECK, value).apply()

    /** The last version the operator dismissed, so it is not offered again. */
    var dismissedVersion: String
        get() = prefs.getString(KEY_DISMISSED, "") ?: ""
        set(value) = prefs.edit().putString(KEY_DISMISSED, value).apply()

    /**
     * True when [candidate] is a build this channel should offer.
     *
     * The rule is the upstream one: a version containing `-exp` is experimental,
     * everything else is stable. It is applied to the version string the release
     * feed reports, so a channel switch changes which releases are considered
     * rather than which manifest is read.
     */
    fun accepts(candidate: String): Boolean = accepts(channel, candidate)

    companion object {
        const val CHANNEL_STABLE = "stable"
        const val CHANNEL_EXPERIMENTAL = "experimental"

        private const val KEY_CHANNEL = "channel"
        private const val KEY_AUTO_CHECK = "auto_check"
        private const val KEY_DISMISSED = "dismissed_version"

        /**
         * The channel rule, as a pure function.
         *
         * Split out from [accepts] so it can be tested without a Context: the
         * rule is what decides whether an operator on the stable channel is ever
         * offered an experimental build, and that is not something to leave
         * unverified because the storage layer needed a device to run.
         */
        fun accepts(channel: String, candidate: String): Boolean = when (channel) {
            CHANNEL_EXPERIMENTAL -> true
            // An unknown channel falls back to the conservative answer. A typo
            // in the stored value must not silently start offering experimental
            // builds to someone who asked for stable.
            else -> !candidate.contains("-exp", ignoreCase = true)
        }
    }
}
