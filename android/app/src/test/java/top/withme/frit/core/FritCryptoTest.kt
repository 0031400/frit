package top.withme.frit.core

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertThrows
import org.junit.Test
import java.io.PipedInputStream
import java.io.PipedOutputStream
import kotlin.concurrent.thread

class FritCryptoTest {
    @Test
    fun handshakeAndAesGcmRoundTrip() {
        val c2sOut = PipedOutputStream()
        val c2sIn = PipedInputStream(c2sOut)
        val s2cOut = PipedOutputStream()
        val s2cIn = PipedInputStream(s2cOut)

        lateinit var serverSess: FritCrypto.Session
        val t = thread {
            serverSess = FritCrypto.handshakeServer(c2sIn, s2cOut, "shared-secret")
        }
        val clientSess = FritCrypto.handshakeClient(s2cIn, c2sOut, "shared-secret")
        t.join()

        val msg = "hello from android".toByteArray()
        val ct = clientSess.write.seal(msg)
        val pt = serverSess.read.open(ct)
        assertArrayEquals(msg, pt)

        // 重放必须失败
        assertThrows(Exception::class.java) {
            serverSess.read.open(ct)
        }
    }

    @Test
    fun wrongPskFailsAuth() {
        val c2sOut = PipedOutputStream()
        val c2sIn = PipedInputStream(c2sOut)
        val s2cOut = PipedOutputStream()
        val s2cIn = PipedInputStream(s2cOut)

        var serverErr: Throwable? = null
        val t = thread {
            try {
                FritCrypto.handshakeServer(c2sIn, s2cOut, "correct-psk")
            } catch (e: Throwable) {
                serverErr = e
                runCatching { s2cOut.close() }
            }
        }
        assertThrows(Exception::class.java) {
            FritCrypto.handshakeClient(s2cIn, c2sOut, "wrong-psk")
        }
        t.join()
        assert(serverErr is AuthFailedException)
    }
}
