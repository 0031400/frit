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
import androidx.compose.material.icons.automirrored.rounded.ArrowForward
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
import top.withme.frit.core.ClientState
import top.withme.frit.core.FritClientEngine
import top.withme.frit.core.TunnelRule
import top.withme.frit.core.TunnelSnapshot
import top.withme.frit.core.TunnelStatus
import kotlinx.coroutines.delay

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun FritScreen(
    darkTheme: Boolean,
    onToggleTheme: () -> Unit,
    onStartService: () -> Unit,
    onStopService: () -> Unit,
) {
    val snap by FritClientEngine.snapshot.collectAsStateWithLifecycle()
    var showServerDialog by remember { mutableStateOf(false) }
    var editingTunnel by remember { mutableStateOf<TunnelRule?>(null) }
    var showAddDialog by remember { mutableStateOf(false) }
    var bannerError by remember { mutableStateOf("") }

    // 定期刷新活跃流量数字
    LaunchedEffect(snap.state) {
        while (snap.state == ClientState.CONNECTED) {
            delay(2_000)
            FritClientEngine.refreshTrafficSnapshot()
        }
    }

    val isRunning = snap.state != ClientState.STOPPED
    val listeningCount = snap.tunnels.count { it.status == TunnelStatus.LISTENING }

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
                            StateBadge(snap.state, darkTheme)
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
                                if (isRunning) {
                                    onStopService()
                                } else {
                                    val check = FritClientEngine.start()
                                    if (check.isSuccess) {
                                        onStartService()
                                    } else {
                                        bannerError = check.exceptionOrNull()?.message ?: "启动失败"
                                        showServerDialog = true
                                    }
                                }
                            },
                            shape = CircleShape,
                            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (isRunning) MaterialTheme.colorScheme.surfaceVariant else MaterialTheme.colorScheme.primary,
                                contentColor = if (isRunning) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onPrimary,
                            ),
                        ) {
                            Icon(
                                imageVector = if (isRunning) Icons.Rounded.Stop else Icons.Rounded.PlayArrow,
                                contentDescription = null,
                                modifier = Modifier.size(16.dp),
                            )
                            Spacer(Modifier.width(4.dp))
                            Text(if (isRunning) "停止" else "启动", fontSize = 13.sp)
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
            val errText = bannerError.ifBlank { snap.lastError }
            if (errText.isNotBlank()) {
                item {
                    ErrorBanner(errText, darkTheme)
                }
            }

            // 服务端配置卡片
            item {
                ServerConfigCard(
                    serverAddr = snap.serverAddr,
                    hasPsk = snap.psk.isNotBlank(),
                    sessionId = snap.sessionId,
                    onEdit = { showServerDialog = true },
                )
            }

            // KPI 指标行
            item {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                ) {
                    KpiCard(
                        modifier = Modifier.weight(1f),
                        label = "转发规则",
                        value = "$listeningCount / ${snap.tunnels.size}",
                    )
                    KpiCard(
                        modifier = Modifier.weight(1f),
                        label = "活跃连接",
                        value = "${snap.activeConns}",
                    )
                    KpiCard(
                        modifier = Modifier.weight(1.3f),
                        label = "累计流量",
                        value = "↑${formatBytes(snap.txBytes)} ↓${formatBytes(snap.rxBytes)}",
                        smallValue = true,
                    )
                }
            }

            // 规则列表标题栏
            item {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = "动态转发规则",
                        fontSize = 15.sp,
                        fontWeight = FontWeight.SemiBold,
                    )
                    Button(
                        onClick = { showAddDialog = true },
                        shape = CircleShape,
                        contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
                    ) {
                        Icon(Icons.Rounded.Add, contentDescription = null, modifier = Modifier.size(16.dp))
                        Spacer(Modifier.width(4.dp))
                        Text("添加转发", fontSize = 13.sp)
                    }
                }
            }

            if (snap.tunnels.isEmpty()) {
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
                                text = "暂无转发规则，点击右上角「添加转发」立即配置",
                                fontSize = 13.5.sp,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            } else {
                items(snap.tunnels, key = { it.rule.id }) { item ->
                    TunnelCard(
                        item = item,
                        darkTheme = darkTheme,
                        onToggle = { enabled ->
                            bannerError = ""
                            FritClientEngine.updateTunnel(item.rule.id, enabled = enabled)
                                .onFailure { bannerError = it.message ?: "操作失败" }
                        },
                        onEdit = { editingTunnel = item.rule },
                        onDelete = { FritClientEngine.removeTunnel(item.rule.id) },
                    )
                }
            }
        }
    }

    if (showServerDialog) {
        ServerConfigDialog(
            initialServer = snap.serverAddr,
            initialPsk = snap.psk,
            onDismiss = { showServerDialog = false },
            onSave = { server, psk ->
                val res = FritClientEngine.updateServerConfig(server, psk)
                if (res.isSuccess) {
                    bannerError = ""
                    showServerDialog = false
                }
                res
            },
        )
    }

    if (showAddDialog || editingTunnel != null) {
        val current = editingTunnel
        TunnelEditDialog(
            initial = current,
            onDismiss = {
                showAddDialog = false
                editingTunnel = null
            },
            onSave = { lip, lport, rip, rport ->
                val res = if (current == null) {
                    FritClientEngine.addTunnel(lip, lport, rip, rport)
                } else {
                    FritClientEngine.updateTunnel(
                        id = current.id,
                        localIP = lip,
                        localPort = lport,
                        remoteIP = rip,
                        remotePort = rport,
                    )
                }
                if (res.isSuccess) {
                    bannerError = ""
                    showAddDialog = false
                    editingTunnel = null
                }
                res
            },
        )
    }
}

