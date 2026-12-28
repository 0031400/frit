package top.withme.frit.core

import java.net.URI
import java.security.SecureRandom

enum class ClientState(val label: String) {
    STOPPED("已停止"),
    DISABLED("已停用"),
    CONNECTING("连接中"),
    CONNECTED("已连接"),
    RECONNECTING("重连中"),
    AUTH_FAILED("PSK 鉴权失败"),
}

enum class TunnelStatus(val label: String) {
    LISTENING("监听中"),
    ERROR("绑定失败"),
    DISABLED("已停用"),
    PENDING("同步中"),
    DISCONNECTED("等待连接"),
}

data class ClientTlsConfig(
    val serverName: String = "",
    val insecure: Boolean = false,
) {
    fun normalized(): ClientTlsConfig = ClientTlsConfig(
        serverName = serverName.trim(),
        insecure = insecure,
    )

    fun isZero(): Boolean = serverName.isBlank() && !insecure
}

data class ServerEndpoint(
    val scheme: String, // tcp | tls | ws | wss
    val host: String,
    val port: Int,
    val path: String = "",
    val query: String = "",
    val raw: String,
) {
    val needsTls: Boolean get() = scheme == "tls" || scheme == "wss"
    val isWs: Boolean get() = scheme == "ws" || scheme == "wss"

    fun requestUri(): String {
        val p = path.ifBlank { "/" }
        return if (query.isNotBlank()) "$p?$query" else p
    }
}

data class TunnelRule(
    val id: String = newTunnelId(), // 纯内存运行期生成，不持久化
    val localIP: String = "127.0.0.1",
    val localPort: Int,
    val remoteIP: String = "0.0.0.0",
    val remotePort: Int,
    val enabled: Boolean = true,
)

data class TunnelSnapshot(
    val rule: TunnelRule,
    val status: TunnelStatus,
    val error: String = "",
    val activeConns: Long = 0,
    val txBytes: Long = 0,
    val rxBytes: Long = 0,
)

data class ServerConfig(
    val id: String = newServerId(), // 纯内存运行期生成，不持久化
    val server: String = "tcp://127.0.0.1:40000",
    val psk: String = "",
    val tls: ClientTlsConfig = ClientTlsConfig(),
    val enabled: Boolean = true,
    val tunnels: List<TunnelRule> = emptyList(),
)

data class ServerSnapshot(
    val id: String,
    val serverAddr: String,
    val hasPsk: Boolean,
    val tls: ClientTlsConfig = ClientTlsConfig(),
    val enabled: Boolean,
    val state: ClientState = ClientState.STOPPED,
    val sessionId: String = "",
    val lastError: String = "",
    val connectedAtMs: Long? = null,
    val activeConns: Long = 0,
    val txBytes: Long = 0,
    val rxBytes: Long = 0,
    val tunnels: List<TunnelSnapshot> = emptyList(),
)

data class AppConfig(
    val servers: List<ServerConfig> = emptyList(),
)

data class ClientSnapshot(
    val running: Boolean = false,
    val connectedServers: Int = 0,
    val totalServers: Int = 0,
    val activeConns: Long = 0,
    val txBytes: Long = 0,
    val rxBytes: Long = 0,
    val servers: List<ServerSnapshot> = emptyList(),
)

private val secureRandom = SecureRandom()

fun newServerId(): String {
    val bytes = ByteArray(4)
    secureRandom.nextBytes(bytes)
    return "srv_" + bytes.joinToString("") { "%02x".format(it) }
}

fun newTunnelId(): String {
    val bytes = ByteArray(4)
    secureRandom.nextBytes(bytes)
    return "tun_" + bytes.joinToString("") { "%02x".format(it) }
}

fun isValidPort(port: Int): Boolean = port in 1..65535

fun parseServerEndpoint(raw: String): ServerEndpoint {
    val trimmed = raw.trim()
    val uri = runCatching { URI(trimmed) }.getOrElse {
        throw IllegalArgumentException("服务端地址格式无效")
    }
    val scheme = (uri.scheme ?: "").lowercase()
    require(scheme in setOf("tcp", "tls", "ws", "wss")) {
        "服务端地址必须以 tcp://、tls://、ws:// 或 wss:// 开头"
    }
    val host = (uri.host ?: "").removePrefix("[").removeSuffix("]")
    require(host.isNotBlank()) { "服务端地址缺少主机名" }

    val port = if (uri.port > 0) {
        require(isValidPort(uri.port)) { "端口必须在 1-65535 之间" }
        uri.port
    } else {
        when (scheme) {
            "ws" -> 80
            "tls", "wss" -> 443
            else -> throw IllegalArgumentException("tcp:// 地址必须指定端口")
        }
    }

    val reqPath = if (scheme == "ws" || scheme == "wss") {
        val p = uri.rawPath ?: ""
        when {
            p.isBlank() -> "/"
            p.startsWith("/") -> p
            else -> "/$p"
        }
    } else {
        ""
    }

    return ServerEndpoint(
        scheme = scheme,
        host = host,
        port = port,
        path = reqPath,
        query = uri.rawQuery ?: "",
        raw = trimmed,
    )
}

fun parseTcpServer(raw: String): Pair<String, Int> {
    val ep = parseServerEndpoint(raw)
    return ep.host to ep.port
}
