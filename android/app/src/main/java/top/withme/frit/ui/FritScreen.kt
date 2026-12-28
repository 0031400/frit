package top.withme.frit.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.DarkMode
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.Hub
import androidx.compose.material.icons.rounded.LightMode
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.delay
import top.withme.frit.core.ClientState
import top.withme.frit.core.ClientTlsConfig
import top.withme.frit.core.FritClientEngine
import top.withme.frit.core.ServerSnapshot
import top.withme.frit.core.TunnelRule
import top.withme.frit.core.TunnelSnapshot
import top.withme.frit.core.TunnelStatus

private data class TunnelDialogTarget(
    val serverId: String,
    val serverAddr: String,
    val editing: TunnelRule? = null,
)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun FritScreen(
    darkTheme: Boolean,
    onToggleTheme: () -> Unit,
    onStartService: () -> Unit,
    onStopService: () -> Unit,
) {
    val snap by FritClientEngine.snapshot.collectAsStateWithLifecycle()
    var showAddServerDialog by remember { mutableStateOf(false) }
    var editingServer by remember { mutableStateOf<ServerSnapshot?>(null) }
    var tunnelDialogTarget by remember { mutableStateOf<TunnelDialogTarget?>(null) }
    var bannerError by remember { mutableStateOf("") }

    // 定期刷新活跃流量数字
    LaunchedEffect(snap.running) {
        while (snap.running) {
            delay(2_000)
            FritClientEngine.refreshTrafficSnapshot()
        }
    }

    val totalTunnels = snap.servers.sumOf { it.tunnels.size }
    val listeningCount = snap.servers.sumOf { srv -> srv.tunnels.count { it.status == TunnelStatus.LISTENING } }

    Scaffold(
        containerColor = MaterialTheme.colorScheme.background,
        topBar = {
            Column {
                TopAppBar(
                    colors = TopAppBarDefaults.topAppBarColors(
                        containerColor = MaterialTheme.colorScheme.background,
                    ),
                    title = {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Box(
                                modifier = Modifier
                                    .size(30.dp)
                                    .clip(RoundedCornerShape(9.dp))
                                    .background(MaterialTheme.colorScheme.primary),
                                contentAlignment = Alignment.Center,
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Hub,
                                    contentDescription = null,
                                    tint = MaterialTheme.colorScheme.onPrimary,
                                    modifier = Modifier.size(17.dp),
                                )
                            }
                            Spacer(Modifier.width(10.dp))
                            Text(
                                text = "frit",
                                fontSize = 18.sp,
                                fontWeight = FontWeight.SemiBold,
                            )
                            Spacer(Modifier.width(10.dp))
                            if (snap.running) {
                                val allConnected = snap.connectedServers > 0
                                StatusPill(
                                    label = "已连 ${snap.connectedServers}/${snap.totalServers}",
                                    bg = if (allConnected) FritEmerald.copy(alpha = 0.14f)
                                    else (if (darkTheme) FritAmberDark else FritAmber).copy(alpha = 0.14f),
                                    fg = if (allConnected) FritEmerald
                                    else (if (darkTheme) FritAmberDark else FritAmber),
                                )
                            } else {
                                StatusPill(
                                    label = "已停止",
                                    bg = MaterialTheme.colorScheme.surfaceVariant,
                                    fg = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                        }
                    },
                    actions = {
                        IconButton(onClick = onToggleTheme) {
                            Icon(
                                imageVector = if (darkTheme) Icons.Rounded.LightMode else Icons.Rounded.DarkMode,
                                contentDescription = "切换主题",
                                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        Spacer(Modifier.width(4.dp))
                        Button(
                            onClick = {
                                bannerError = ""
                                if (snap.running) {
                                    onStopService()
                                } else {
                                    val check = FritClientEngine.start()
                                    if (check.isSuccess) {
                                        onStartService()
                                    } else {
                                        bannerError = check.exceptionOrNull()?.message ?: "启动失败"
                                        if (snap.servers.isEmpty()) {
                                            showAddServerDialog = true
                                        }
                                    }
                                }
                            },
                            shape = CircleShape,
                            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (snap.running) MaterialTheme.colorScheme.surfaceVariant else MaterialTheme.colorScheme.primary,
                                contentColor = if (snap.running) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onPrimary,
                            ),
                        ) {
                            Icon(
                                imageVector = if (snap.running) Icons.Rounded.Stop else Icons.Rounded.PlayArrow,
                                contentDescription = null,
                                modifier = Modifier.size(16.dp),
                            )
                            Spacer(Modifier.width(4.dp))
                            Text(if (snap.running) "停止" else "启动", fontSize = 13.sp)
                        }
                        Spacer(Modifier.width(12.dp))
                    },
                )
                HorizontalDivider(color = MaterialTheme.colorScheme.outline)
            }
        },
    ) { innerPadding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            contentPadding = PaddingValues(horizontal = 16.dp, vertical = 18.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            if (bannerError.isNotBlank()) {
                item {
                    ErrorBanner(bannerError, darkTheme)
                }
            }

            // KPI 指标行
            item {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    KpiCard(
                        modifier = Modifier.weight(1f),
                        label = "服务端",
                        value = "${snap.connectedServers} / ${snap.totalServers}",
                    )
                    KpiCard(
                        modifier = Modifier.weight(1f),
                        label = "转发规则",
                        value = "$listeningCount / $totalTunnels",
                    )
                    KpiCard(
                        modifier = Modifier.weight(1.3f),
                        label = "累计流量",
                        value = "↑${formatBytes(snap.txBytes)} ↓${formatBytes(snap.rxBytes)}",
                        smallValue = true,
                    )
                }
            }

            // 服务端列表标题栏
            item {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = "服务端与转发规则",
                        fontSize = 15.sp,
                        fontWeight = FontWeight.SemiBold,
                    )
                    Button(
                        onClick = { showAddServerDialog = true },
                        shape = CircleShape,
                        contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
                    ) {
                        Icon(Icons.Rounded.Add, contentDescription = null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(4.dp))
                        Text("添加服务端", fontSize = 13.sp)
                    }
                }
            }

            if (snap.servers.isEmpty()) {
                item {
                    Surface(
                        modifier = Modifier.fillMaxWidth(),
                        shape = RoundedCornerShape(16.dp),
                        color = MaterialTheme.colorScheme.surfaceVariant,
                        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
                    ) {
                        Box(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = 36.dp, horizontal = 20.dp),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = "暂未配置服务端，点击右上角「添加服务端」开始配置",
                                fontSize = 13.5.sp,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            } else {
                items(snap.servers, key = { it.id }) { srv ->
                    ServerPanelCard(
                        srv = srv,
                        darkTheme = darkTheme,
                        onToggleServer = { enabled ->
                            bannerError = ""
                            FritClientEngine.updateServer(srv.id, enabled = enabled)
                                .onFailure { bannerError = it.message ?: "操作失败" }
                        },
                        onEditServer = { editingServer = srv },
                        onDeleteServer = { FritClientEngine.removeServer(srv.id) },
                        onAddTunnel = {
                            tunnelDialogTarget = TunnelDialogTarget(
                                serverId = srv.id,
                                serverAddr = srv.serverAddr,
                                editing = null,
                            )
                        },
                        onToggleTunnel = { tunnelId, enabled ->
                            bannerError = ""
                            FritClientEngine.updateTunnel(srv.id, tunnelId, enabled = enabled)
                                .onFailure { bannerError = it.message ?: "操作失败" }
                        },
                        onEditTunnel = { rule ->
                            tunnelDialogTarget = TunnelDialogTarget(
                                serverId = srv.id,
                                serverAddr = srv.serverAddr,
                                editing = rule,
                            )
                        },
                        onDeleteTunnel = { tunnelId ->
                            FritClientEngine.removeTunnel(srv.id, tunnelId)
                        },
                    )
                }
            }
        }
    }

    if (showAddServerDialog || editingServer != null) {
        val current = editingServer
        ServerEditDialog(
            initial = current,
            onDismiss = {
                showAddServerDialog = false
                editingServer = null
            },
            onSave = { serverAddr, psk, tls ->
                val res = if (current == null) {
                    FritClientEngine.addServer(serverAddr, psk, tls = tls, enabled = true)
                } else {
                    FritClientEngine.updateServer(
                        serverId = current.id,
                        serverAddr = serverAddr,
                        psk = psk,
                        tls = tls,
                    )
                }
                if (res.isSuccess) {
                    bannerError = ""
                    showAddServerDialog = false
                    editingServer = null
                }
                res
            },
        )
    }

    val tTarget = tunnelDialogTarget
    if (tTarget != null) {
        TunnelEditDialog(
            serverAddr = tTarget.serverAddr,
            initial = tTarget.editing,
            onDismiss = { tunnelDialogTarget = null },
            onSave = { lip, lport, rip, rport ->
                val res = if (tTarget.editing == null) {
                    FritClientEngine.addTunnel(tTarget.serverId, lip, lport, rip, rport)
                } else {
                    FritClientEngine.updateTunnel(
                        serverId = tTarget.serverId,
                        id = tTarget.editing.id,
                        localIP = lip,
                        localPort = lport,
                        remoteIP = rip,
                        remotePort = rport,
                    )
                }
                if (res.isSuccess) {
                    bannerError = ""
                    tunnelDialogTarget = null
                }
                res
            },
        )
    }
}

