# frit-new

极简、安全、支持动态端口转发与 Web 控制台的 TCP 内网穿透工具（Go 零第三方依赖 + React Vite 单二进制内嵌）。

## 核心特性

- **无名化设计**：取消 `client name` 与 `proxy name`，服务端自动分配 `sessionId`，规则以 `id` 与 `remoteIP:remotePort` 标识，彻底避免断线重连名冲突。
- **动态转发管理**：客户端运行期通过 Web 控制台或 REST API 实时新增、编辑、启停、删除转发规则，自动同步至服务端并原子写回 `client.json`。
- **双端 Web UI + JWT 鉴权**：服务端与客户端均内置 React + Vite 控制台（`//go:embed` 打包进单个可执行文件），采用账号密码 + HS256 JWT 鉴权与 SSE 实时推送。
- **现代加密与可靠转发**：1-RTT 双向 PSK HMAC 握手 + HKDF 会话密钥派生 + AES-256-GCM 逐帧递增 Nonce（防重放、防篡改）；完整支持 TCP 半关闭（`CloseWrite`）。

## 构建

```bash
# 1. 构建前端（产物自动输出到 internal/web/dist）
cd web
npm install
npm run build

# 2. 构建单文件 Go 二进制
cd ..
go build -o frit.exe ./cmd/frit
```

## 运行

```bash
./frit.exe server -c example.server.json
./frit.exe client -c example.client.json
```

打开浏览器访问：
- 服务端控制台：`http://127.0.0.1:40001`
- 客户端控制台：`http://127.0.0.1:40002`

## 测试

```bash
go vet ./...
go test ./...
```
