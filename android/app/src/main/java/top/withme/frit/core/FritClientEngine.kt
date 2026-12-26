package top.withme.frit.core

import android.content.Context
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.net.InetSocketAddress
import java.net.Socket
import java.util.Collections
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

/**
 * 全局单例客户端引擎，供 Compose UI 与前台 Service 共享，不使用任何 Web 服务。
 */
object FritClientEngine {
    private const val MIN_BACKOFF_MS = 2_000L
    private const val MAX_BACKOFF_MS = 30_000L
    private const val CONTROL_READ_TIMEOUT_MS = 90_000
    private const val CONNECT_TIMEOUT_MS = 10_000
    private const val LOCAL_CONNECT_TIMEOUT_MS = 3_000
    private const val RPC_TIMEOUT_MS = 8_000L

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val lock = Any()

    private var storage: FritStorage? = null
    private var serverAddr: String = "tcp://127.0.0.1:40000"
    private var psk: String = ""
    private val order = mutableListOf<String>()
    private val entries = mutableMapOf<String, TunnelEntry>()

    private var state: ClientState = ClientState.STOPPED
    private var sessionId: String = ""
    private var lastError: String = ""
    private var connectedAtMs: Long? = null
    private var runJob: Job? = null

    @Volatile
    private var activeControl: ActiveControl? = null

    private val trackedSockets = Collections.newSetFromMap(ConcurrentHashMap<Socket, Boolean>())
    private val totalActive = AtomicLong(0)
    private val totalTx = AtomicLong(0)
    private val totalRx = AtomicLong(0)

    private val _snapshot = MutableStateFlow(ClientSnapshot())
    val snapshot: StateFlow<ClientSnapshot> = _snapshot.asStateFlow()

    private class TunnelEntry(
        var rule: TunnelRule,
        var status: TunnelStatus,
        var error: String = "",
        val activeConns: AtomicLong = AtomicLong(0),
        val txBytes: AtomicLong = AtomicLong(0),
        val rxBytes: AtomicLong = AtomicLong(0),
    )

    private class ActiveControl(
        val sessionId: String,
        val wire: FritWire,
    ) {
        private val nextReqId = AtomicInteger(0)
        private val waiters = ConcurrentHashMap<Int, CompletableDeferred<JSONObject>>()

        suspend fun request(build: (Int) -> JSONObject): JSONObject? {
            val reqId = nextReqId.incrementAndGet()
            val deferred = CompletableDeferred<JSONObject>()
            waiters[reqId] = deferred
            return try {
                wire.writeControl(build(reqId))
                withTimeoutOrNull(RPC_TIMEOUT_MS) { deferred.await() }
            } catch (_: IOException) {
                null
            } finally {
                waiters.remove(reqId)
            }
        }

        fun resolve(reqId: Int, msg: JSONObject) {
            waiters.remove(reqId)?.complete(msg)
        }
    }

    fun init(context: Context) {
        synchronized(lock) {
            if (storage != null) return
            val s = FritStorage(context.applicationContext)
            storage = s
            val cfg = s.load()
            serverAddr = cfg.server
            psk = cfg.psk
            order.clear()
            entries.clear()
            for (rule in cfg.tunnels) {
                order.add(rule.id)
                entries[rule.id] = TunnelEntry(
                    rule = rule,
                    status = if (rule.enabled) TunnelStatus.DISCONNECTED else TunnelStatus.DISABLED,
                )
            }
            emitLocked()
        }
    }

    fun isRunning(): Boolean = synchronized(lock) { runJob?.isActive == true }

    fun updateServerConfig(newServer: String, newPsk: String): Result<Unit> {
        val cleanServer = newServer.trim()
        val cleanPsk = newPsk.trim()
        runCatching { parseTcpServer(cleanServer) }.onFailure { return Result.failure(it) }
        if (cleanPsk.isEmpty()) {
            return Result.failure(IllegalArgumentException("PSK 不能为空"))
        }

        val wasRunning: Boolean
        synchronized(lock) {
            serverAddr = cleanServer
            psk = cleanPsk
            persistLocked()
            wasRunning = runJob?.isActive == true
            emitLocked()
        }
        if (wasRunning) {
            stop()
            start()
        }
        return Result.success(Unit)
    }

    fun start(): Result<Unit> {
        synchronized(lock) {
            runCatching { parseTcpServer(serverAddr) }.onFailure { return Result.failure(it) }
            if (psk.isBlank()) {
                return Result.failure(IllegalArgumentException("请先配置服务端 PSK"))
            }
            if (runJob?.isActive == true) return Result.success(Unit)
            state = ClientState.CONNECTING
            lastError = ""
            emitLocked()

            runJob = scope.launch { runLoop() }
        }
        return Result.success(Unit)
    }

