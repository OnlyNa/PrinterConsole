# Moonraker 局域网自动发现技术文档

## 1. 协议与记录解析 (`internal/discovery/mdns.go`)

- **服务类型**：`_moonraker._tcp.local.`（UDP 5353，IPv4 组播 `224.0.0.251` / IPv6 组播 `ff02::fb`）。
- **解析记录**：`PTR`（实例名与 `TTL=0` Goodbye）、`SRV`（主机名与 HTTP 端口）、`TXT`（可选 `uuid`、`version`、`route_prefix`、`https_port`）、`A`/`AAAA`（IPv4/IPv6 地址）。
- **跨平台 Socket 处理**：
  - Windows：`mdns_sock_windows.go` 使用 `SO_REUSEADDR` 绑定 `224.0.0.0:5353`，并额外启用随机端口发送 RFC 6762 §5.4 `QU`（`0x8000` 单播响应）查询，避免被系统 `dnscache` 或浏览器占用的 `0.0.0.0:5353` 吞没响应。
  - Linux / macOS：`mdns_sock_unix.go` 使用 `SO_REUSEADDR` + `SO_REUSEPORT` 绑定 `0.0.0.0:5353`。
  - 当 `5353` 绑定受限时自动退化为临时端口主动查询，并在状态接口返回明确 `warning`，保留手动添加 IP 与网段扫描作为兜底。

## 2. Moonraker HTTP 验证 (`internal/discovery/moonraker_http.go`)

- 使用实际发现的 IP、端口与经过防注入校验的 `route_prefix` 请求 `GET /server/info`（必要时回退 `https_port`）和 `GET /machine/system_info`，**不硬编码 7125 端口**。
- HTTP `401` / `403` 识别为 `MoonrakerReachable = true`、`MoonrakerAuthRequired = true`（在线但启用认证），不会误判为离线。

## 3. 身份匹配、冲突检测与安全更新 IP (`internal/discovery/moonraker_manager.go`)

- **身份识别顺序**：`Moonraker UUID` → 唯一 `MAC Address` → 唯一 `MDNS Hostname` / `Host`。
- **重复 UUID / 克隆镜像防护**：
  - 若多个已管理设备共享相同 UUID，或原 IP 仍在线的同时新 IP 出现相同 UUID，立即标记 `identity_conflict = true` 并广播 `device.identity_conflict`，拒绝错误合并。
- **IP 变更迁移流程**：
  1. 确认原 IP 离线后，若原地址已有 `known_hosts` 信任记录，调用 `ssh.ProbeHostKeyMatches` 连接新 IP 验证 SSH 公钥指纹。
  2. 公钥完全一致才允许信任新地址、关闭旧连接、保留用户名称/分组/备注/SSH 凭据/AI 权限更新数据库，并触发有限并发的 VNC 恢复。
  3. 若公钥不一致，拒绝继承信任与控制权限，标记 `IDENTITY_CONFLICT` 与 `HOST_KEY_MISMATCH`。

## 4. 网络接口管理与后台健康检测

- `interfaces.go` 自动识别并分类 `ethernet`、`wifi`、`wsl`、`hyperv`、`docker`、`vpn`、`tun`、`loopback`，默认优先使用具备组播能力的物理局域网接口；支持用户在设置页手动指定网卡。
- 每 10 秒检查本机网卡与地址变化（如切换 Wi-Fi、启停 VPN），变化时自动重启 mDNS 监听并重新发现。
- 健康检测每 15 秒（最大并发 10）探测设备可用性，连续失败达到阈值（默认 3 次）才标记 `OFFLINE`，避免因单次 mDNS 丢包造成状态抖动。
