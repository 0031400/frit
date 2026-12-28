package top.withme.frit.core

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

/**
 * 本地配置持久化（filesDir/client.json）。
 * 服务端 id 与隧道 id 均仅在内存运行期生成，不写入 JSON。
 */
class FritStorage(context: Context) {
    private val file = File(context.filesDir, "client.json")

    fun load(): AppConfig {
        if (!file.exists()) return AppConfig()
        return runCatching {
            val root = JSONObject(file.readText(Charsets.UTF_8))
            val servers = if (root.has("servers")) {
                parseServersArray(root.optJSONArray("servers") ?: JSONArray())
            } else {
                // 兼容旧版单服务端配置自动迁移
                val server = root.optString("server", "").trim()
                val psk = root.optString("psk", "")
                val tunnels = parseTunnelsArray(root.optJSONArray("tunnels") ?: JSONArray())
                if (server.isNotBlank()) {
                    listOf(
                        ServerConfig(
                            id = newServerId(),
                            server = server,
                            psk = psk,
                            enabled = true,
                            tunnels = tunnels,
                        )
                    )
                } else {
                    emptyList()
                }
            }
            AppConfig(servers = servers)
        }.getOrDefault(AppConfig())
    }

    fun save(config: AppConfig) {
        val root = JSONObject()
        val serversArr = JSONArray()
        for (srv in config.servers) {
            serversArr.put(
                JSONObject().apply {
                    put("server", srv.server)
                    put("psk", srv.psk)
                    put("enabled", srv.enabled)
                    val tunnelsArr = JSONArray()
                    for (t in srv.tunnels) {
                        tunnelsArr.put(
                            JSONObject().apply {
                                put("localIP", t.localIP)
                                put("localPort", t.localPort)
                                put("remoteIP", t.remoteIP)
                                put("remotePort", t.remotePort)
                                put("enabled", t.enabled)
                            }
                        )
                    }
                    put("tunnels", tunnelsArr)
                }
            )
        }
        root.put("servers", serversArr)

        val tmp = File(file.parentFile, "${file.name}.tmp")
        tmp.writeText(root.toString(2) + "\n", Charsets.UTF_8)
        if (!tmp.renameTo(file)) {
            file.writeText(root.toString(2) + "\n", Charsets.UTF_8)
            tmp.delete()
        }
    }

    private fun parseServersArray(arr: JSONArray): List<ServerConfig> = buildList {
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            val server = obj.optString("server", "").trim()
            if (server.isBlank()) continue
            add(
                ServerConfig(
                    id = newServerId(),
                    server = server,
                    psk = obj.optString("psk", ""),
                    enabled = obj.optBoolean("enabled", true),
                    tunnels = parseTunnelsArray(obj.optJSONArray("tunnels") ?: JSONArray()),
                )
            )
        }
    }

    private fun parseTunnelsArray(arr: JSONArray): List<TunnelRule> = buildList {
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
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
}
