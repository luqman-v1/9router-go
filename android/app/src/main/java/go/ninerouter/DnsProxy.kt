package go.ninerouter.app

import java.io.IOException
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.SocketTimeoutException

/**
 * A DNS forwarder, so a Go binary can look up a name on Android.
 *
 * Go's resolver reads `/etc/resolv.conf`. Android has no such file, and `/etc`
 * is read-only even to a rooted shell's app sandbox, so every lookup in a Go
 * process falls through to `[::1]:53` — localhost, where nothing listens — and
 * fails with `connection refused`. That is exactly what `cloudflared` does
 * before it can join a tunnel, which is why a tunnel on this device starts,
 * registers, and then dies on the SRV lookup `region1.v2.argotunnel.com`.
 *
 * The fix is not to make Go read the right file. It is to give Go a nameserver
 * that *works*, on an address Go can reach: `127.0.0.1`, where this forwarder
 * listens, forwarding to the real nameservers the framework reports. The
 * binary is then given `--dns-resolver-addrs 127.0.0.1:<port>` and every
 * lookup goes through here instead of to a dead localhost:53.
 *
 * This is the same work the gateway itself gets through `DNS_SERVERS`, except
 * that `cloudflared` is not this repo's binary and reads no such variable.
 */
class DnsProxy(private val upstreams: List<InetAddress>) {

    private var socket: DatagramSocket? = null

    /**
     * The port to hand to the consumer, and 0 until [start] has bound one.
     *
     * Zero would be "any free port", which is the same thing `bind(null)` asks
     * for — a fixed default risks colliding with whatever else this app runs,
     * and a collision is a silent failure because the consumer just times out.
     */
    var port: Int = 0
        private set

    /**
     * Starts listening. Idempotent.
     *
     * `ReuseAddress` before the bind, so an operator who restarts the tunnel
     * does not wait out a `TIME_WAIT` on the port this forwarder just held.
     */
    fun start(): Result<Int> = runCatching {
        if (socket != null) return@runCatching port
        val server = DatagramSocket(null)
        server.reuseAddress = true
        server.bind(InetSocketAddress("127.0.0.1", PORT))
        socket = server
        port = server.localPort
        Thread({ serve(server) }, "dns-proxy").apply {
            isDaemon = true
            start()
        }
        AppLog.i("DnsProxy", "listening on 127.0.0.1:${server.localPort}")
        port
    }

    fun stop() {
        runCatching { socket?.close() }
        socket = null
        port = 0
    }

    private fun serve(server: DatagramSocket) {
        val buffer = ByteArray(UDP_LIMIT)
        while (true) {
            // A closed socket throws out of receive, which is the signal to
            // stop rather than an error to survive: an exception thrown out of
            // here would kill the thread and leave the port held by nothing.
            val packet = DatagramPacket(buffer, buffer.size)
            try {
                server.receive(packet)
            } catch (_: IOException) {
                AppLog.i("DnsProxy", "stopped")
                return
            }

            val query = ByteArray(packet.length)
            System.arraycopy(packet.data, 0, query, 0, packet.length)
            pool.execute { forward(server, query, packet.socketAddress) }
        }
    }

    private fun forward(client: DatagramSocket, query: ByteArray, replyTo: java.net.SocketAddress) {
        val response = resolve(query) ?: return
        val reply = DatagramPacket(response, response.size, replyTo)
        runCatching { client.send(reply) }
    }

    /**
     * Asks each upstream in turn, returning the first usable answer.
     *
     * Tried in order and not in parallel, because a parallel attempt would
     * open a socket per nameserver on every query and the cost of a lookup is
     * paid by a process that is already trying to connect. The first nameserver
     * is the one the framework prefers, and the rest are only reached when it
     * is unreachable — the case a phone on a captive network or a dead link
     * actually hits.
     */
    private fun resolve(query: ByteArray): ByteArray? {
        for (upstream in upstreams) {
            val answer = ask(upstream, query)
            if (answer != null) return answer
        }
        return null
    }

    private fun ask(upstream: InetAddress, query: ByteArray): ByteArray? {
        val socket = DatagramSocket().apply {
            soTimeout = UPSTREAM_TIMEOUT_MS
        }
        return try {
            socket.send(
                DatagramPacket(query, query.size, InetSocketAddress(upstream, DNS_PORT)),
            )
            val buffer = ByteArray(UDP_LIMIT)
            val packet = DatagramPacket(buffer, buffer.size)
            socket.receive(packet)
            ByteArray(packet.length).also {
                System.arraycopy(packet.data, 0, it, 0, packet.length)
            }
        } catch (_: SocketTimeoutException) {
            null
        } catch (_: IOException) {
            null
        } finally {
            socket.close()
        }
    }

    companion object {
        /** Well clear of 53, which the system owns, and of the panel's range. */
        const val PORT = 5353

        private const val DNS_PORT = 53

        /**
         * A query's answer is bounded by the query it answers, and the largest
         * a classic DNS datagram carries is 512. 1 KiB leaves room for the
         * EDNS0 padding a modern resolver sends, and nothing more: a buffer
         * that over-allocates is paid on every packet.
         */
        private const val UDP_LIMIT = 1024

        /**
         * Short, because this runs on a tunnel's critical path: cloudflared is
         * trying to connect, and a nameserver that has not answered in four
         * seconds is not going to answer through this phone.
         */
        private const val UPSTREAM_TIMEOUT_MS = 4_000

        private val pool = java.util.concurrent.Executors.newCachedThreadPool()
    }
}

/** The proxy the process owns, started when a tunnel needs a nameserver. */
object DnsProxies {

    private val proxy = java.util.concurrent.atomic.AtomicReference<DnsProxy?>(null)

    /**
     * Starts the forwarder if it is not already listening, and reports its port.
     *
     * The upstreams come from the framework — the nameservers of the network
     * that is *currently* active — rather than a hardcoded `8.8.8.8`. A phone
     * behind a carrier NAT, a VPN, or a network that resolves its own private
     * zones needs those nameservers, not Google's: pointing every query at
     * 8.8.8.8 would fix the public lookup and silently break a private one.
     */
    fun ensureRunning(context: android.content.Context): Int {
        proxy.get()?.let { return it.port }
        val addresses = activeDnsServers(context)
            .split(",")
            .filter { it.isNotBlank() }
            .mapNotNull { runCatching { InetAddress.getByName(it.substringBefore(':')) }.getOrNull() }
        if (addresses.isEmpty()) return 0

        val fresh = DnsProxy(addresses)
        val result = fresh.start()
        if (result.isSuccess) proxy.set(fresh)
        return result.getOrDefault(0)
    }

    fun port(): Int = proxy.get()?.port ?: 0

    fun stopAll() {
        proxy.getAndSet(null)?.stop()
    }
}

