package top.withme.frit.core

import java.io.EOFException
import java.io.IOException
import java.net.Socket
import java.util.concurrent.CountDownLatch
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread

/**
 * 双向桥接本地明文 Socket 与加密 FritWire，支持 TCP 半关闭与流量统计。
 */
object FritRelay {
    private const val CHUNK_SIZE = 32 * 1024

    fun bridge(
        plain: Socket,
        framed: FritWire,
        onPlainToFramed: (Long) -> Unit,
        onFramedToPlain: (Long) -> Unit,
    ) {
        val closed = AtomicBoolean(false)
        fun closeBoth() {
            if (closed.compareAndSet(false, true)) {
                runCatching { plain.close() }
                runCatching { framed.close() }
            }
        }

        val latch = CountDownLatch(2)

        thread(name = "frit-p2f", isDaemon = true) {
            try {
                val input = plain.getInputStream()
                val buf = ByteArray(CHUNK_SIZE)
                while (true) {
                    val n = input.read(buf)
                    if (n < 0) {
                        // 正常 EOF，向对端发送空 DATA 帧传递半关闭
                        framed.writeData(ByteArray(0))
                        break
                    }
                    if (n > 0) {
                        framed.writeData(buf, n)
                        onPlainToFramed(n.toLong())
                    }
                }
            } catch (_: IOException) {
                closeBoth()
            } finally {
                latch.countDown()
            }
        }

        thread(name = "frit-f2p", isDaemon = true) {
            try {
                val output = plain.getOutputStream()
                while (true) {
                    val frame = try {
                        framed.readTyped()
                    } catch (_: EOFException) {
                        runCatching { plain.shutdownOutput() }
                        break
                    }
                    if (frame.type != FritWire.FRAME_DATA) {
                        throw IOException("unexpected frame type on data conn: ${frame.type}")
                    }
                    if (frame.payload.isEmpty()) {
                        runCatching { plain.shutdownOutput() }
                        break
                    }
                    output.write(frame.payload)
                    output.flush()
                    onFramedToPlain(frame.payload.size.toLong())
                }
            } catch (_: IOException) {
                closeBoth()
            } finally {
                latch.countDown()
            }
        }

        try {
            latch.await()
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        } finally {
            closeBoth()
        }
    }
}