    fun stop() {
        val jobToCancel: Job?
        synchronized(lock) {
            jobToCancel = runJob
            runJob = null
            activeControl = null
            state = ClientState.STOPPED
            sessionId = ""
            connectedAtMs = null
            lastError = ""
            for (e in entries.values) {
                if (e.rule.enabled) {
                    e.status = TunnelStatus.DISCONNECTED
                    e.error = ""
                }
            }
            emitLocked()
        }
        jobToCancel?.cancel()
        closeAllSockets()
    }

    fun addTunnel(localIP: String, localPort: Int, remoteIP: String, remotePort: Int): Result<Unit> {
        if (!isValidPort(localPort) || !isValidPort(remotePort)) {
            return Result.failure(IllegalArgumentException("端口必须在 1-65535 之间"))
        }
        val rule = TunnelRule(
            id = newTunnelId(),
            localIP = localIP.trim().ifBlank { "127.0.0.1" },
            localPort = localPort,
            remoteIP = remoteIP.trim().ifBlank { "0.0.0.0" },
            remotePort = remotePort,
            enabled = true,
        )
        val ctrl: ActiveControl?
        synchronized(lock) {
            if (entries.values.any {
                    it.rule.enabled && it.rule.remoteIP == rule.remoteIP && it.rule.remotePort == rule.remotePort
                }
            ) {
                return Result.failure(IllegalArgumentException("远端 ${rule.remoteIP}:${rule.remotePort} 已存在"))
            }
            ctrl = activeControl
            val initStatus = if (ctrl != null) TunnelStatus.PENDING else TunnelStatus.DISCONNECTED
            order.add(rule.id)
            entries[rule.id] = TunnelEntry(rule = rule, status = initStatus)
            persistLocked()
            emitLocked()
        }

        if (ctrl != null) {
            scope.launch { syncAddTunnel(ctrl, rule) }
        }
        return Result.success(Unit)
    }

    fun updateTunnel(
        id: String,
        localIP: String? = null,
        localPort: Int? = null,
        remoteIP: String? = null,
        remotePort: Int? = null,
        enabled: Boolean? = null,
    ): Result<Unit> {
        val oldRule: TunnelRule
        val newRule: TunnelRule
        val ctrl: ActiveControl?

        synchronized(lock) {
            val entry = entries[id] ?: return Result.failure(IllegalArgumentException("规则不存在"))
            oldRule = entry.rule
            val nextLocalIP = localIP?.trim()?.ifBlank { "127.0.0.1" } ?: oldRule.localIP
            val nextLocalPort = localPort ?: oldRule.localPort
            val nextRemoteIP = remoteIP?.trim()?.ifBlank { "0.0.0.0" } ?: oldRule.remoteIP
            val nextRemotePort = remotePort ?: oldRule.remotePort
            val nextEnabled = enabled ?: oldRule.enabled

            if (!isValidPort(nextLocalPort) || !isValidPort(nextRemotePort)) {
                return Result.failure(IllegalArgumentException("端口必须在 1-65535 之间"))
            }
            if (nextEnabled && entries.values.any {
                    it.rule.id != id && it.rule.enabled &&
                        it.rule.remoteIP == nextRemoteIP && it.rule.remotePort == nextRemotePort
                }
            ) {
                return Result.failure(IllegalArgumentException("远端 $nextRemoteIP:$nextRemotePort 已被其他规则占用"))
            }

            newRule = oldRule.copy(
                localIP = nextLocalIP,
                localPort = nextLocalPort,
                remoteIP = nextRemoteIP,
                remotePort = nextRemotePort,
                enabled = nextEnabled,
            )
            entry.rule = newRule
            ctrl = activeControl
            entry.status = when {
                !newRule.enabled -> TunnelStatus.DISABLED
                ctrl == null -> TunnelStatus.DISCONNECTED
                else -> TunnelStatus.PENDING
            }
            entry.error = ""
            persistLocked()
            emitLocked()
        }

        if (ctrl != null) {
            scope.launch {
                val remoteChanged = oldRule.remoteIP != newRule.remoteIP || oldRule.remotePort != newRule.remotePort
                if (oldRule.enabled && (!newRule.enabled || remoteChanged)) {
                    ctrl.request { reqId ->
                        JSONObject().apply {
                            put("type", "removeTunnelReq")
                            put("reqId", reqId)
                            put("id", id)
                        }
                    }
                }
                if (newRule.enabled && (!oldRule.enabled || remoteChanged)) {
                    syncAddTunnel(ctrl, newRule)
                } else if (newRule.enabled && oldRule.enabled && !remoteChanged) {
                    synchronized(lock) {
                        entries[id]?.let {
                            it.status = TunnelStatus.LISTENING
                            it.error = ""
                        }
                        emitLocked()
                    }
                }
            }
        }
        return Result.success(Unit)
    }