@Composable
private fun ServerPanelCard(
    srv: ServerSnapshot,
    darkTheme: Boolean,
    onToggleServer: (Boolean) -> Unit,
    onEditServer: () -> Unit,
    onDeleteServer: () -> Unit,
    onAddTunnel: () -> Unit,
    onToggleTunnel: (String, Boolean) -> Unit,
    onEditTunnel: (TunnelRule) -> Unit,
    onDeleteTunnel: (String) -> Unit,
) {
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
    ) {
        Column(modifier = Modifier.padding(16.dp)) {
            // 服务端头部：地址、状态、总开关
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Column(
                    modifier = Modifier
                        .weight(1f)
                        .padding(end = 10.dp),
                ) {
                    Text(
                        text = srv.serverAddr,
                        fontFamily = FontFamily.Monospace,
                        fontSize = 14.5.sp,
                        fontWeight = FontWeight.SemiBold,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Spacer(Modifier.height(6.dp))
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        StateBadge(srv.state, darkTheme)
                        if (srv.sessionId.isNotBlank()) {
                            Text(
                                text = srv.sessionId,
                                fontFamily = FontFamily.Monospace,
                                fontSize = 11.5.sp,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
                Switch(
                    checked = srv.enabled,
                    onCheckedChange = onToggleServer,
                    colors = SwitchDefaults.colors(
                        checkedThumbColor = Color.White,
                        checkedTrackColor = FritEmerald,
                    ),
                )
            }

            Spacer(Modifier.height(8.dp))

            // 服务端流量与操作按钮栏
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = "连接 ${srv.activeConns} · ↑${formatBytes(srv.txBytes)} ↓${formatBytes(srv.rxBytes)}",
                    fontSize = 12.sp,
                    fontFamily = FontFamily.Monospace,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier
                        .weight(1f)
                        .padding(end = 8.dp),
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    OutlinedButton(
                        onClick = onAddTunnel,
                        shape = CircleShape,
                        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
                        contentPadding = PaddingValues(horizontal = 10.dp, vertical = 4.dp),
                        modifier = Modifier.height(30.dp),
                    ) {
                        Icon(Icons.Rounded.Add, contentDescription = null, modifier = Modifier.size(14.dp))
                        Spacer(Modifier.width(3.dp))
                        Text("转发", fontSize = 12.sp, color = MaterialTheme.colorScheme.onSurface)
                    }
                    Spacer(Modifier.width(4.dp))
                    IconButton(onClick = onEditServer, modifier = Modifier.size(32.dp)) {
                        Icon(
                            imageVector = Icons.Rounded.Edit,
                            contentDescription = "编辑服务端",
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.size(17.dp),
                        )
                    }
                    IconButton(onClick = onDeleteServer, modifier = Modifier.size(32.dp)) {
                        Icon(
                            imageVector = Icons.Rounded.DeleteOutline,
                            contentDescription = "删除服务端",
                            tint = MaterialTheme.colorScheme.error,
                            modifier = Modifier.size(17.dp),
                        )
                    }
                }
            }

            if (srv.lastError.isNotBlank()) {
                Spacer(Modifier.height(10.dp))
                ErrorBanner(srv.lastError, darkTheme)
            }

            Spacer(Modifier.height(12.dp))
            HorizontalDivider(color = MaterialTheme.colorScheme.outline)

            if (srv.tunnels.isEmpty()) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = 14.dp, bottom = 4.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = "该服务端暂无转发规则，点击「+ 转发」添加",
                        fontSize = 12.5.sp,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            } else {
                Column(
                    modifier = Modifier.padding(top = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    srv.tunnels.forEachIndexed { idx, item ->
                        if (idx > 0) {
                            HorizontalDivider(color = MaterialTheme.colorScheme.outline.copy(alpha = 0.6f))
                        }
                        TunnelItemRow(
                            item = item,
                            darkTheme = darkTheme,
                            onToggle = { enabled -> onToggleTunnel(item.rule.id, enabled) },
                            onEdit = { onEditTunnel(item.rule) },
                            onDelete = { onDeleteTunnel(item.rule.id) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun TunnelItemRow(
    item: TunnelSnapshot,
    darkTheme: Boolean,
    onToggle: (Boolean) -> Unit,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
) {
    val rule = item.rule
    Column(modifier = Modifier.fillMaxWidth()) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Column(
                modifier = Modifier
                    .weight(1f)
                    .padding(end = 12.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "本地",
                        fontSize = 11.5.sp,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Text(
                        text = "${rule.localIP}:${rule.localPort}",
                        fontFamily = FontFamily.Monospace,
                        fontSize = 13.5.sp,
                        fontWeight = FontWeight.Medium,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "远端",
                        fontSize = 11.5.sp,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Text(
                        text = "${rule.remoteIP}:${rule.remotePort}",
                        fontFamily = FontFamily.Monospace,
                        fontSize = 13.5.sp,
                        fontWeight = FontWeight.SemiBold,
                        color = FritEmerald,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Switch(
                checked = rule.enabled,
                onCheckedChange = onToggle,
                colors = SwitchDefaults.colors(
                    checkedThumbColor = Color.White,
                    checkedTrackColor = FritEmerald,
                ),
            )
        }

        Spacer(Modifier.height(8.dp))

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Row(
                modifier = Modifier
                    .weight(1f)
                    .padding(end = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                TunnelStatusBadge(item.status, darkTheme)
                Spacer(Modifier.width(10.dp))
                Text(
                    text = "连接 ${item.activeConns} · ↑${formatBytes(item.txBytes)} ↓${formatBytes(item.rxBytes)}",
                    fontSize = 12.sp,
                    fontFamily = FontFamily.Monospace,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Row {
                IconButton(onClick = onEdit, modifier = Modifier.size(32.dp)) {
                    Icon(
                        imageVector = Icons.Rounded.Edit,
                        contentDescription = "编辑",
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(17.dp),
                    )
                }
                IconButton(onClick = onDelete, modifier = Modifier.size(32.dp)) {
                    Icon(
                        imageVector = Icons.Rounded.DeleteOutline,
                        contentDescription = "删除",
                        tint = MaterialTheme.colorScheme.error,
                        modifier = Modifier.size(17.dp),
                    )
                }
            }
        }

        if (item.error.isNotBlank()) {
            Spacer(Modifier.height(6.dp))
            Text(
                text = item.error,
                fontSize = 12.sp,
                color = MaterialTheme.colorScheme.error,
            )
        }
    }
}

@Composable
private fun KpiCard(
    modifier: Modifier,
    label: String,
    value: String,
    smallValue: Boolean = false,
) {
    Surface(
        modifier = modifier,
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surfaceVariant,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
    ) {
        Column(modifier = Modifier.padding(horizontal = 14.dp, vertical = 12.dp)) {
            Text(
                text = label,
                fontSize = 11.5.sp,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(4.dp))
            Text(
                text = value,
                fontSize = if (smallValue) 13.sp else 17.sp,
                fontWeight = FontWeight.SemiBold,
                fontFamily = if (smallValue) FontFamily.Monospace else FontFamily.Default,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun StateBadge(state: ClientState, darkTheme: Boolean) {
    val (bg, fg) = when (state) {
        ClientState.CONNECTED -> FritEmerald.copy(alpha = 0.14f) to FritEmerald
        ClientState.AUTH_FAILED -> (if (darkTheme) FritDangerDark else FritDanger).let { it.copy(alpha = 0.14f) to it }
        ClientState.CONNECTING, ClientState.RECONNECTING -> (if (darkTheme) FritAmberDark else FritAmber).let { it.copy(alpha = 0.14f) to it }
        ClientState.STOPPED, ClientState.DISABLED -> MaterialTheme.colorScheme.surfaceVariant to MaterialTheme.colorScheme.onSurfaceVariant
    }
    StatusPill(state.label, bg, fg)
}

@Composable
private fun TunnelStatusBadge(status: TunnelStatus, darkTheme: Boolean) {
    val (bg, fg) = when (status) {
        TunnelStatus.LISTENING -> FritEmerald.copy(alpha = 0.14f) to FritEmerald
        TunnelStatus.ERROR -> (if (darkTheme) FritDangerDark else FritDanger).let { it.copy(alpha = 0.14f) to it }
        TunnelStatus.PENDING, TunnelStatus.DISCONNECTED -> (if (darkTheme) FritAmberDark else FritAmber).let { it.copy(alpha = 0.14f) to it }
        TunnelStatus.DISABLED -> MaterialTheme.colorScheme.surfaceVariant to MaterialTheme.colorScheme.onSurfaceVariant
    }
    StatusPill(status.label, bg, fg)
}

@Composable
private fun StatusPill(label: String, bg: Color, fg: Color) {
    Row(
        modifier = Modifier
            .clip(CircleShape)
            .background(bg)
            .padding(horizontal = 9.dp, vertical = 3.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(
            modifier = Modifier
                .size(6.dp)
                .clip(CircleShape)
                .background(fg),
        )
        Spacer(Modifier.width(5.dp))
        Text(text = label, fontSize = 11.5.sp, fontWeight = FontWeight.Medium, color = fg)
    }
}

@Composable
private fun ErrorBanner(message: String, darkTheme: Boolean) {
    val fg = if (darkTheme) FritDangerDark else FritDanger
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(12.dp),
        color = fg.copy(alpha = 0.10f),
        border = BorderStroke(1.dp, fg.copy(alpha = 0.25f)),
    ) {
        Text(
            text = message,
            color = fg,
            fontSize = 13.sp,
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
        )
    }
}

@Composable
private fun ServerEditDialog(
    initial: ServerSnapshot?,
    onDismiss: () -> Unit,
    onSave: (String, String, ClientTlsConfig) -> Result<Unit>,
) {
    var server by remember { mutableStateOf(initial?.serverAddr ?: "tcp://") }
    var psk by remember { mutableStateOf("") }
    var tlsServerName by remember { mutableStateOf(initial?.tls?.serverName ?: "") }
    var tlsInsecure by remember { mutableStateOf(initial?.tls?.insecure ?: false) }
    var err by remember { mutableStateOf("") }

    val lower = server.trim().lowercase()
    val usesTls = lower.startsWith("tls://") || lower.startsWith("wss://")

    AlertDialog(
        onDismissRequest = onDismiss,
        shape = RoundedCornerShape(20.dp),
        containerColor = MaterialTheme.colorScheme.surface,
        title = {
            Text(
                if (initial == null) "添加服务端" else "编辑服务端",
                fontWeight = FontWeight.SemiBold,
                fontSize = 17.sp,
            )
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (err.isNotBlank()) {
                    Text(err, color = MaterialTheme.colorScheme.error, fontSize = 12.5.sp)
                }
                OutlinedTextField(
                    value = server,
                    onValueChange = { server = it },
                    label = { Text("服务端地址") },
                    placeholder = { Text("tcp:// / tls:// / ws:// / wss://") },
                    singleLine = true,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = psk,
                    onValueChange = { psk = it },
                    label = { Text("共享密钥 (PSK)") },
                    placeholder = {
                        Text(if (initial != null) "留空保持原 PSK 不变" else "输入服务端 PSK")
                    },
                    visualTransformation = PasswordVisualTransformation(),
                    singleLine = true,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                )
                if (usesTls) {
                    OutlinedTextField(
                        value = tlsServerName,
                        onValueChange = { tlsServerName = it },
                        label = { Text("TLS ServerName / SNI（可选）") },
                        placeholder = { Text("留空默认使用地址主机名") },
                        singleLine = true,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = "跳过证书校验（自签名）",
                            fontSize = 13.sp,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        Switch(
                            checked = tlsInsecure,
                            onCheckedChange = { tlsInsecure = it },
                            colors = SwitchDefaults.colors(
                                checkedThumbColor = Color.White,
                                checkedTrackColor = FritEmerald,
                            ),
                        )
                    }
                }
            }
        },
        confirmButton = {
            Button(
                onClick = {
                    val tlsCfg = if (usesTls) {
                        ClientTlsConfig(serverName = tlsServerName.trim(), insecure = tlsInsecure)
                    } else {
                        ClientTlsConfig()
                    }
                    val res = onSave(server, psk, tlsCfg)
                    res.onFailure { err = it.message ?: "配置无效" }
                },
                shape = CircleShape,
            ) {
                Text("保存")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text("取消", color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
    )
}

@Composable
private fun TunnelEditDialog(
    serverAddr: String,
    initial: TunnelRule?,
    onDismiss: () -> Unit,
    onSave: (String, Int, String, Int) -> Result<Unit>,
) {
    var localIP by remember { mutableStateOf(initial?.localIP ?: "127.0.0.1") }
    var localPort by remember { mutableStateOf(initial?.localPort?.toString() ?: "") }
    var remoteIP by remember { mutableStateOf(initial?.remoteIP ?: "0.0.0.0") }
    var remotePort by remember { mutableStateOf(initial?.remotePort?.toString() ?: "") }
    var err by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        shape = RoundedCornerShape(20.dp),
        containerColor = MaterialTheme.colorScheme.surface,
        title = {
            Column {
                Text(
                    if (initial == null) "添加转发规则" else "编辑转发规则",
                    fontWeight = FontWeight.SemiBold,
                    fontSize = 17.sp,
                )
                Spacer(Modifier.height(2.dp))
                Text(
                    text = serverAddr,
                    fontFamily = FontFamily.Monospace,
                    fontSize = 12.sp,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (err.isNotBlank()) {
                    Text(err, color = MaterialTheme.colorScheme.error, fontSize = 12.5.sp)
                }
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(
                        value = localIP,
                        onValueChange = { localIP = it },
                        label = { Text("本地 IP") },
                        singleLine = true,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.weight(1.4f),
                    )
                    OutlinedTextField(
                        value = localPort,
                        onValueChange = { localPort = it.filter(Char::isDigit) },
                        label = { Text("本地端口") },
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                        singleLine = true,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.weight(1f),
                    )
                }
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    OutlinedTextField(
                        value = remoteIP,
                        onValueChange = { remoteIP = it },
                        label = { Text("远端 IP") },
                        singleLine = true,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.weight(1.4f),
                    )
                    OutlinedTextField(
                        value = remotePort,
                        onValueChange = { remotePort = it.filter(Char::isDigit) },
                        label = { Text("远端端口") },
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                        singleLine = true,
                        shape = RoundedCornerShape(12.dp),
                        modifier = Modifier.weight(1f),
                    )
                }
            }
        },
        confirmButton = {
            Button(
                onClick = {
                    val lp = localPort.toIntOrNull()
                    val rp = remotePort.toIntOrNull()
                    if (lp == null || rp == null) {
                        err = "请输入有效端口号 (1-65535)"
                        return@Button
                    }
                    val res = onSave(localIP, lp, remoteIP, rp)
                    res.onFailure { err = it.message ?: "保存失败" }
                },
                shape = CircleShape,
            ) {
                Text("保存并同步")
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text("取消", color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
    )
}

private fun formatBytes(bytes: Long): String {
    if (bytes <= 0) return "0B"
    val units = arrayOf("B", "K", "M", "G", "T")
    var idx = 0
    var v = bytes.toDouble()
    while (v >= 1024.0 && idx < units.lastIndex) {
        v /= 1024.0
        idx++
    }
    return if (idx == 0) "${bytes}B" else "%.1f%s".format(v, units[idx])
}
