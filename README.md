# frit

一个极简、安全、支持动态端口转发与内置 Web 控制台的 TCP 内网穿透工具。后端采用纯 Go 标准库（零第三方依赖），前端采用 React + TypeScript + Vite，并通过 `//go:embed` 打包为单个可执行文件。

## 特性

- **多协议传输**：服务端与客户端均原生支持 `tcp://`、`tls://`、`ws://`、`wss://`（纯标准库实现，无第三方依赖），可直连也可放在 Nginx / Caddy / Cloudflare 等反向代理之后。
- **单端口复用**：服务端仅需开放一个主监听端口，同时承载所有客户端的控制连接与数据连接。
- **动态转发管理**：客户端运行期可通过 Web 控制台或 REST API 实时新增、编辑、启停、删除转发规则，自动同步至服务端并原子写回本地配置文件。
- **双端 Web 控制台 + JWT 鉴权**：服务端与客户端均内置 Web UI，采用账号密码登录 + HS256 JWT 鉴权与 SSE 实时状态推送。
  - **客户端控制台**：查看连接状态、管理本机转发规则、查看实时连接数与流量。
  - **服务端控制台**：查看所有在线客户端会话、心跳 RTT、监听端口与流量，并支持强制断开指定会话。
- **强加密与抗重放**：每条连接独立完成 1-RTT 双向 PSK HMAC 握手，通过 HKDF-SHA256 派生双向独立会话密钥，使用 AES-256-GCM 逐帧递增 Nonce 加密传输。
- **完整 TCP 半关闭支持**：数据通道通过空 `DATA` 帧传递 `EOF` 并调用 `CloseWrite()`，兼容依赖半关闭语义的协议与工具。

## 协议流程

### 1. 传输层握手与帧格式

每条连向服务端主端口的 TCP 连接（无论是控制连接还是数据连接）都必须先完成 1-RTT 双向 PSK 认证握手：

```text
Client                                                    Server
  | ---- [0x01][clientNonce: 32B][clientTag: 32B] ---------> |
  |      clientTag = HMAC-SHA256(psk, "frit-v2-c2s" || cN)   | 校验 clientTag
  |                                                          | 生成 serverNonce
  | <--- [0x01][serverNonce: 32B][serverTag: 32B] ---------- |
  | 校验 serverTag                                           |
  |      serverTag = HMAC-SHA256(psk, "frit-v2-s2c" || cN || sN)
```

握手成功后，双方以 `salt = clientNonce || serverNonce`、`info = "frit-v2-session-keys"` 调用 `HKDF-SHA256` 派生两组独立的 32 字节 AES-256-GCM 密钥与 4 字节 Nonce 前缀（`c2s` 与 `s2c` 方向各自独立）。

后续所有通信均按加密帧传输：

- **线格式**：`[4B 大端密文长度][AES-256-GCM 密文 + 16B Tag]`
- **Nonce**：`[4B 方向前缀][8B 大端单调递增帧序号]`（防重放、防乱序、防篡改）
- **明文帧**：`[1B 帧类型][载荷]`（最大载荷 64 KB）
  - `0x01`（`CTRL`）：UTF-8 JSON 控制消息
  - `0x02`（`DATA`）：原始 TCP 转发字节流；长度为 0 表示发送方 `EOF`（半关闭）

### 2. 控制连接生命周期（登录、动态规则与心跳）

```text
Client                                                    Server
  | ================== 完成 1-RTT 加密握手 ================== |
  | ---- CTRL: loginReq { tunnels: [...] } ----------------> | 分配 sessionId (sess_xxxx)
  |                                                          | 逐条监听 remoteIP:remotePort
  | <--- CTRL: loginRes { ok, sessionId, results: [...] } -- | （单条端口冲突不影响其余规则）
  |                                                          |
  | ---- CTRL: addTunnelReq { reqId, tunnel } -------------> | 动态开启远端监听
  | <--- CTRL: addTunnelRes { reqId, id, ok, error } ------- |
  |                                                          |
  | ---- CTRL: removeTunnelReq { reqId, id } --------------> | 关闭对应远端监听
  | <--- CTRL: removeTunnelRes { reqId, id, ok } ----------- |
  |                                                          |
  | <--- CTRL: ping { id } (每 ~30s) ----------------------- | 心跳探活并计算 RTT
  | ---- CTRL: pong { id } (5s 内回复) ---------------------> |
```

- 客户端断线后采用指数退避重连（`2s → 4s → 8s → 16s → 30s`），重连成功后重新上报全部启用中的规则，服务端分配新 `sessionId`，无客户端重名冲突。
- 服务端 5s 内未收到 `pong` 则判定失联，自动关闭该会话下所有对外监听端口。

### 3. 外部连接配对与数据转发

```text
External Peer                 Server                      Client                 Local Service
      | ---- TCP Connect -----> |                           |                          |
      |                         | 分配 taskId，挂起等待(5s)  |                          |
      |                         | -- CTRL: connectReq ----> | (经控制连接)              |
      |                         |                           |                          |
      |                         | <-- 新建 TCP + 1-RTT 握手 - |                          |
      |                         |                           | ---- TCP Connect ------> |
      |                         | <-- CTRL: connectRes ---- | (携带 sessionId/taskId)  |
      |                         |    配对成功                |                          |
      | <==== 明文 TCP 字节 ====> | <=== DATA 加密帧双向桥接 ==> | <==== 明文 TCP 字节 ====> |
      | ---- FIN (EOF) -------> | --- DATA (len=0) -------> | ---- CloseWrite() -----> |
      | <--- 剩余响应数据 ------- | <-- DATA (payload) ------ | <--- 剩余响应数据 ------- |
      | <--- CloseWrite() ----- | <-- DATA (len=0) -------- | <--- FIN (EOF) --------- |
```