@Composable
private fun ServerConfigCard(
    serverAddr: String,
    hasPsk: Boolean,
    sessionId: String,
    onEdit: () -> Unit,
) {
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 16.dp, vertical = 14.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = "服务端配置",
                    fontSize = 12.sp,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(4.dp))
                Text(
                    text = serverAddr,
                    fontFamily = FontFamily.Monospace,
                    fontSize = 14.5.sp,
                    fontWeight = FontWeight.Medium,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Spacer(Modifier.height(2.dp))
                Text(
                    text = buildString {
                        append(if (hasPsk) "PSK 已配置" else "未配置 PSK")
                        if (sessionId.isNotBlank()) append(" · $sessionId")
                    },
                    fontSize = 12.sp,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    fontFamily = if (sessionId.isNotBlank()) FontFamily.Monospace else FontFamily.Default,
                )
            }
            OutlinedButton(
                onClick = onEdit,
                shape = CircleShape,
                border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
                contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
            ) {
                Text("配置", fontSize = 13.sp, color = MaterialTheme.colorScheme.onSurface)
            }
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
private fun TunnelCard(
    item: TunnelSnapshot,
    darkTheme: Boolean,
    onToggle: (Boolean) -> Unit,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
) {
    val rule = item.rule
    Surface(
        modifier = Modifier.fillMaxWidth(),
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surface,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outline),
    ) {
        Column(modifier = Modifier.padding(horizontal = 16.dp, vertical = 14.dp)) {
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

            Spacer(Modifier.height(10.dp))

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
                    IconButton(onClick = onEdit, modifier = Modifier.size(34.dp)) {
                        Icon(
                            imageVector = Icons.Rounded.Edit,
                            contentDescription = "编辑",
                            tint = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.size(18.dp),
                        )
                    }
                    IconButton(onClick = onDelete, modifier = Modifier.size(34.dp)) {
                        Icon(
                            imageVector = Icons.Rounded.DeleteOutline,
                            contentDescription = "删除",
                            tint = MaterialTheme.colorScheme.error,
                            modifier = Modifier.size(18.dp),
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
}

@Composable
private fun StateBadge(state: ClientState, darkTheme: Boolean) {
    val (bg, fg) = when (state) {
        ClientState.CONNECTED -> FritEmerald.copy(alpha = 0.14f) to FritEmerald
        ClientState.AUTH_FAILED -> (if (darkTheme) FritDangerDark else FritDanger).let { it.copy(alpha = 0.14f) to it }
        ClientState.CONNECTING, ClientState.RECONNECTING -> (if (darkTheme) FritAmberDark else FritAmber).let { it.copy(alpha = 0.14f) to it }
        ClientState.STOPPED -> MaterialTheme.colorScheme.surfaceVariant to MaterialTheme.colorScheme.onSurfaceVariant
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
private fun ServerConfigDialog(
    initialServer: String,
    initialPsk: String,
    onDismiss: () -> Unit,
    onSave: (String, String) -> Result<Unit>,
) {
    var server by remember { mutableStateOf(initialServer) }
    var psk by remember { mutableStateOf(initialPsk) }
    var err by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        shape = RoundedCornerShape(20.dp),
        containerColor = MaterialTheme.colorScheme.surface,
        title = { Text("服务端配置", fontWeight = FontWeight.SemiBold, fontSize = 17.sp) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                if (err.isNotBlank()) {
                    Text(err, color = MaterialTheme.colorScheme.error, fontSize = 12.5.sp)
                }
                OutlinedTextField(
                    value = server,
                    onValueChange = { server = it },
                    label = { Text("服务端地址") },
                    placeholder = { Text("tcp://your-server:40000") },
                    singleLine = true,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                )
                OutlinedTextField(
                    value = psk,
                    onValueChange = { psk = it },
                    label = { Text("共享密钥 (PSK)") },
                    visualTransformation = PasswordVisualTransformation(),
                    singleLine = true,
                    shape = RoundedCornerShape(12.dp),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            Button(
                onClick = {
                    val res = onSave(server, psk)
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
            Text(
                if (initial == null) "添加转发规则" else "编辑转发规则",
                fontWeight = FontWeight.SemiBold,
                fontSize = 17.sp,
            )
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