    fun removeTunnel(id: String) {
        val wasEnabled: Boolean
        val ctrl: ActiveControl?
        synchronized(lock) {
            val removed = entries.remove(id) ?: return
            order.remove(id)
            wasEnabled = removed.rule.enabled
            ctrl = activeControl
            persistLocked()
            emitLocked()
        }
        if (wasEnabled && ctrl != null) {
            scope.launch {
                ctrl.request { reqId ->
                    JSONObject().apply {
                        put("type", "removeTunnelReq")
                        put("reqId", reqId)
                        put("id", id)
                    }
                }
            }
        }
    }

    private suspend fun syncAddTunnel(ctrl: ActiveControl, rule: TunnelRule) {
        val res = ctrl.request { reqId ->
            JSONObject().apply {
                put("type", "addTunnelReq")
                put("reqId", reqId)
                put("tunnel", ruleToJson(rule))
            }
        }
        synchronized(lock) {
            val entry = entries[rule.id] ?: return
            if (res == null) {
                entry.status = TunnelStatus.ERROR
                entry.error = "服务端响应超时"
            } else if (res.optBoolean("ok", false)) {
                entry.status = TunnelStatus.LISTENING
                entry.error = ""
            } else {
                entry.status = TunnelStatus.ERROR
                entry.error = res.optString("error", "绑定失败")
            }
            emitLocked()
        }
    }

    private suspend fun runLoop() {
        var backoff = MIN_BACKOFF_MS
        while (scope.isActive && isRunning()) {
            val (curServer, curPsk) = synchronized(lock) { serverAddr to psk }
            var connectedOnce = false
            try {
                connectedOnce = runSession(curServer, curPsk)
            } catch (e: Exception) {
                if (!isRunning()) break
                synchronized(lock) {
                    state = if (e is AuthFailedException) ClientState.AUTH_FAILED else ClientState.RECONNECTING
                    lastError = e.message ?: e.javaClass.simpleName
                    sessionId = ""
                    connectedAtMs = null
                    activeControl = null
                    for (entry in entries.values) {
                        if (entry.rule.enabled) {
                            entry.status = TunnelStatus.DISCONNECTED
                            entry.error = ""
                        }
                    }
                    emitLocked()
                }
            }
            if (!isRunning()) break
            if (connectedOnce) backoff = MIN_BACKOFF_MS
            delay(backoff)
            backoff = (backoff * 2).coerceAtMost(MAX_BACKOFF_MS)
        }
    }

    private fun runSession(curServer: String, curPsk: String): Boolean {
        val (host, port) = parseTcpServer(curServer)
        val socket = dialSocket(host, port, CONNECT_TIMEOUT_MS)
        try {
            val wire = FritWire.handshakeClient(socket, curPsk, CONNECT_TIMEOUT_MS)

            val enabledRules = synchronized(lock) {
                order.mapNotNull { entries[it]?.rule }.filter { it.enabled }
            }
            val loginReq = JSONObject().apply {
                put("type", "loginReq")
                put("tunnels", JSONArray().apply {
                    for (r in enabledRules) put(ruleToJson(r))
                })
            }
            wire.writeControl(loginReq)

            wire.setReadTimeout(15_000)
            val loginRes = wire.readControl()
            if (loginRes.optString("type") != "loginRes" || !loginRes.optBoolean("ok", false)) {
                throw IOException(loginRes.optString("error", "登录被拒绝"))
            }

            val sid = loginRes.optString("sessionId")
            val ctrl = ActiveControl(sid, wire)
            val resultsArr = loginRes.optJSONArray("results") ?: JSONArray()

            synchronized(lock) {
                activeControl = ctrl
                state = ClientState.CONNECTED
                sessionId = sid
                lastError = ""
                connectedAtMs = System.currentTimeMillis()
                for (i in 0 until resultsArr.length()) {
                    val r = resultsArr.getJSONObject(i)
                    val tid = r.optString("id")
                    val entry = entries[tid] ?: continue
                    if (r.optBoolean("ok", false)) {
                        entry.status = TunnelStatus.LISTENING
                        entry.error = ""
                    } else {
                        entry.status = TunnelStatus.ERROR
                        entry.error = r.optString("error", "远端端口绑定失败")
                    }
                }
                emitLocked()
            }

            wire.setReadTimeout(CONTROL_READ_TIMEOUT_MS)
            while (isRunning()) {
                val msg = wire.readControl()
                when (msg.optString("type")) {
                    "ping" -> {
                        wire.writeControl(JSONObject().apply {
                            put("type", "pong")
                            put("id", msg.optInt("id"))
                        })
                    }
                    "connectReq" -> {
                        val tunnelId = msg.optString("tunnelId")
                        val taskId = msg.optInt("taskId")
                        scope.launch {
                            handleConnectReq(host, port, curPsk, sid, tunnelId, taskId)
                        }
                    }
                    "addTunnelRes", "removeTunnelRes" -> {
                        ctrl.resolve(msg.optInt("reqId"), msg)
                    }
                }
            }
            return true
        } finally {
            synchronized(lock) {
                activeControl = null
            }
            closeSocket(socket)
        }
    }

