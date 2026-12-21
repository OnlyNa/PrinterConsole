# 协议与 HTTP / WebSocket API 说明

## 1. RFB 协议感知 WebSocket 代理 (`internal/proxy`)

`noVNC` 的 `rfb.viewOnly = true` 仅在浏览器端生效。为防止恶意客户端绕过前端直接向 `WS /ws/v1/vnc/{device_id}` 发送 RFB 输入字节，后端采用协议感知上行网关：

- **Server → Client**：透传服务器帧数据，并在握手前 16 字节旁路观察是否为 RFB 3.3 + VNCAuth。
- **Client → Server**：按 RFC 6143 状态机解析客户端握手与每条客户端消息：
  - `0 SetPixelFormat`、`2 SetEncodings`、`3 FramebufferUpdateRequest`、`150 EnableContinuousUpdates`、`248 ClientFence`：只读与可写会话均放行。
  - `4 KeyEvent`、`5 PointerEvent`、`6 ClientCutText`、`251 SetDesktopSize`、`255 QEMUExtendedKeyEvent`：仅当当前 WebSocket `session_id` 持有 `ControlManager` 的有效写租约时放行；只读会话发送的输入消息会被服务端直接丢弃并记日志。
  - 其他未识别 opcode：立即关闭连接（Fail-Closed）。
- **按下状态追踪**：`InputTracker` 记录当前会话按下的 `keysym` 与 `buttonMask`。当租约释放、过期、被人工接管或连接断开时，服务端主动向 `x11vnc` 补发 `KeyEvent(down=0)` 与 `PointerEvent(mask=0)`，防止粘滞按键。

## 2. 服务端 RFB Client 兼容处理 (`internal/rfb/compat.go`)

`github.com/kward/go-vnc` 在协商 RFB 3.8 且使用 `None (1)` 安全类型时会跳过读取 4 字节 `SecurityResult`，而 `x11vnc` 等符合 RFC 6143 §7.1.3 的服务端在 RFB 3.8 下仍会发送 4 字节 `SecurityResult`。`rfb38CompatConn` 在握手阶段消费该 4 字节确认包，使客户端同时兼容 RFB 3.3 与 RFB 3.8。

## 3. HTTP / WebSocket 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/v1/health` | 健康检查 |
| `GET` | `/api/v1/devices` | 获取设备列表与分层状态 |
| `POST` | `/api/v1/devices` | 新增设备 |
| `GET/PUT/DELETE` | `/api/v1/devices/{id}` | 查询 / 更新 / 删除设备（删除会立即断开所有连接并取消租约） |
| `POST` | `/api/v1/devices/{id}/test` | 探测 TCP / SSH 指纹与认证 / X11 / x11vnc 状态 |
| `POST` | `/api/v1/devices/{id}/connect` | 建立 SSH 并确认或启动受管 x11vnc |
| `POST` | `/api/v1/devices/{id}/disconnect` | 断开本会话或设备连接 |
| `GET` | `/api/v1/devices/{id}/vnc/status` | 获取远端 X11 / x11vnc 详情 |
| `POST` | `/api/v1/devices/{id}/vnc/install` | 经人工明确授权安装 `x11vnc` |
| `POST` | `/api/v1/devices/{id}/vnc/start` | 启动受管 `x11vnc` |
| `POST` | `/api/v1/devices/{id}/vnc/stop` | 仅停止本平台启动的 `x11vnc` PID |
| `GET` | `/api/v1/devices/{id}/screen/info` | 查询当前 framebuffer 尺寸 |
| `GET` | `/api/v1/devices/{id}/screen/screenshot` | 服务端截图（支持 `?format=png|jpeg&download=1`） |
| `POST` | `/api/v1/devices/{id}/control/acquire` | 申请（或人工抢占）控制租约 |
| `POST` | `/api/v1/devices/{id}/control/release` | 释放当前会话控制租约 |
| `POST` | `/api/v1/devices/{id}/control/revoke` | 强制撤销当前控制租约 |
| `GET/POST/DELETE` | `/api/v1/ssh/known-hosts` | 查询 / 信任（`/trust`）/ 删除 SSH 主机指纹 |
| `GET` | `/api/v1/discovery/status` | 获取 Moonraker mDNS 自动发现运行状态与网卡统计 |
| `GET` | `/api/v1/discovery/devices` | 获取当前发现的 Moonraker 设备列表 |
| `GET` | `/api/v1/discovery/interfaces` | 枚举本地网络接口及物理/虚拟网卡分类 |
| `POST` | `/api/v1/discovery/refresh` | 手动触发一次 Moonraker mDNS 主动刷新 |
| `GET/PUT` | `/api/v1/discovery/config` | 查询 / 保存自动发现与健康检测配置 |
| `POST` | `/api/v1/discovery/devices/{discovery_id}/authorize` | 将新发现设备导入已管理列表（默认 `READ_ONLY`） |
| `POST` | `/api/v1/devices/{id}/refresh-address` | 刷新指定设备网络地址与 Moonraker 元数据 |
| `GET` | `/api/v1/discovery/subnets` | 获取本机可扫描 IPv4 网段 |
| `POST` | `/api/v1/discovery/scan` | 发起限定范围 CIDR 扫描（最大 `/22`） |
| `GET/DELETE` | `/api/v1/discovery/{task_id}` | 查询扫描进度 / 取消扫描 |
| `GET` | `/api/v1/audit` | 查询脱敏后的操作与 AI 审计日志 |
| `GET` | `/api/v1/settings/mcp` | 获取本机 MCP Endpoint 与 Bearer Token |
| `WS` | `/ws/v1/vnc/{device_id}` | noVNC 二进制 RFB 代理通道 |
| `WS` | `/ws/v1/devices/{id}/terminal` | 交互式 SSH PTY 终端通道（下行 `BinaryMessage` 透传原始 PTY 字节流，`TextMessage` JSON 传输 `ready`/`exit`/`error`；上行支持 JSON `input`/`resize` 或 `BinaryMessage` 输入） |
| `WS` | `/ws/v1/events` | 实时推送 `device.status`、`discovery.started/completed/error`、`device.discovered/address_changed/identity_conflict/online/offline` |
| `POST/GET/DELETE` | `/mcp` | MCP Streamable HTTP 端点（需 `Authorization: Bearer`） |
