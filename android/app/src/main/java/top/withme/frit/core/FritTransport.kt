package top.withme.frit.core

import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.Closeable
import java.io.DataInputStream
import java.io.EOFException
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.InetSocketAddress
import java.net.Socket
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.X509Certificate
import java.util.Base64
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SNIHostName
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

/**
 * 统一传输连接抽象，屏蔽 tcp://、tls://、ws://、wss:// 差异。
 */
interface TransportConn : Closeable {
    val inputStream: InputStream
    val outputStream: OutputStream
    var readTimeoutMs: Int
}

class TcpTransportConn(
    private val socket: Socket,
    private val onClose: (Socket) -> Unit,
) : TransportConn {
    override val inputStream: InputStream = socket.getInputStream()
    override val outputStream: OutputStream = socket.getOutputStream()
    override var readTimeoutMs: Int
        get() = socket.soTimeout
        set(value) {
            socket.soTimeout = value
        }

    override fun close() {
        onClose(socket)
    }
}

object FritTransport {
    private const val WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
    private const val WS_OP_CONT = 0x0
    private const val WS_OP_TEXT = 0x1
    private const val WS_OP_BINARY = 0x2
    private const val WS_OP_CLOSE = 0x8
    private const val WS_OP_PING = 0x9
    private const val WS_OP_PONG = 0xA
    private const val WS_MAX_FRAME_PAYLOAD = 256 * 1024
    private const val WS_WRITE_CHUNK = 64 * 1024

    private val random = SecureRandom()

    fun dial(
        endpoint: ServerEndpoint,
        tls: ClientTlsConfig,
        connectTimeoutMs: Int,
        trackSocket: (Socket) -> Unit,
        untrackClose: (Socket) -> Unit,
    ): TransportConn {
        val tcpSocket = Socket()
        tcpSocket.tcpNoDelay = true
        tcpSocket.keepAlive = true
        tcpSocket.connect(InetSocketAddress(endpoint.host, endpoint.port), connectTimeoutMs)
        trackSocket(tcpSocket)

        var activeSocket: Socket = tcpSocket
        try {
            val sniHost = tls.serverName.trim().ifBlank { endpoint.host }
            if (endpoint.needsTls) {
                val factory = buildSslSocketFactory(tls.insecure)
                val sslSocket = factory.createSocket(tcpSocket, sniHost, endpoint.port, true) as SSLSocket
                sslSocket.soTimeout = connectTimeoutMs
                runCatching {
                    val params = sslSocket.sslParameters
                    if (!isIpLiteral(sniHost)) {
                        params.serverNames = listOf(SNIHostName(sniHost))
                    }
                    sslSocket.sslParameters = params
                }
                sslSocket.startHandshake()
                if (!tls.insecure) {
                    val verifier = HttpsURLConnection.getDefaultHostnameVerifier()
                    if (!verifier.verify(sniHost, sslSocket.session)) {
                        throw IOException("TLS 主机名校验失败: $sniHost")
                    }
                }
                sslSocket.soTimeout = 0
                trackSocket(sslSocket)
                activeSocket = sslSocket
            }

            if (endpoint.isWs) {
                return performWsHandshake(activeSocket, endpoint, sniHost, connectTimeoutMs, untrackClose)
            }
            return TcpTransportConn(activeSocket, untrackClose)
        } catch (e: Exception) {
            untrackClose(activeSocket)
            if (activeSocket !== tcpSocket) untrackClose(tcpSocket)
            throw e
        }
    }

