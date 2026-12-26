package top.withme.frit.core

import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.Closeable
import java.io.DataInputStream
import java.io.EOFException
import java.io.IOException
import java.io.OutputStream
import java.net.Socket

class FritWire(
    private val socket: Socket,
    private val session: FritCrypto.Session,
) : Closeable {
    companion object {
        const val FRAME_CTRL: Byte = 0x01
        const val FRAME_DATA: Byte = 0x02
        const val MAX_PAYLOAD_SIZE = 64 * 1024
        private const val MAX_CIPHER_LEN = 1 + MAX_PAYLOAD_SIZE + FritCrypto.GCM_TAG_BYTES

        fun handshakeClient(socket: Socket, psk: String, timeoutMs: Int = 10_000): FritWire {
            val prevTimeout = socket.soTimeout
            socket.soTimeout = timeoutMs
            try {
                val sess = FritCrypto.handshakeClient(socket.getInputStream(), socket.getOutputStream(), psk)
                return FritWire(socket, sess)
            } finally {
                runCatching { socket.soTimeout = prevTimeout }
            }
        }
    }

    private val input = DataInputStream(BufferedInputStream(socket.getInputStream(), 32 * 1024))
    private val output: OutputStream = socket.getOutputStream()
    private val writeLock = Any()

    data class Frame(val type: Byte, val payload: ByteArray)

    fun setReadTimeout(timeoutMs: Int) {
        socket.soTimeout = timeoutMs
    }

    fun readTyped(): Frame {
        val len = try {
            input.readInt()
        } catch (e: EOFException) {
            throw e
        }
        if (len < 1 + FritCrypto.GCM_TAG_BYTES || len > MAX_CIPHER_LEN) {
            throw IOException("invalid frame length: $len")
        }
        val cipher = ByteArray(len)
        input.readFully(cipher)
        val plain = session.read.open(cipher)
        if (plain.isEmpty()) {
            throw IOException("empty plaintext frame")
        }
        val type = plain[0]
        if (type != FRAME_CTRL && type != FRAME_DATA) {
            throw IOException("unknown frame type: $type")
        }
        val payload = if (plain.size == 1) ByteArray(0) else plain.copyOfRange(1, plain.size)
        return Frame(type, payload)
    }

    fun readControl(): JSONObject {
        val frame = readTyped()
        if (frame.type != FRAME_CTRL) {
            throw IOException("expected CTRL frame, got ${frame.type}")
        }
        return JSONObject(String(frame.payload, Charsets.UTF_8))
    }

    fun writeControl(json: JSONObject) {
        val payload = json.toString().toByteArray(Charsets.UTF_8)
        writeTyped(FRAME_CTRL, payload)
    }

    fun writeData(payload: ByteArray, length: Int = payload.size) {
        val slice = if (length == payload.size) payload else payload.copyOf(length)
        writeTyped(FRAME_DATA, slice)
    }

    private fun writeTyped(frameType: Byte, payload: ByteArray) {
        if (payload.size > MAX_PAYLOAD_SIZE) {
            throw IOException("payload too large: ${payload.size}")
        }
        synchronized(writeLock) {
            val plain = ByteArray(1 + payload.size)
            plain[0] = frameType
            if (payload.isNotEmpty()) {
                System.arraycopy(payload, 0, plain, 1, payload.size)
            }
            val sealed = session.write.seal(plain)
            val len = sealed.size
            val wire = ByteArray(4 + len)
            wire[0] = (len ushr 24).toByte()
            wire[1] = (len ushr 16).toByte()
            wire[2] = (len ushr 8).toByte()
            wire[3] = len.toByte()
            System.arraycopy(sealed, 0, wire, 4, len)
            output.write(wire)
            output.flush()
        }
    }

    override fun close() {
        runCatching { socket.close() }
    }
}
