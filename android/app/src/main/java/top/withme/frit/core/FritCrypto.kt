package top.withme.frit.core

import java.io.DataInputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.nio.ByteBuffer
import java.security.MessageDigest
import java.security.SecureRandom
import javax.crypto.Cipher
import javax.crypto.Mac
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec

class AuthFailedException(message: String) : IOException(message)

/**
 * 100% 兼容 Go 服务端 internal/secure 的 1-RTT PSK HMAC 握手与 AES-256-GCM 加密会话。
 */
object FritCrypto {
    const val PROTOCOL_VERSION: Byte = 0x01
    private const val NONCE_SIZE = 32
    private const val TAG_SIZE = 32
    private const val HANDSHAKE_LEN = 1 + NONCE_SIZE + TAG_SIZE // 65 bytes
    private const val KEY_SIZE = 32
    private const val NONCE_PREFIX_SIZE = 4
    const val GCM_TAG_BYTES = 16

    private val random = SecureRandom()

    class DirectionCipher(key: ByteArray, private val prefix: ByteArray) {
        private val keySpec = SecretKeySpec(key, "AES")
        private var seq: Long = 0L

        private fun nextNonce(): ByteArray {
            if (seq == -1L) {
                throw IOException("frame counter overflow")
            }
            val nonce = ByteArray(12)
            System.arraycopy(prefix, 0, nonce, 0, NONCE_PREFIX_SIZE)
            val v = seq++
            nonce[4] = (v ushr 56).toByte()
            nonce[5] = (v ushr 48).toByte()
            nonce[6] = (v ushr 40).toByte()
            nonce[7] = (v ushr 32).toByte()
            nonce[8] = (v ushr 24).toByte()
            nonce[9] = (v ushr 16).toByte()
            nonce[10] = (v ushr 8).toByte()
            nonce[11] = v.toByte()
            return nonce
        }

        fun seal(plaintext: ByteArray): ByteArray {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.ENCRYPT_MODE, keySpec, GCMParameterSpec(GCM_TAG_BYTES * 8, nextNonce()))
            return cipher.doFinal(plaintext)
        }