    private fun handleConnectReq(
        serverHost: String,
        serverPort: Int,
        curPsk: String,
        sid: String,
        tunnelId: String,
        taskId: Int,
    ) {
        val entry = synchronized(lock) { entries[tunnelId] } ?: return
        val rule = synchronized(lock) { entry.rule }
        if (!rule.enabled) return

        val dataSock = runCatching { dialSocket(serverHost, serverPort, 5_000) }.getOrNull() ?: return
        try {
            val dataWire = FritWire.handshakeClient(dataSock, curPsk, CONNECT_TIMEOUT_MS)
            val localSock = try {
                dialSocket(rule.localIP, rule.localPort, LOCAL_CONNECT_TIMEOUT_MS)
            } catch (e: IOException) {
                runCatching {
                    dataWire.writeControl(JSONObject().apply {
                        put("type", "connectRes")
                        put("ok", false)
                        put("sessionId", sid)
                        put("tunnelId", tunnelId)
                        put("taskId", taskId)
                        put("error", e.message ?: "local connect failed")
                    })
                }
                return
            }

            try {
                dataWire.writeControl(JSONObject().apply {
                    put("type", "connectRes")
                    put("ok", true)
                    put("sessionId", sid)
                    put("tunnelId", tunnelId)
                    put("taskId", taskId)
                })

                entry.activeConns.incrementAndGet()
                totalActive.incrementAndGet()
                emitSnapshot()

                FritRelay.bridge(
                    plain = localSock,
                    framed = dataWire,
                    onPlainToFramed = { n ->
                        entry.txBytes.addAndGet(n)
                        totalTx.addAndGet(n)
                    },
                    onFramedToPlain = { n ->
                        entry.rxBytes.addAndGet(n)
                        totalRx.addAndGet(n)
                    },
                )
            } finally {
                entry.activeConns.decrementAndGet()
                totalActive.decrementAndGet()
                closeSocket(localSock)
                emitSnapshot()
            }
        } catch (_: Exception) {
            // 忽略单条数据连接异常
        } finally {
            closeSocket(dataSock)
        }
    }

    private fun dialSocket(host: String, port: Int, timeoutMs: Int): Socket {
        val socket = Socket()
        socket.tcpNoDelay = true
        socket.keepAlive = true
        socket.connect(InetSocketAddress(host, port), timeoutMs)
        trackedSockets.add(socket)
        return socket
    }

    private fun closeSocket(socket: Socket) {
        trackedSockets.remove(socket)
        runCatching { socket.close() }
    }

    private fun closeAllSockets() {
        val copy = trackedSockets.toList()
        trackedSockets.clear()
        for (s in copy) {
            runCatching { s.close() }
        }
    }

    private fun ruleToJson(r: TunnelRule): JSONObject = JSONObject().apply {
        put("id", r.id)
        put("localIP", r.localIP)
        put("localPort", r.localPort)
        put("remoteIP", r.remoteIP)
        put("remotePort", r.remotePort)
        put("enabled", r.enabled)
    }

    private fun persistLocked() {
        val s = storage ?: return
        val rules = order.mapNotNull { entries[it]?.rule }
        s.save(AppConfig(server = serverAddr, psk = psk, tunnels = rules))
    }

    fun refreshTrafficSnapshot() {
        emitSnapshot()
    }

    private fun emitSnapshot() {
        synchronized(lock) { emitLocked() }
    }

    private fun emitLocked() {
        val list = order.mapNotNull { id ->
            val e = entries[id] ?: return@mapNotNull null
            TunnelSnapshot(
                rule = e.rule,
                status = e.status,
                error = e.error,
                activeConns = e.activeConns.get(),
                txBytes = e.txBytes.get(),
                rxBytes = e.rxBytes.get(),
            )
        }
        _snapshot.value = ClientSnapshot(
            state = state,
            serverAddr = serverAddr,
            psk = psk,
            sessionId = sessionId,
            lastError = lastError,
            connectedAtMs = connectedAtMs,
            activeConns = totalActive.get(),
            txBytes = totalTx.get(),
            rxBytes = totalRx.get(),
            tunnels = list,
        )
    }
}
