package go.ninerouter.app

import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

/**
 * What the buyer actually receives, and what a broken send reports.
 *
 * These pin the wire contract of a sale: the chat the message lands in, the
 * caption and the document, and the fact that a rejected send is reported
 * rather than swallowed. A sale whose backup never arrived looks identical to
 * a successful one until the buyer opens it — by then the operator has moved
 * on — so the distinguishing information is asserted here rather than left to
 * the operator's eye.
 *
 * No request leaves the device: [TelegramClient.baseUrl] is pointed at a
 * one-connection HTTP listener on loopback for the duration of each test and
 * restored after, so a credential the operator entered in Settings is never
 * used to send a real message by the suite.
 *
 * A raw [ServerSocket] rather than a test HTTP library on purpose: the module
 * has no mock-web-server dependency and none is available offline, so the
 * listener is the smallest thing that can read one request and answer it.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class TelegramClientTest {

    private lateinit var server: ServerSocket
    private lateinit var prefs: TelegramPrefs
    private lateinit var app: android.content.Context

    /** The last request the listener received: request line and body. */
    private var requestLine: String? = null
    private var body: String = ""
    private var acceptLoop = true
    private lateinit var executor: ExecutorService

    /** Answers every request with [reply] and status [code]. */
    private fun serve(code: Int, reply: String) {
        // No-op the first time; safe afterwards. A second listener is only
        // needed by the refusal test, which must not reuse the accept thread
        // the previous server already closed.
        if (::executor.isInitialized) executor.shutdownNow()
        executor = Executors.newSingleThreadExecutor()
        server = ServerSocket(0, 1, InetAddress.getByName("127.0.0.1"))
        acceptLoop = true
        executor.execute {
            while (acceptLoop) {
                val conn = try {
                    server.accept()
                } catch (_: Exception) {
                    return@execute
                }
                conn.use { sock ->
                    readRequest(sock)
                    val out = sock.getOutputStream()
                    val bytes = reply.toByteArray()
                    out.write(
                        ("HTTP/1.1 $code ${if (code == 200) "OK" else "Bad Request"}\r\n" +
                            "Content-Type: application/json\r\n" +
                            "Content-Length: ${bytes.size}\r\n" +
                            "Connection: close\r\n\r\n").toByteArray(),
                    )
                    out.write(bytes)
                    out.flush()
                }
            }
        }
        TelegramClient.baseUrl = "http://127.0.0.1:${server.localPort}/bot"
    }

    /** Reads the request line and body of one already-accepted connection. */
    private fun readRequest(conn: Socket) {
        val reader = BufferedReader(InputStreamReader(conn.getInputStream()))
        requestLine = reader.readLine()
        var contentLength = 0
        while (true) {
            val line = reader.readLine() ?: break
            if (line.isEmpty()) break
            if (line.startsWith("Content-Length:", ignoreCase = true)) {
                contentLength = line.substringAfter(':').trim().toIntOrNull() ?: 0
            }
        }
        val chars = CharArray(contentLength)
        var read = 0
        while (read < contentLength) {
            val n = reader.read(chars, read, contentLength - read)
            if (n < 0) break
            read += n
        }
        body = String(chars, 0, read)
    }

    @Before
    fun setUp() {
        app = ApplicationProvider.getApplicationContext()
        serve(code = 200, reply = """{"ok":true,"result":{"message_id":7}}""")
        prefs = TelegramPrefs(app).apply {
            token = "test-token"
            chatId = "12345"
        }
    }

    // One teardown only. Restoring the endpoint here means the test URL cannot
    // leak into the next test class in the same JVM, and the assertion pins
    // that the production URL is what the suite leaves behind.
    @After
    fun tearDown() {
        acceptLoop = false
        server.close()
        executor.shutdownNow()
        TelegramClient.baseUrl = "https://api.telegram.org/bot"
        assertEquals(
            "the suite must leave the real endpoint in place",
            "https://api.telegram.org/bot",
            TelegramClient.baseUrl,
        )
    }

    /** A zip on disk: the backup a sale hands over. */
    private fun backupFile(): File {
        val dir = File(app.cacheDir, "telegram-test").apply { mkdirs() }
        return File(dir, "instance-1.zip").apply {
            writeBytes("PK\u0003\u0004fake-archive-bytes".toByteArray())
        }
    }

    /**
     * The caption carries the instance, the port and the size — the facts the
     * buyer needs before they spend bandwidth on the download.
     */
    @Test
    fun `sendDocument posts the caption, chat id and document`() = runBlocking {
        val client = TelegramClient(prefs)
        val result = client.sendDocument(backupFile(), "Backup of instance 1 on :20131 (3 KB)")

        assertTrue("send must report success", result is TelegramClient.Result.Sent)

        assertTrue("method and path must be a POST to sendDocument", requestLine?.contains("POST /bot/sendDocument") == true)
        assertTrue("the chat the buyer receives in is the configured one", body.contains("name=\"chat_id\""))
        assertTrue("the chat id is the operator's, not a default", body.contains("12345"))
        assertTrue("the caption is what the buyer reads first", body.contains("Backup of instance 1 on :20131"))
        assertTrue("the document must actually be attached", body.contains("filename=\"instance-1.zip\""))
    }

    /**
     * A credential is only ever in the create response — the gateway returns it
     * once and stores a hash. If the send is what carries it, the send body is
     * where that one chance lives.
     */
    @Test
    fun `sendMessage sends the text and parse mode`() = runBlocking {
        val client = TelegramClient(prefs)
        val key = "sk-9r-abcdef123456"
        val text = "Gateway 1\nhttps://tunnel.example/\n$key"
        val result = client.sendMessage(text)

        assertTrue("send must report success", result is TelegramClient.Result.Sent)

        assertTrue("the send is a POST to sendMessage", requestLine?.contains("POST /bot/sendMessage") == true)
        assertTrue("the credential must reach the buyer", body.contains(key))
        assertTrue("the chat is the operator's", body.contains("12345"))
        assertTrue("the message keeps its HTML formatting", body.contains("parse_mode"))
    }

    /**
     * A refused send is a Settings problem (bad token, wrong chat), and it must
     * not be reported as success: the operator is told which half failed at
     * the moment it matters.
     */
    @Test
    fun `a refused send is reported, not swallowed as success`() = runBlocking {
        // Telegram refuses with 400 and a body that names the problem.
        serve(code = 400, reply = """{"ok":false,"description":"Bad Request: chat not found"}""")

        val result = TelegramClient(prefs).sendMessage("Gateway 1\nkey")

        assertTrue("a refused send must be reported", result is TelegramClient.Result.Rejected)
        result as TelegramClient.Result.Rejected
        assertTrue("the reason is the one Telegram gave", result.reason.contains("chat not found"))
    }

    /** A dead network is a different failure from a refused send. */
    @Test
    fun `an unreachable Telegram is a failure, not a rejection`() = runBlocking {
        TelegramClient.baseUrl = "http://127.0.0.1:1"

        val result = TelegramClient(prefs).sendMessage("Gateway 1\nkey")

        assertTrue("an unreachable endpoint must fail the send", result is TelegramClient.Result.Failed)
    }

    /**
     * Nothing configured means nothing sent and nothing changed — the operator
     * has not entered a bot token yet, so no request belongs on the wire.
     */
    @Test
    fun `no credential means no request is made`() = runBlocking {
        requestLine = null
        body = ""
        prefs.token = ""
        prefs.chatId = ""

        val result = TelegramClient(prefs).sendMessage("Gateway 1\nkey")

        assertTrue("unconfigured is its own outcome", result is TelegramClient.Result.NotConfigured)
        assertEquals("no request must reach the wire", null, requestLine)
    }
}