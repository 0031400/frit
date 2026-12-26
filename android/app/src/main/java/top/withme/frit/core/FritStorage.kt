package top.withme.frit.core

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

/**
 * 本地配置持久化（filesDir/client.json）。隧道 id 仅在内存运行期生成，不写入 JSON。
 */
class FritStorage(context: Context) {
    private val file = File(context.filesDir, "client.json")

    fun load(): AppConfig {
        if (!file.exists()) return AppConfig()
        return runCatching {
            val root = JSONObject(file.readText(Charsets.UTF_8))
            val server = root.optString("server", "tcp://127.0.0.1:40000")
            val psk = root.optString("psk", "")
            val arr = root.optJSONArray("tunnels") ?: JSONArray()
            val tunnels = buildList {
                for (i in 0 until arr.length()) {
                    val obj = arr.getJSONObject(i)
                    val lp = obj.optInt("localPort", 0)
                    val rp = obj.optInt("remotePort", 0)
                    if (!isValidPort(lp) || !isValidPort(rp)) continue
                    add(
                        TunnelRule(
                            id = newTunnelId(),
                            localIP = obj.optString("localIP", "127.0.0.1").ifBlank { "127.0.0.1" },
                            localPort = lp,
                            remoteIP = obj.optString("remoteIP", "0.0.0.0").ifBlank { "0.0.0.0" },
                            remotePort = rp,
                            enabled = obj.optBoolean("enabled", true),
                        )
                    )
                }
            }
            AppConfig(server = server, psk = psk, tunnels = tunnels)
        }.getOrDefault(AppConfig())
    }

    fun save(config: AppConfig) {
        val root = JSONObject()
        root.put("server", config.server)
        root.put("psk", config.psk)
        val arr = JSONArray()
        for (t in config.tunnels) {
            arr.put(
                JSONObject().apply {
                    put("localIP", t.localIP)
                    put("localPort", t.localPort)
                    put("remoteIP", t.remoteIP)
                    put("remotePort", t.remotePort)
                    put("enabled", t.enabled)
                }
            )
        }
        root.put("tunnels", arr)

        val tmp = File(file.parentFile, "${file.name}.tmp")
        tmp.writeText(root.toString(2) + "\n", Charsets.UTF_8)
        if (!tmp.renameTo(file)) {
            file.writeText(root.toString(2) + "\n", Charsets.UTF_8)
            tmp.delete()
        }
    }
}