        fun open(ciphertext: ByteArray): ByteArray {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.DECRYPT_MODE, keySpec, GCMParameterSpec(GCM_TAG_BYTES * 8, nextNonce()))
            return cipher.doFinal(ciphertext)
        }
    }

    data class Session(
        val read: DirectionCipher,
        val write: DirectionCipher,
    )

    fun handshakeClient(input: InputStream, output: OutputStream, psk: String): Session {
        val clientNonce = ByteArray(NONCE_SIZE)
        random.nextBytes(clientNonce)
        val clientTag = computeTag(psk, "frit-v2-c2s", clientNonce, null)

        val outBuf = ByteArray(HANDSHAKE_LEN)
        outBuf[0] = PROTOCOL_VERSION
        System.arraycopy(clientNonce, 0, outBuf, 1, NONCE_SIZE)
        System.arraycopy(clientTag, 0, outBuf, 1 + NONCE_SIZE, TAG_SIZE)
        output.write(outBuf)
        output.flush()

        val inBuf = ByteArray(HANDSHAKE_LEN)
        DataInputStream(input).readFully(inBuf)
        if (inBuf[0] != PROTOCOL_VERSION) {
            throw IOException("unsupported protocol version: ${inBuf[0]}")
        }
        val serverNonce = inBuf.copyOfRange(1, 1 + NONCE_SIZE)
        val serverTag = inBuf.copyOfRange(1 + NONCE_SIZE, HANDSHAKE_LEN)
        val expected = computeTag(psk, "frit-v2-s2c", clientNonce, serverNonce)
        if (!MessageDigest.isEqual(serverTag, expected)) {
            throw AuthFailedException("authentication failed (bad psk)")
        }

        return deriveSession(psk, clientNonce, serverNonce, isClient = true)
    }

    fun handshakeServer(input: InputStream, output: OutputStream, psk: String): Session {
        val inBuf = ByteArray(HANDSHAKE_LEN)
        DataInputStream(input).readFully(inBuf)
        if (inBuf[0] != PROTOCOL_VERSION) {
            throw IOException("unsupported protocol version: ${inBuf[0]}")
        }
        val clientNonce = inBuf.copyOfRange(1, 1 + NONCE_SIZE)
        val clientTag = inBuf.copyOfRange(1 + NONCE_SIZE, HANDSHAKE_LEN)
        val expected = computeTag(psk, "frit-v2-c2s", clientNonce, null)
        if (!MessageDigest.isEqual(clientTag, expected)) {
            throw AuthFailedException("authentication failed (bad psk)")
        }

        val serverNonce = ByteArray(NONCE_SIZE)
        random.nextBytes(serverNonce)
        val serverTag = computeTag(psk, "frit-v2-s2c", clientNonce, serverNonce)

        val outBuf = ByteArray(HANDSHAKE_LEN)
        outBuf[0] = PROTOCOL_VERSION
        System.arraycopy(serverNonce, 0, outBuf, 1, NONCE_SIZE)
        System.arraycopy(serverTag, 0, outBuf, 1 + NONCE_SIZE, TAG_SIZE)
        output.write(outBuf)
        output.flush()

        return deriveSession(psk, clientNonce, serverNonce, isClient = false)
    }

    private fun computeTag(psk: String, label: String, a: ByteArray, b: ByteArray?): ByteArray {
        val mac = Mac.getInstance("HmacSHA256")
        mac.init(SecretKeySpec(psk.toByteArray(Charsets.UTF_8), "HmacSHA256"))
        mac.update(label.toByteArray(Charsets.UTF_8))
        mac.update(a)
        if (b != null) mac.update(b)
        return mac.doFinal()
    }

    private fun deriveSession(
        psk: String,
        clientNonce: ByteArray,
        serverNonce: ByteArray,
        isClient: Boolean,
    ): Session {
        val salt = ByteArray(clientNonce.size + serverNonce.size)
        System.arraycopy(clientNonce, 0, salt, 0, clientNonce.size)
        System.arraycopy(serverNonce, 0, salt, clientNonce.size, serverNonce.size)

        val materialLen = 2 * (KEY_SIZE + NONCE_PREFIX_SIZE) // 72 bytes
        val mat = hkdfSha256(
            ikm = psk.toByteArray(Charsets.UTF_8),
            salt = salt,
            info = "frit-v2-session-keys".toByteArray(Charsets.UTF_8),
            length = materialLen,
        )

        val c2sKey = mat.copyOfRange(0, KEY_SIZE)
        val c2sPrefix = mat.copyOfRange(KEY_SIZE, KEY_SIZE + NONCE_PREFIX_SIZE)
        val s2cKey = mat.copyOfRange(KEY_SIZE + NONCE_PREFIX_SIZE, 2 * KEY_SIZE + NONCE_PREFIX_SIZE)
        val s2cPrefix = mat.copyOfRange(2 * KEY_SIZE + NONCE_PREFIX_SIZE, materialLen)

        val c2s = DirectionCipher(c2sKey, c2sPrefix)
        val s2c = DirectionCipher(s2cKey, s2cPrefix)
        return if (isClient) Session(read = s2c, write = c2s) else Session(read = c2s, write = s2c)
    }

    internal fun hkdfSha256(ikm: ByteArray, salt: ByteArray, info: ByteArray, length: Int): ByteArray {
        // Extract: PRK = HMAC-SHA256(salt, IKM)
        val extractMac = Mac.getInstance("HmacSHA256")
        extractMac.init(SecretKeySpec(salt, "HmacSHA256"))
        val prk = extractMac.doFinal(ikm)

        // Expand
        val out = ByteBuffer.allocate(length)
        var t = ByteArray(0)
        var counter = 1
        while (out.hasRemaining()) {
            val expandMac = Mac.getInstance("HmacSHA256")
            expandMac.init(SecretKeySpec(prk, "HmacSHA256"))
            expandMac.update(t)
            expandMac.update(info)
            expandMac.update(counter.toByte())
            t = expandMac.doFinal()
            val toCopy = minOf(t.size, out.remaining())
            out.put(t, 0, toCopy)
            counter++
        }
        return out.array()
    }
}
