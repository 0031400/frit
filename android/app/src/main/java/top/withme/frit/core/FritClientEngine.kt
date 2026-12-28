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
 * 全局单例多服务端客户端引擎，供 Compose UI 与前台 Service 共享，不使用任何 Web 服务。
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
    private var running: Boolean = false
    private val serverOrder = mutableListOf<String>()
    private val workers = mutableMapOf<String, ServerWorker>()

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

    private class ServerWorker(
        val id: String,
        var serverAddr: String,
        var psk: String,
        var tls: ClientTlsConfig,
        var enabled: Boolean,
    ) {
        val tunnelOrder = mutableListOf<String>()
        val entries = mutableMapOf<String, TunnelEntry>()

        var state: ClientState = if (enabled) ClientState.STOPPED else ClientState.DISABLED
        var sessionId: String = ""
        var lastError: String = ""
        var connectedAtMs: Long? = null
        var runJob: Job? = null

        @Volatile
        var activeControl: ActiveControl? = null

        val trackedSockets: MutableSet<Socket> =
            Collections.newSetFromMap(ConcurrentHashMap<Socket, Boolean>())
        val activeConns = AtomicLong(0)
        val txBytes = AtomicLong(0)
        val rxBytes = AtomicLong(0)
    }

    fun init(context: Context) {
        synchronized(lock) {
            if (storage != null) return
            val s = FritStorage(context.applicationContext)
            storage = s
            val cfg = s.load()
            serverOrder.clear()
            workers.clear()
            for (srv in cfg.servers) {
                val w = ServerWorker(
                    id = srv.id,
                    serverAddr = srv.server,
                    psk = srv.psk,
                    tls = srv.tls.normalized(),
                    enabled = srv.enabled,
                )
                for (rule in srv.tunnels) {
                    w.tunnelOrder.add(rule.id)
                    w.entries[rule.id] = TunnelEntry(
                        rule = rule,
                        status = if (rule.enabled) TunnelStatus.DISCONNECTED else TunnelStatus.DISABLED,
                    )
                }
                serverOrder.add(w.id)
                workers[w.id] = w
            }
            emitLocked()
        }
    }

    fun isRunning(): Boolean = synchronized(lock) { running }

    fun start(): Result<Unit> {
        synchronized(lock) {
            if (workers.isEmpty()) {
                return Result.failure(IllegalArgumentException("请先添加至少一个服务端"))
            }
            val enabledWorkers = serverOrder.mapNotNull { workers[it] }.filter { it.enabled }
            if (enabledWorkers.isEmpty()) {
                return Result.failure(IllegalArgumentException("请至少启用一个服务端"))
            }
            for (w in enabledWorkers) {
                runCatching { parseServerEndpoint(w.serverAddr) }.onFailure {
                    return Result.failure(IllegalArgumentException("${w.serverAddr}: ${it.message}"))
                }
                if (w.psk.isBlank()) {
                    return Result.failure(IllegalArgumentException("${w.serverAddr}: 请先配置 PSK"))
                }
            }
            if (running) return Result.success(Unit)
            running = true
            for (w in enabledWorkers) {
                startWorkerLocked(w)
            }
            emitLocked()
        }
        return Result.success(Unit)
    }

    fun stop() {
        val jobsToCancel = mutableListOf<Job>()
        val socketsToClose = mutableListOf<Socket>()
        synchronized(lock) {
            running = false
            for (w in workers.values) {
                w.runJob?.let { jobsToCancel.add(it) }
                w.runJob = null
                w.activeControl = null
                w.state = if (w.enabled) ClientState.STOPPED else ClientState.DISABLED
                w.sessionId = ""
                w.connectedAtMs = null
                w.lastError = ""
                for (e in w.entries.values) {
                    if (e.rule.enabled) {
                        e.status = TunnelStatus.DISCONNECTED
                        e.error = ""
                    }
                }
                socketsToClose.addAll(drainWorkerSockets(w))
            }
            emitLocked()
        }
        for (j in jobsToCancel) j.cancel()
        for (s in socketsToClose) runCatching { s.close() }
    }

    fun addServer(
        serverAddr: String,
        psk: String,
        tls: ClientTlsConfig = ClientTlsConfig(),
        enabled: Boolean = true,
    ): Result<Unit> {
        val cleanServer = serverAddr.trim()
        val cleanPsk = psk.trim()
        val ep = runCatching { parseServerEndpoint(cleanServer) }.getOrElse { return Result.failure(it) }
        if (cleanPsk.isEmpty()) {
            return Result.failure(IllegalArgumentException("PSK 不能为空"))
        }
        val cleanTls = if (ep.needsTls) tls.normalized() else ClientTlsConfig()

        synchronized(lock) {
            val w = ServerWorker(
                id = newServerId(),
                serverAddr = ep.raw,
                psk = cleanPsk,
                tls = cleanTls,
                enabled = enabled,
            )
            serverOrder.add(w.id)
            workers[w.id] = w
            persistLocked()
            if (running && w.enabled) {
                startWorkerLocked(w)
            }
            emitLocked()
        }
        return Result.success(Unit)
    }

    fun updateServer(
        serverId: String,
        serverAddr: String? = null,
        psk: String? = null,
        tls: ClientTlsConfig? = null,
        enabled: Boolean? = null,
    ): Result<Unit> {
        var jobToCancel: Job? = null
        var socketsToClose: List<Socket> = emptyList()

        synchronized(lock) {
            val w = workers[serverId] ?: return Result.failure(IllegalArgumentException("服务端不存在"))
            val nextServer = serverAddr?.trim() ?: w.serverAddr
            val nextPsk = if (psk == null || psk.trim().isEmpty()) w.psk else psk.trim()
            val nextEnabled = enabled ?: w.enabled

            val ep = runCatching { parseServerEndpoint(nextServer) }.getOrElse { return Result.failure(it) }
            if (nextPsk.isEmpty()) {
                return Result.failure(IllegalArgumentException("PSK 不能为空"))
            }
            val nextTls = if (!ep.needsTls) {
                ClientTlsConfig()
            } else {
                (tls ?: w.tls).normalized()
            }

            val wasEnabled = w.enabled
            val connChanged = w.serverAddr != ep.raw || w.psk != nextPsk || w.tls != nextTls
            w.serverAddr = ep.raw
            w.psk = nextPsk
            w.tls = nextTls
            w.enabled = nextEnabled
            persistLocked()

            if (!running) {
                w.state = if (nextEnabled) ClientState.STOPPED else ClientState.DISABLED
                w.lastError = ""
            } else if (!nextEnabled) {
                val (j, socks) = stopWorkerLocked(w, ClientState.DISABLED)
                jobToCancel = j
                socketsToClose = socks
            } else if (!wasEnabled || connChanged) {
                val (j, socks) = stopWorkerLocked(w, ClientState.CONNECTING)
                jobToCancel = j
                socketsToClose = socks
                startWorkerLocked(w)
            }
            emitLocked()
        }

        jobToCancel?.cancel()
        for (s in socketsToClose) runCatching { s.close() }
        return Result.success(Unit)
    }

    fun removeServer(serverId: String) {
        var jobToCancel: Job? = null
        var socketsToClose: List<Socket> = emptyList()
        synchronized(lock) {
            val w = workers.remove(serverId) ?: return
            serverOrder.remove(serverId)
            val (j, socks) = stopWorkerLocked(w, ClientState.STOPPED)
            jobToCancel = j
            socketsToClose = socks
            persistLocked()
            emitLocked()
        }
        jobToCancel?.cancel()
        for (s in socketsToClose) runCatching { s.close() }
    }

    fun addTunnel(
        serverId: String,
        localIP: String,
        localPort: Int,
        remoteIP: String,
        remotePort: Int,
    ): Result<Unit> {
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
        val worker: ServerWorker
        synchronized(lock) {
            worker = workers[serverId] ?: return Result.failure(IllegalArgumentException("服务端不存在"))
            if (worker.entries.values.any {
                    it.rule.enabled && it.rule.remoteIP == rule.remoteIP && it.rule.remotePort == rule.remotePort
                }
            ) {
                return Result.failure(IllegalArgumentException("远端 ${rule.remoteIP}:${rule.remotePort} 已存在"))
            }
            ctrl = worker.activeControl
            val initStatus = if (ctrl != null) TunnelStatus.PENDING else TunnelStatus.DISCONNECTED
            worker.tunnelOrder.add(rule.id)
            worker.entries[rule.id] = TunnelEntry(rule = rule, status = initStatus)
            persistLocked()
            emitLocked()
        }

        if (ctrl != null) {
            scope.launch { syncAddTunnel(worker, ctrl, rule) }
        }
        return Result.success(Unit)
    }

    fun updateTunnel(
        serverId: String,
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
        val worker: ServerWorker

        synchronized(lock) {
            worker = workers[serverId] ?: return Result.failure(IllegalArgumentException("服务端不存在"))
            val entry = worker.entries[id] ?: return Result.failure(IllegalArgumentException("规则不存在"))
            oldRule = entry.rule
            val nextLocalIP = localIP?.trim()?.ifBlank { "127.0.0.1" } ?: oldRule.localIP
            val nextLocalPort = localPort ?: oldRule.localPort
            val nextRemoteIP = remoteIP?.trim()?.ifBlank { "0.0.0.0" } ?: oldRule.remoteIP
            val nextRemotePort = remotePort ?: oldRule.remotePort
            val nextEnabled = enabled ?: oldRule.enabled

            if (!isValidPort(nextLocalPort) || !isValidPort(nextRemotePort)) {
                return Result.failure(IllegalArgumentException("端口必须在 1-65535 之间"))
            }
            if (nextEnabled && worker.entries.values.any {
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
            ctrl = worker.activeControl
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
                    syncAddTunnel(worker, ctrl, newRule)
                } else if (newRule.enabled && oldRule.enabled && !remoteChanged) {
                    synchronized(lock) {
                        worker.entries[id]?.let {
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

    fun removeTunnel(serverId: String, id: String) {
        val wasEnabled: Boolean
        val ctrl: ActiveControl?
        synchronized(lock) {
            val worker = workers[serverId] ?: return
            val removed = worker.entries.remove(id) ?: return
            worker.tunnelOrder.remove(id)
            wasEnabled = removed.rule.enabled
            ctrl = worker.activeControl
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

    private fun startWorkerLocked(w: ServerWorker) {
        w.state = ClientState.CONNECTING
        w.lastError = ""
        lateinit var launched: Job
        launched = scope.launch { runWorkerLoop(w, launched) }
        w.runJob = launched
    }

    private fun stopWorkerLocked(w: ServerWorker, targetState: ClientState): Pair<Job?, List<Socket>> {
        val job = w.runJob
        w.runJob = null
        w.activeControl = null
        w.state = targetState
        w.sessionId = ""
        w.connectedAtMs = null
        w.lastError = ""
        for (e in w.entries.values) {
            if (e.rule.enabled) {
                e.status = TunnelStatus.DISCONNECTED
                e.error = ""
            }
        }
        return job to drainWorkerSockets(w)
    }

    private fun isWorkerJobCurrent(w: ServerWorker, job: Job): Boolean = synchronized(lock) {
        running && w.enabled && w.runJob === job && workers[w.id] === w
    }

    private suspend fun syncAddTunnel(w: ServerWorker, ctrl: ActiveControl, rule: TunnelRule) {
        val res = ctrl.request { reqId ->
            JSONObject().apply {
                put("type", "addTunnelReq")
                put("reqId", reqId)
                put("tunnel", ruleToJson(rule))
            }
        }
        synchronized(lock) {
            val entry = w.entries[rule.id] ?: return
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

    private suspend fun runWorkerLoop(w: ServerWorker, job: Job) {
        var backoff = MIN_BACKOFF_MS
        while (scope.isActive && isWorkerJobCurrent(w, job)) {
            val (curServer, curPsk, curTls) = synchronized(lock) { Triple(w.serverAddr, w.psk, w.tls) }
            var connectedOnce = false
            try {
                connectedOnce = runWorkerSession(w, job, curServer, curPsk, curTls)
            } catch (e: Exception) {
                if (!isWorkerJobCurrent(w, job)) break
                synchronized(lock) {
                    if (w.runJob === job) {
                        w.state = if (e is AuthFailedException) ClientState.AUTH_FAILED else ClientState.RECONNECTING
                        w.lastError = e.message ?: e.javaClass.simpleName
                        w.sessionId = ""
                        w.connectedAtMs = null
                        w.activeControl = null
                        for (entry in w.entries.values) {
                            if (entry.rule.enabled) {
                                entry.status = TunnelStatus.DISCONNECTED
                                entry.error = ""
                            }
                        }
                        emitLocked()
                    }
                }
            }
            if (!isWorkerJobCurrent(w, job)) break
            if (connectedOnce) backoff = MIN_BACKOFF_MS
            delay(backoff)
            backoff = (backoff * 2).coerceAtMost(MAX_BACKOFF_MS)
        }
    }

    private fun runWorkerSession(
        w: ServerWorker,
        job: Job,
        curServer: String,
        curPsk: String,
        curTls: ClientTlsConfig,
    ): Boolean {
        val ep = parseServerEndpoint(curServer)
        val conn = FritTransport.dial(
            endpoint = ep,
            tls = curTls,
            connectTimeoutMs = CONNECT_TIMEOUT_MS,
            trackSocket = { w.trackedSockets.add(it) },
            untrackClose = { closeSocket(w, it) },
        )
        try {
            val wire = FritWire.handshakeClient(conn, curPsk, CONNECT_TIMEOUT_MS)

            val enabledRules = synchronized(lock) {
                w.tunnelOrder.mapNotNull { w.entries[it]?.rule }.filter { it.enabled }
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
                if (w.runJob !== job) return false
                w.activeControl = ctrl
                w.state = ClientState.CONNECTED
                w.sessionId = sid
                w.lastError = ""
                w.connectedAtMs = System.currentTimeMillis()
                for (i in 0 until resultsArr.length()) {
                    val r = resultsArr.getJSONObject(i)
                    val tid = r.optString("id")
                    val entry = w.entries[tid] ?: continue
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
            while (isWorkerJobCurrent(w, job)) {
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
                            handleConnectReq(w, ep, curTls, curPsk, sid, tunnelId, taskId)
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
                if (w.runJob === job) {
                    w.activeControl = null
                }
            }
            runCatching { conn.close() }
        }
    }

    private fun handleConnectReq(
        w: ServerWorker,
        ep: ServerEndpoint,
        curTls: ClientTlsConfig,
        curPsk: String,
        sid: String,
        tunnelId: String,
        taskId: Int,
    ) {
        val entry = synchronized(lock) { w.entries[tunnelId] } ?: return
        val rule = synchronized(lock) { entry.rule }
        if (!rule.enabled) return

        val dataConn = runCatching {
            FritTransport.dial(
                endpoint = ep,
                tls = curTls,
                connectTimeoutMs = 5_000,
                trackSocket = { w.trackedSockets.add(it) },
                untrackClose = { closeSocket(w, it) },
            )
        }.getOrNull() ?: return
        try {
            val dataWire = FritWire.handshakeClient(dataConn, curPsk, CONNECT_TIMEOUT_MS)
            val localSock = try {
                dialSocket(w, rule.localIP, rule.localPort, LOCAL_CONNECT_TIMEOUT_MS)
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
                w.activeConns.incrementAndGet()
                emitSnapshot()

                FritRelay.bridge(
                    plain = localSock,
                    framed = dataWire,
                    onPlainToFramed = { n ->
                        entry.txBytes.addAndGet(n)
                        w.txBytes.addAndGet(n)
                    },
                    onFramedToPlain = { n ->
                        entry.rxBytes.addAndGet(n)
                        w.rxBytes.addAndGet(n)
                    },
                )
            } finally {
                entry.activeConns.decrementAndGet()
                w.activeConns.decrementAndGet()
                closeSocket(w, localSock)
                emitSnapshot()
            }
        } catch (_: Exception) {
            // 忽略单条数据连接异常
        } finally {
            runCatching { dataConn.close() }
        }
    }

    private fun dialSocket(w: ServerWorker, host: String, port: Int, timeoutMs: Int): Socket {
        val socket = Socket()
        socket.tcpNoDelay = true
        socket.keepAlive = true
        socket.connect(InetSocketAddress(host, port), timeoutMs)
        w.trackedSockets.add(socket)
        return socket
    }

    private fun closeSocket(w: ServerWorker, socket: Socket) {
        w.trackedSockets.remove(socket)
        runCatching { socket.close() }
    }

    private fun drainWorkerSockets(w: ServerWorker): List<Socket> {
        val copy = w.trackedSockets.toList()
        w.trackedSockets.clear()
        return copy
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
        val list = serverOrder.mapNotNull { id ->
            val w = workers[id] ?: return@mapNotNull null
            ServerConfig(
                id = w.id,
                server = w.serverAddr,
                psk = w.psk,
                tls = w.tls,
                enabled = w.enabled,
                tunnels = w.tunnelOrder.mapNotNull { w.entries[it]?.rule },
            )
        }
        s.save(AppConfig(servers = list))
    }

    fun refreshTrafficSnapshot() {
        emitSnapshot()
    }

    private fun emitSnapshot() {
        synchronized(lock) { emitLocked() }
    }

    private fun emitLocked() {
        var connected = 0
        var totalActive = 0L
        var totalTx = 0L
        var totalRx = 0L
        val serverViews = serverOrder.mapNotNull { sid ->
            val w = workers[sid] ?: return@mapNotNull null
            if (w.state == ClientState.CONNECTED) connected++
            val sActive = w.activeConns.get()
            val sTx = w.txBytes.get()
            val sRx = w.rxBytes.get()
            totalActive += sActive
            totalTx += sTx
            totalRx += sRx
            val tViews = w.tunnelOrder.mapNotNull { tid ->
                val e = w.entries[tid] ?: return@mapNotNull null
                TunnelSnapshot(
                    rule = e.rule,
                    status = e.status,
                    error = e.error,
                    activeConns = e.activeConns.get(),
                    txBytes = e.txBytes.get(),
                    rxBytes = e.rxBytes.get(),
                )
            }
            ServerSnapshot(
                id = w.id,
                serverAddr = w.serverAddr,
                hasPsk = w.psk.isNotBlank(),
                tls = w.tls,
                enabled = w.enabled,
                state = w.state,
                sessionId = w.sessionId,
                lastError = w.lastError,
                connectedAtMs = w.connectedAtMs,
                activeConns = sActive,
                txBytes = sTx,
                rxBytes = sRx,
                tunnels = tViews,
            )
        }
        _snapshot.value = ClientSnapshot(
            running = running,
            connectedServers = connected,
            totalServers = serverViews.size,
            activeConns = totalActive,
            txBytes = totalTx,
            rxBytes = totalRx,
            servers = serverViews,
        )
    }
}
