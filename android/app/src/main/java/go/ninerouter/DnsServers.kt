package go.ninerouter.app

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.NetworkCapabilities
import java.net.Inet4Address

/**
 * The nameservers of the active network, as a comma-separated host:port list.
 *
 * The gateway is cross-compiled with CGO disabled, so its Go runtime has no
 * /etc/resolv.conf to read on Android and falls back to [::1]:53, where
 * nothing listens. Every outbound call then fails with "connection refused" —
 * a catalog sync, a provider request, a tunnel enable — and each one reports
 * itself as an unreachable upstream rather than as a missing nameserver.
 *
 * The app can ask the framework for the real servers; the gateway cannot. So
 * the app reads them and passes them in DNS_SERVERS, which the gateway's
 * internal/netx package installs as the process resolver.
 *
 * Returns an empty string when there is no active network or the framework
 * reports no servers, which leaves the gateway on its stdlib default rather
 * than pointing it at a bogus address.
 */
fun activeDnsServers(context: Context): String {
    val cm = context.getSystemService(ConnectivityManager::class.java) ?: return ""
    val network = cm.activeNetwork ?: return ""
    val caps = cm.getNetworkCapabilities(network) ?: return ""
    // A VPN or a restricted network may be the active one without offering
    // internet access; its DNS is either private or absent, and pointing the
    // gateway at it would break the public providers instead of fixing them.
    if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)) return ""
    val links: LinkProperties = cm.getLinkProperties(network) ?: return ""
    val servers = links.dnsServers
        .filterIsInstance<Inet4Address>()
        .map { it.hostAddress }
        .filter { !it.isNullOrBlank() }
        .map { "$it:53" }
    return servers.joinToString(",")
}