    private fun buildSslSocketFactory(insecure: Boolean): SSLSocketFactory {
        if (!insecure) {
            return SSLSocketFactory.getDefault() as SSLSocketFactory
        }
        val trustAll = arrayOf<TrustManager>(
            object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) = Unit
                override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) = Unit
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            }
        )
        val ctx = SSLContext.getInstance("TLS")
        ctx.init(null, trustAll, random)
        return ctx.socketFactory
    }

    private fun isIpLiteral(host: String): Boolean {
        if (host.contains(':')) return true
        return host.all { it.isDigit() || it == '.' }
    }

    private fun performWsHandshake(
        socket: Socket,
        endpoint: ServerEndpoint,
        sniHost: String,
        timeoutMs: Int,
        untrackClose: (Socket) -> Unit,
    ): TransportConn {
        val prevTimeout = socket.soTimeout
        socket.soTimeout = timeoutMs
        try {
            val keyBytes = ByteArray(16)
            random.nextBytes(keyBytes)
            val key = Base64.getEncoder().encodeToString(keyBytes)

            val hostPart = if (endpoint.needsTls && sniHost.isNotBlank()) sniHost else endpoint.host
            val defaultPort = if (endpoint.needsTls) 443 else 80
            val hostHeader = if (endpoint.port == defaultPort) {
                hostPart
            } else if (hostPart.contains(':')) {
                "[$hostPart]:${endpoint.port}"
            } else {
                "$hostPart:${endpoint.port}"
            }

            val req = buildString {
                append("GET ").append(endpoint.requestUri()).append(" HTTP/1.1\r\n")
                append("Host: ").append(hostHeader).append("\r\n")
                append("Upgrade: websocket\r\n")
                append("Connection: Upgrade\r\n")
                append("Sec-WebSocket-Key: ").append(key).append("\r\n")
                append("Sec-WebSocket-Version: 13\r\n\r\n")
            }
            val rawOut = socket.getOutputStream()
            rawOut.write(req.toByteArray(Charsets.UTF_8))
            rawOut.flush()

            val bufferedIn = BufferedInputStream(socket.getInputStream(), 32 * 1024)
            val statusLine = readAsciiLine(bufferedIn)
                ?: throw IOException("WebSocket 握手失败：连接已关闭")
            if (!statusLine.contains(" 101 ")) {
                throw IOException("WebSocket 升级被拒绝: $statusLine")
            }

            var acceptHeader = ""
            while (true) {
                val line = readAsciiLine(bufferedIn) ?: throw IOException("WebSocket 响应头不完整")
                if (line.isEmpty()) break
                val colon = line.indexOf(':')
                if (colon > 0) {
                    val name = line.substring(0, colon).trim()
                    if (name.equals("Sec-WebSocket-Accept", ignoreCase = true)) {
                        acceptHeader = line.substring(colon + 1).trim()
                    }
                }
            }

            val expected = computeWsAccept(key)
            if (acceptHeader != expected) {
                throw IOException("WebSocket 握手失败：Sec-WebSocket-Accept 不匹配")
            }

            return WsTransportConn(socket, bufferedIn, rawOut, untrackClose)
        } finally {
            runCatching { socket.soTimeout = prevTimeout }
        }
    }

    private fun readAsciiLine(input: InputStream): String? {
        val baos = ByteArrayOutputStream(128)
        while (true) {
            val b = input.read()
            if (b == -1) {
                return if (baos.size() == 0) null else baos.toString("UTF-8")
            }
            if (b == '\n'.code) {
                val bytes = baos.toByteArray()
                val len = if (bytes.isNotEmpty() && bytes.last() == '\r'.code.toByte()) bytes.size - 1 else bytes.size
                return String(bytes, 0, len, Charsets.UTF_8)
            }
            baos.write(b)
            if (baos.size() > 16 * 1024) {
                throw IOException("HTTP 响应头过长")
            }
        }
    }

    private fun computeWsAccept(key: String): String {
        val sha1 = MessageDigest.getInstance("SHA-1")
        val digest = sha1.digest((key + WS_GUID).toByteArray(Charsets.US_ASCII))
        return Base64.getEncoder().encodeToString(digest)
    }

    private class WsTransportConn(
        private val socket: Socket,
        rawIn: BufferedInputStream,
        private val rawOut: OutputStream,
        private val onClose: (Socket) -> Unit,
    ) : TransportConn {
        private val writeLock = Any()
        private val dataIn = DataInputStream(rawIn)

        override val inputStream: InputStream = object : InputStream() {
            private var curBuf: ByteArray = ByteArray(0)
            private var curPos: Int = 0
            private var eof: Boolean = false

            override fun read(): Int {
                val one = ByteArray(1)
                val n = read(one, 0, 1)
                return if (n <= 0) -1 else (one[0].toInt() and 0xFF)
            }

            override fun read(b: ByteArray, off: Int, len: Int): Int {
                if (len == 0) return 0
                if (eof) return -1
                while (curPos >= curBuf.size) {
                    val next = readNextDataPayload()
                    if (next == null) {
                        eof = true
                        return -1
                    }
                    curBuf = next
                    curPos = 0
                }
                val take = minOf(len, curBuf.size - curPos)
                System.arraycopy(curBuf, curPos, b, off, take)
                curPos += take
                return take
            }
        }

        override val outputStream: OutputStream = object : OutputStream() {
            override fun write(b: Int) {
                writeFrame(WS_OP_BINARY, byteArrayOf(b.toByte()), 0, 1)
            }

            override fun write(b: ByteArray, off: Int, len: Int) {
                var pos = off
                var remain = len
                while (remain > 0) {
                    val chunk = minOf(remain, WS_WRITE_CHUNK)
                    writeFrame(WS_OP_BINARY, b, pos, chunk)
                    pos += chunk
                    remain -= chunk
                }
            }

            override fun flush() {
                synchronized(writeLock) { rawOut.flush() }
            }
        }

        override var readTimeoutMs: Int
            get() = socket.soTimeout
            set(value) {
                socket.soTimeout = value
            }

        private fun readNextDataPayload(): ByteArray? {
            while (true) {
                val b0 = try {
                    dataIn.readUnsignedByte()
                } catch (_: EOFException) {
                    return null
                }
                val b1 = dataIn.readUnsignedByte()
                val opcode = b0 and 0x0F
                val masked = (b1 and 0x80) != 0
                var payloadLen = (b1 and 0x7F).toLong()
                when (payloadLen) {
                    126L -> payloadLen = dataIn.readUnsignedShort().toLong()
                    127L -> payloadLen = dataIn.readLong()
                }
                if (payloadLen < 0 || payloadLen > WS_MAX_FRAME_PAYLOAD) {
                    throw IOException("WebSocket 帧长度异常: $payloadLen")
                }
                val maskKey = if (masked) ByteArray(4).also { dataIn.readFully(it) } else null
                val payload = ByteArray(payloadLen.toInt())
                if (payload.isNotEmpty()) {
                    dataIn.readFully(payload)
                    if (maskKey != null) {
                        for (i in payload.indices) {
                            payload[i] = (payload[i].toInt() xor maskKey[i and 3].toInt()).toByte()
                        }
                    }
                }
                when (opcode) {
                    WS_OP_BINARY, WS_OP_CONT, WS_OP_TEXT -> return payload
                    WS_OP_PING -> runCatching { writeFrame(WS_OP_PONG, payload, 0, payload.size) }
                    WS_OP_PONG -> Unit
                    WS_OP_CLOSE -> {
                        runCatching { writeFrame(WS_OP_CLOSE, ByteArray(0), 0, 0) }
                        return null
                    }
                    else -> throw IOException("不支持的 WebSocket 帧类型: $opcode")
                }
            }
        }

        private fun writeFrame(opcode: Int, data: ByteArray, off: Int, len: Int) {
            synchronized(writeLock) {
                val hdr = ByteArray(14)
                hdr[0] = (0x80 or (opcode and 0x0F)).toByte()
                var pos = 2
                when {
                    len < 126 -> {
                        hdr[1] = (0x80 or len).toByte()
                    }
                    len <= 65535 -> {
                        hdr[1] = (0x80 or 126).toByte()
                        hdr[2] = (len ushr 8).toByte()
                        hdr[3] = len.toByte()
                        pos = 4
                    }
                    else -> {
                        hdr[1] = (0x80 or 127).toByte()
                        val l = len.toLong()
                        for (i in 0 until 8) {
                            hdr[2 + i] = (l ushr (56 - i * 8)).toByte()
                        }
                        pos = 10
                    }
                }
                val maskKey = ByteArray(4)
                random.nextBytes(maskKey)
                System.arraycopy(maskKey, 0, hdr, pos, 4)
                pos += 4

                val frame = ByteArray(pos + len)
                System.arraycopy(hdr, 0, frame, 0, pos)
                for (i in 0 until len) {
                    frame[pos + i] = (data[off + i].toInt() xor maskKey[i and 3].toInt()).toByte()
                }
                rawOut.write(frame)
                rawOut.flush()
            }
        }

        override fun close() {
            onClose(socket)
        }
    }
}