- 外部连接在 5s 内未等到客户端配对时，服务端断开该外部连接并对控制连接发起一次合并探测（`ping`），探测期间拒绝新的外部连接以避免堆积超时。
- 若客户端连接本地服务失败，会立即回复 `connectRes{ok: false}`，服务端随即关闭对应的外部连接。

## 构建

需要 Go 1.26+ 与 Node.js 20+：

```bash
# 1. 构建前端（产物自动输出到 internal/web/dist）
cd web
yarn install
yarn build

# 2. 构建单文件 Go 二进制（前端静态资源自动通过 go:embed 内嵌）
cd ..
go build -o bin/frit.exe ./cmd/frit
```

Linux 交叉编译示例（PowerShell）：

```powershell
$env:GOOS="linux"; $env:GOARCH="amd64"; go build -o bin/frit ./cmd/frit
```

## 配置与运行

配置仅从 `-c` 指定的 JSON 文件读取。

### 服务端（`server.json`）

`listen` 支持 `tcp://`、`tls://`、`ws://`、`wss://`（`ws`/`wss` 支持带路径，默认 `/`）。仅当使用 `tls://` 或 `wss://` 时需要配置 `tls.certFile` 与 `tls.keyFile`；若前面挂 Nginx / Caddy 终结 HTTPS，服务端直接监听 `ws://127.0.0.1:40000/frit` 即可：

```json
{
  "listen": "tcp://0.0.0.0:40000",
  "psk": "change-this-shared-secret",
  "web": {
    "listen": "127.0.0.1:40001",
    "username": "admin",
    "password": "change-this-password"
  }
}
```

启用原生 `tls://` 或 `wss://` 示例：

```json
{
  "listen": "wss://0.0.0.0:443/frit",
  "psk": "change-this-shared-secret",
  "tls": {
    "certFile": "/path/to/fullchain.pem",
    "keyFile": "/path/to/privkey.pem"
  }
}
```

### 客户端（`client.json`）

支持在 `servers` 数组中同时配置多个服务端（兼容旧版顶层单 `server` 配置自动迁移），每个服务端可独立选择 `tcp://`、`tls://`、`ws://`、`wss://`（可选填 `tls.serverName` 与 `tls.insecure`）：

```json
{
  "web": {
    "listen": "127.0.0.1:40002",
    "username": "admin",
    "password": "change-this-password"
  },
  "servers": [
    {
      "server": "tcp://127.0.0.1:40000",
      "psk": "change-this-shared-secret",
      "enabled": true,
      "tunnels": [
        {
          "localIP": "127.0.0.1",
          "localPort": 8000,
          "remoteIP": "0.0.0.0",
          "remotePort": 8000,
          "enabled": true
        }
      ]
    }
  ]
}
```

- `web` 为可选配置；留空或不写则不启动 Web 服务。若配置 `web.listen`，则 `username` 和 `password` 必填；可选填 `jwtSecret`（不填则每次启动随机生成）。
- 启动命令：

```bash
./bin/frit.exe server -c server.json
./bin/frit.exe client -c client.json
```

## Web API 概览

除 `GET /api/info` 与 `POST /api/auth/login` 外，其余接口均需在请求头携带 `Authorization: Bearer <jwt>`（SSE 支持 `?token=<jwt>`）：

| 方法与路径 | 适用端 | 说明 |
| --- | --- | --- |
| `GET /api/info` | 双端 | 获取运行模式（`server` / `client`） |
| `POST /api/auth/login` | 双端 | 账号密码登录，签发 HS256 JWT（24h 有效） |
| `GET /api/auth/me` | 双端 | 校验当前 Token |
| `GET /api/events` | 双端 | SSE 实时推送状态与流量快照 |
| `GET /api/client/status` | 客户端 | 获取多服务端连接状态、会话 ID、流量与各服务端转发规则 |
| `POST /api/client/servers` | 客户端 | 动态新增服务端连接并持久化 |
| `PATCH /api/client/servers/{serverId}` | 客户端 | 动态修改服务端地址/PSK 或启停服务端并持久化 |
| `DELETE /api/client/servers/{serverId}` | 客户端 | 动态删除服务端连接并持久化 |
| `POST /api/client/servers/{serverId}/tunnels` | 客户端 | 在指定服务端下动态新增转发规则并持久化 |
| `PATCH /api/client/servers/{serverId}/tunnels/{id}` | 客户端 | 在指定服务端下动态修改端口或启停规则并持久化 |
| `DELETE /api/client/servers/{serverId}/tunnels/{id}` | 客户端 | 在指定服务端下动态删除转发规则并持久化 |
| `GET /api/server/status` | 服务端 | 获取所有在线客户端会话、RTT、端口与流量 |
| `DELETE /api/server/sessions/{id}` | 服务端 | 强制断开指定客户端会话 |

## 测试

```bash
go vet ./...
go test ./...
```

## Android 客户端（Kotlin + Jetpack Compose）

位于 `android/` 目录（包名 `top.withme.frit`），纯 Kotlin 实现 `frit` 加密协议与前台服务，直接通过原生 Compose UI 管理服务端地址、PSK 与动态转发规则（不启动 Web 服务）：

```bash
cd android
./gradlew testDebugUnitTest assembleDebug
```
