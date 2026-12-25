# Printer Console

局域网 3D 打印机实体屏幕集控平台（Web 多屏集控 + MCP Agent 接入），单可执行文件离线运行。

## 核心特性

- **Moonraker 局域网自动发现**：基于原生 mDNS/DNS-SD（`_moonraker._tcp.local.`）持续发现打印机，结合 Moonraker HTTP `/server/info` 校验，支持新设备一键添加、多网卡分类筛选（排除 WSL/Docker/VPN 干扰）、离线/上线健康状态恢复，以及设备 IP 变更后在校验 SSH Host Key 一致后自动迁移地址并恢复已授权 VNC 连接。
- **零外部依赖单二进制交付**：Vue 3 + Naive UI + noVNC 前端通过 Go `embed` 内嵌，纯 Go SQLite（`modernc.org/sqlite`）持久化，Windows / Linux 无需 Node.js、Python、Docker 或互联网即可运行。
- **复用 SSH Direct TCP/IP 通道**：每台打印机复用单条 SSH 连接并按会话打开独立 Direct TCP/IP Channel（`127.0.0.1:<vnc_port>`），不在本机创建易冲突的本地 VNC 监听端口，也不对外开放打印机 VNC 端口。
- **日常远程管理**：不修改 Qt UI / Klipper / Moonraker，不写入 systemd 自启动。固件升级需在本机明确确认，随后调用固件包自带的安装器。未知主机指纹及 `x11vnc` 安装均需明确人工确认。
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

## 批量升级 SK3 固件

1. 在运行 PrinterConsole 的电脑上打开「设备与日志」，勾选已信任 SSH 指纹的打印机，点击「批量升级固件」。
2. 选择可信的原始 `.fibrepack` 文件。首次输入固件安装密码并点击「使用此密码」。组件校验通过后，程序将密码存入本地加密凭据库。可在「系统与 AI 设置 → 全局默认凭据」修改或清除。SSH 账户密码与安装密码分开保存。
3. 点击「预检设备」，核对设备清单、硬件、目标版本和操作方向。**默认全部并发、允许同版本重刷、允许降级、成功后自动重启**。如需限制网络占用，填写并发台数，留空或 0 表示全部。版本取自包内发布信息，文件名第五段只用于展示构建号。重刷和降级前请备份数据，确认旧版本与当前硬件、配置和数据库兼容。
4. 点击「确认升级」一次。只处理列表中可执行的设备，提交后再次检查设备状态。上传时请勿再从屏幕或其他客户端发起打印、维护或升级。安装期间请勿断电。
5. 从「升级记录」查看每台设备的阶段日志。关闭浏览器不影响后台运行。安装开始后无法取消。SSH 中断或程序退出后，已启动的安装器独立运行。重新打开程序会恢复监控，未启动或中断的任务需重新预检和确认。程序离线期间不会下发新的重启指令。

支持带完整安装器、机型配置和硬件要求的 FS3 / FS3 PRO 普通整包，暂不支持工厂包。设备需有 anisoprint 账户、免交互 sudo 权限、Python 3、systemd 用户会话、X11 和可用的本机打印机 API。状态缺失、设备占用、硬件不兼容、指纹未信任或暂存目录异常时会跳过。相同版本也必须验证本次安装日志和重启，SHA256 校验只能确认传输一致性。安装器沿用原生参数接口，设备端有权限查看进程参数的用户可能看到安装密码。

上传进度基于传输字节，安装进度根据安装日志估算。20 分钟内未确认安装结束，或 5 分钟内未通过重启验证时，点击「复核」核对设备状态。超时不代表设备已停止安装。失败设备不自动重刷或自动重启。需要时检查设备日志 `~/printer_data/logs/fibreseek_install.log`。本地缓存的固件包在程序启动时清理超过 7 天的副本，原始文件不受影响。

## 软件更新

在运行 PrinterConsole 的电脑上，打开「系统与 AI 设置 → 软件更新」，点击「检查更新」。确认界面上的程序路径后点击「安装」。新版会直接下载到当前运行的可执行文件所在目录，校验通过后原位替换并重启，旧文件保留为同目录的 `.previous` 备份。目录不可写时会提示错误。

如果程序路径指向系统下载目录，请先退出该实例，再从希望长期使用的目录启动 PrinterConsole。已有实例运行时，双击另一份程序会复用原实例。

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
