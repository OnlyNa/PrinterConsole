# MCP 工具规范（已实现并验证）

以下 **18 个工具**均已在 `internal/mcp/server.go` 注册并通过 `tests/e2e_integration_test.go` 端到端测试。未实现或未验证的 P1/P2 工具仅作为后续路线图，未向客户端暴露。

## 已注册工具列表（18 个）

| Tool | 参数 | 权限要求 | 说明 |
| --- | --- | --- | --- |
| `list_devices` | 无 | 任意已认证客户端 | 列出登记设备及其 `ai_mode`、`summary_status`、`network_state`、`discovery_state`、`control_mode` |
| `get_device_status` | `device_id` | 任意已认证客户端 | 返回分层状态（Discovery / Network / SSH / VNC / Stream / ControlLease） |
| `discover_devices` | 无 | 任意已认证客户端 | 主动触发共用 `MoonrakerManager` mDNS 刷新并返回当前发现设备（不自动授权控制） |
| `list_discovered_devices` | 无 | 任意已认证客户端 | 查询共用发现服务中的未授权新设备及已匹配设备 |
| `get_discovery_status` | 无 | 任意已认证客户端 | 查询 Moonraker 自动发现服务运行状态、活跃网卡与告警 |
| `refresh_device_address` | `device_id` | 任意已认证客户端 | 主动刷新指定已管理设备的 mDNS / Moonraker 地址信息 |
| `connect_device` | `device_id` | 非 `DISABLED` | 在无浏览器情况下建立 SSH 并验证/启动受管 `x11vnc` |
| `disconnect_device` | `device_id` | 任意已认证客户端 | 释放当前 MCP 会话对该设备的 RFB 连接与租约，不影响其他观察者 |
| `get_screen_info` | `device_id` | 非 `DISABLED` | 获取当前 framebuffer 宽高与最近帧元数据 |
| `get_screenshot` | `device_id`, `format?` | 非 `DISABLED` | 触发真实 `FramebufferUpdateRequest`，返回 PNG/JPEG `ImageContent` 及 `frame_id` |
| `wait_for_screen_change` | `device_id`, `frame_id`, `timeout_ms?` | 非 `DISABLED` | 在超时范围内等待画面变化并返回最新截图与 `changed` 标记 |
| `acquire_control` | `device_id` | 必须 `ai_mode=INTERACTIVE` 且无人工占用 | 申请独占控制租约，返回 `lease_id` |
| `release_control` | `device_id`, `lease_id` | 持有租约的同会话 | 释放控制租约 |
| `click` | `device_id`, `lease_id`, `x`, `y`, `frame_id`, `button?` | `INTERACTIVE` + 有效租约 + 最新 `frame_id` | 在原始像素坐标点击；坐标越界或 `frame_id` 过期均拒绝 |
| `swipe` | `device_id`, `lease_id`, `x1`, `y1`, `x2`, `y2`, `duration_ms?`, `frame_id` | 同上 | 模拟触摸滑动，退出时确保释放按键状态 |
| `drag` | 同 `swipe` | 同上 | 拖拽操作 |
| `press_key` | `device_id`, `lease_id`, `key` | `INTERACTIVE` + 有效租约 | 发送命名按键或单 ASCII 字符按键 |
| `type_text` | `device_id`, `lease_id`, `text` | `INTERACTIVE` + 有效租约 | 输入 ASCII/Latin-1 文本；遇到不支持字符整段拒绝并返回明确错误 |

## 后续路线图（未注册）

- `get_device_logs`、`get_system_metrics`、`get_software_version`（P1）
- `restart_ui`（P2，需单独人工确认开关）
