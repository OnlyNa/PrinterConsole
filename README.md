# Printer Console

局域网 3D 打印机实体屏幕集控平台（Web 多屏集控 + MCP Agent 接入），单可执行文件离线运行。

## 核心特性

- **Moonraker 局域网自动发现**：基于原生 mDNS/DNS-SD（`_moonraker._tcp.local.`）持续发现打印机，结合 Moonraker HTTP `/server/info` 校验，支持新设备一键添加、多网卡分类筛选（排除 WSL/Docker/VPN 干扰）、离线/上线健康状态恢复，以及设备 IP 变更后在校验 SSH Host Key 一致后自动迁移地址并恢复已授权 VNC 连接。
- **零外部依赖单二进制交付**：Vue 3 + Naive UI + noVNC 前端通过 Go `embed` 内嵌，纯 Go SQLite（`modernc.org/sqlite`）持久化，Windows / Linux 无需 Node.js、Python、Docker 或互联网即可运行。
- **复用 SSH Direct TCP/IP 通道**：每台打印机复用单条 SSH 连接并按会话打开独立 Direct TCP/IP Channel（`127.0.0.1:<vnc_port>`），不在本机创建易冲突的本地 VNC 监听端口，也不对外开放打印机 VNC 端口。
- **不入侵打印机业务**：不修改 Qt UI / Klipper / Moonraker，不写入 systemd 自启动，不自动执行安装。未知主机指纹及 `x11vnc` 安装均需明确人工确认。
- **服务端强制只读与统一控制租约**：WebSocket 代理内置协议感知 RFB 网关，在未持有写租约时在服务端直接丢弃 `KeyEvent` / `PointerEvent` / `ClientCutText`；支持人工优先接管、租约撤销自动释放按下按键/鼠标状态。
- **MCP 原生接入（独立服务端 RFB Client）**：在浏览器未打开时，外部 AI Agent 可通过 Streamable HTTP（`/mcp`）或 `mcp-adapter`（stdio）查询设备、获取实时 PNG 截图并携带 `frame_id` 执行经人工授权（`INTERACTIVE`）的屏幕操作。

## 快速启动

1. 直接运行编译产物：
   - Windows: 双击 `PrinterConsole-windows-amd64.exe`（或终端运行）
   - Linux: `./printer-console-linux-amd64`
2. 程序默认绑定 `127.0.0.1:8080` 并自动打开浏览器（可用 `--listen 127.0.0.1:9090` 或 `--no-browser` 调整）。
3. 在界面中添加打印机 IP、SSH 用户与认证方式（优先本地 `~/.ssh/id_ed25519` / `id_rsa` 或 SSH Agent）。
4. 首次连接时确认 SSH 主机 SHA-256 指纹；若板端未安装 `x11vnc`，在弹窗授权后再安装。
5. 总览默认只读；双击画面或点击 **控制** 打开单设备控制视图后，主动点击 **进入控制模式** 即可操作实体屏幕。

## 软件更新

在运行 PrinterConsole 的电脑上，打开「系统与 AI 设置 → 软件更新」，点击「检查更新」。有新版时，确认安装后程序会校验下载文件并重启。更新只替换可执行文件，旧文件保存在同目录的 `.previous` 文件中。

旧版用户可以在 [GitHub Releases](https://github.com/OnlyNa/PrinterConsole/releases) 下载 Windows 或 Linux 的 amd64 版本，退出旧版后替换一次可执行文件。Linux 下载后需要赋予执行权限。

推送形如 `v0.1.1` 的版本标签会触发 GitHub Actions 构建并发布正式版。

## 源码推荐阅读顺序

1. **程序入口与装配**
   - [cmd/printer-console/main.go](cmd/printer-console/main.go)：CLI 参数、日志与信号退出
   - [internal/app/app.go](internal/app/app.go)：SQLite、加密凭据库、Application Service、MCP 与 HTTP/WS 装配
   - [internal/config/config.go](internal/config/config.go)：默认本地安全配置
2. **安全、凭据与持久化**
   - [internal/security/validate.go](internal/security/validate.go)：参数校验与命令注入防护
   - [internal/security/hostkey.go](internal/security/hostkey.go)：严格 SSH Host Key 验证
   - [internal/security/secrets.go](internal/security/secrets.go)：Windows DPAPI / Unix AES-GCM 本地凭据加密存储
   - [internal/storage/sqlite.go](internal/storage/sqlite.go)：`devices` / `known_hosts` / `audit_logs` 持久化
3. **设备连接与 VNC 生命周期**
   - [internal/ssh/manager.go](internal/ssh/manager.go)：SSH 连接池、Keepalive、Direct TCP/IP 隧道
   - [internal/vnc/lifecycle.go](internal/vnc/lifecycle.go)：X11 / x11vnc 探测、串行化受控启动、RFB 握手探测
4. **画面链路与控制权隔离**
   - [internal/control/manager.go](internal/control/manager.go)：统一写控制租约、人工接管、过期与撤销回调
   - [internal/proxy/rfb_gate.go](internal/proxy/rfb_gate.go)：协议感知 RFB 上行网关（只读拦截与按键释放）
   - [internal/proxy/ws_proxy.go](internal/proxy/ws_proxy.go)：WebSocket ⇄ SSH Channel 双向桥接
5. **服务端 RFB 与 MCP 调用链**
   - [internal/rfb/client.go](internal/rfb/client.go)：基于 `kward/go-vnc` 的服务端帧缓冲、截图、坐标/帧校验与输入
   - [internal/rfb/compat.go](internal/rfb/compat.go)：RFB 3.8 `None` 安全握手兼容适配
   - [internal/application/service.go](internal/application/service.go)：Web 与 MCP 共用的统一应用服务
   - [internal/mcp/server.go](internal/mcp/server.go)：MCP Streamable HTTP 服务与工具注册
   - [cmd/mcp-adapter/main.go](cmd/mcp-adapter/main.go)：stdio 适配器（转发到运行中主服务）
6. **HTTP / WebSocket 与前端**
   - [internal/api/server.go](internal/api/server.go)：REST API、WS `/ws/v1/vnc/{device_id}`、`/ws/v1/events` 与内嵌静态资源
   - [web/src/stores/console.ts](web/src/stores/console.ts)：Pinia 状态与实时事件同步
   - [web/src/components/VncScreen.vue](web/src/components/VncScreen.vue)：noVNC 封装与指数退避重连

- **文档导航**
  - [架构设计](docs/architecture.md)
  - [Moonraker 自动发现技术文档](docs/discovery.md)
  - [协议与 API 说明](docs/protocol.md)
- [开发与构建指南](docs/development.md)
- [测试与验收报告](docs/testing.md)
- [MCP 接入配置指南](docs/mcp-integration.md)
- [MCP 工具规范](docs/mcp-tools.md)
- [AI 控制与物理安全边界](docs/ai-control-security.md)
- [第三方开源许可](THIRD_PARTY_LICENSES.md)
