package top.withme.frit.core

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
    val enabled: Boolean = true,
    val tunnels: List<TunnelRule> = emptyList(),
)

data class ServerSnapshot(
    val id: String,
    val serverAddr: String,
    val hasPsk: Boolean,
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

fun parseTcpServer(raw: String): Pair<String, Int> {
    val trimmed = raw.trim()
    require(trimmed.startsWith("tcp://")) { "服务端地址必须以 tcp:// 开头" }
    val rest = trimmed.removePrefix("tcp://")
    val colonIdx = rest.lastIndexOf(':')
    require(colonIdx > 0 && colonIdx < rest.lastIndex) { "服务端地址格式应为 tcp://host:port" }
    val host = rest.substring(0, colonIdx).removePrefix("[").removeSuffix("]")
    val port = rest.substring(colonIdx + 1).toIntOrNull()
        ?: throw IllegalArgumentException("端口格式无效")
    require(host.isNotBlank() && isValidPort(port)) { "主机或端口无效" }
    return host to port
}
