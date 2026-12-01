package go.ninerouter.app

import android.content.Context
import android.content.SharedPreferences
/**
 * The dashboard credential the app keeps so it can sign in without being asked.
 *
 * The dashboard's session cookie is `httpOnly` (`internal/auth/session.go`), so
 * the app cannot read one the WebView already holds, and a native screen has no
 * way to present it. Signing in again from the app is the only route to a
 * session, and signing in again needs the password.
 *
 * So this stores the password the operator typed once, and [DashboardFragment] sends
 * it to `POST /api/auth/login` on every dashboard open. The credential is kept
 * in the app's own SharedPreferences, which is what the operator chose when
 * asked where it should live. It is readable by anything running as this app's
 * uid, and on a rooted device by root. It is not included in the device's cloud
 * backup: the manifest sets `allowBackup="false"`, so the credential does not
 * leave the phone that way. Both are accepted costs, not oversights — the
 * alternative was a Keystore-backed store, which is the option that was not
 * taken.
 *
 * What is *not* accepted is the app signing in with a stale password forever.
 * [remember] is only called after a successful login, so a password the gateway
 * has since rejected is not stored, and [clear] is called when the gateway says
 * a stored one is wrong. An auto-login that kept retrying a dead credential
 * would walk the gateway's lockout counter (five failures, then an escalating
 * ban) and lock the operator out of their own dashboard — the one outcome this
 * feature exists to avoid.
 */
class DashboardPasswordStore(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("dashboard_auth", Context.MODE_PRIVATE)
    /**
     * Whether the app should sign in on its own.
     *
     * On by default. The dashboard is served on loopback by a process this same
     * app starts, so the operator who installed the app is the operator who owns
     * the dashboard; making them type the password on every open is a prompt
     * they cannot dismiss with any other gesture.
     */
    var autoLogin: Boolean
        get() = prefs.getBoolean(KEY_AUTO_LOGIN, true)
        set(value) = prefs.edit().putBoolean(KEY_AUTO_LOGIN, value).apply()
    /**
     * The password to sign in with, or an empty string when none is stored.
     *
     * Empty is a meaningful state and not an error: the operator may have
     * turned auto-login off, cleared the password, or never set one. It is
     * distinct from [autoLogin], because the toggle can be on while there is
     * nothing to send yet.
     */
    var password: String
        get() = prefs.getString(KEY_PASSWORD, "") ?: ""
        set(value) = prefs.edit().putString(KEY_PASSWORD, value).apply()
    /**
     * Stores a credential that has just worked.
     *
     * Only a password the gateway accepted is written, so a wrong one typed by
     * hand never becomes the one auto-login uses.
     */
    fun remember(password: String) {
        prefs.edit().putString(KEY_PASSWORD, password).apply()
    }
    /** Forgets the credential, leaving the auto-login toggle as it was. */
    fun clear() {
        prefs.edit().remove(KEY_PASSWORD).apply()
    }
    /**
     * True when there is something to sign in with.
     *
     * A blank password is never sent: the gateway answers a login with an empty
     * password by rejecting it, which would spend one of the five attempts the
     * lockout counter allows.
     */
    fun hasCredential(): Boolean = autoLogin && password.isNotEmpty()
    private companion object {
        const val KEY_AUTO_LOGIN = "auto_login"
        const val KEY_PASSWORD = "password"
    }
}
