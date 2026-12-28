package top.withme.frit.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.IBinder
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch
import top.withme.frit.MainActivity
import top.withme.frit.core.ClientSnapshot
import top.withme.frit.core.FritClientEngine
import top.withme.frit.core.TunnelStatus

class FritForegroundService : Service() {
    companion object {
        private const val CHANNEL_ID = "frit_tunnel_channel"
        private const val NOTIFICATION_ID = 1001
        private const val ACTION_START = "top.withme.frit.ACTION_START"
        private const val ACTION_STOP = "top.withme.frit.ACTION_STOP"

        fun start(context: Context) {
            val intent = Intent(context, FritForegroundService::class.java).setAction(ACTION_START)
            ContextCompat.startForegroundService(context, intent)
        }

        fun stop(context: Context) {
            val intent = Intent(context, FritForegroundService::class.java).setAction(ACTION_STOP)
            context.startService(intent)
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var observing = false

    override fun onCreate() {
        super.onCreate()
        FritClientEngine.init(this)
        ensureChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                FritClientEngine.stop()
                stopForeground(STOP_FOREGROUND_REMOVE)
                stopSelf()
                return START_NOT_STICKY
            }
            else -> {
                startForeground(NOTIFICATION_ID, buildNotification(FritClientEngine.snapshot.value))
                FritClientEngine.start()
                if (!observing) {
                    observing = true
                    scope.launch {
                        FritClientEngine.snapshot.collectLatest { snap ->
                            if (!snap.running) {
                                stopForeground(STOP_FOREGROUND_REMOVE)
                                stopSelf()
                            } else {
                                val nm = getSystemService(NotificationManager::class.java)
                                nm.notify(NOTIFICATION_ID, buildNotification(snap))
                            }
                        }
                    }
                }
                return START_STICKY
            }
        }
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null

    private fun ensureChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(
                CHANNEL_ID,
                "frit 转发服务",
                NotificationManager.IMPORTANCE_LOW,
            ).apply {
                description = "保持 frit TCP 转发隧道在后台运行"
            }
            getSystemService(NotificationManager::class.java).createNotificationChannel(channel)
        }
    }

    private fun buildNotification(snap: ClientSnapshot): Notification {
        val openIntent = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val stopIntent = PendingIntent.getService(
            this,
            1,
            Intent(this, FritForegroundService::class.java).setAction(ACTION_STOP),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val totalTunnels = snap.servers.sumOf { it.tunnels.size }
        val listening = snap.servers.sumOf { srv -> srv.tunnels.count { it.status == TunnelStatus.LISTENING } }
        val text = "已连 ${snap.connectedServers}/${snap.totalServers} 服务端 · 监听 $listening/$totalTunnels · 活跃连接 ${snap.activeConns}"

        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_upload_done)
            .setContentTitle("frit 隧道运行中")
            .setContentText(text)
            .setOngoing(true)
            .setContentIntent(openIntent)
            .addAction(0, "停止", stopIntent)
            .build()
    }
}
