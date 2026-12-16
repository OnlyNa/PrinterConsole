# 架构设计

## 1. 总体架构

```mermaid
flowchart TD
    MZ["Moonraker Zeroconf (_moonraker._tcp.local.)"] --> MDNS["mDNS Provider (internal/discovery/mdns.go)"]
    MDNS --> DM["Discovery Manager (moonraker_manager.go)"]
    W["浏览器 Vue 3 + Naive UI + noVNC"] -->|REST / WebSocket| H["HTTP / WS 接入层 (internal/api)"]
    A["外部 AI Agent"] -->|Streamable HTTP / stdio Adapter| M["MCP Server (internal/mcp)"]
    H --> S["Application Service (internal/application)"]
    M --> S
    DM --> S
    S --> D["Storage / SQLite (internal/storage)"]
    S --> C["Control Manager / Audit (internal/control, audit)"]
    S --> V["VNC Lifecycle (internal/vnc)"]
    S --> R["服务端 RFB Client (internal/rfb)"]
    H --> P["协议感知 WebSocket RFB 代理 (internal/proxy)"]
    P --> SSH["SSH Manager (internal/ssh)"]
    R --> SSH
    V --> SSH
    SSH -->|独立 SSH Direct TCP/IP Channel| X1["打印机 A x11vnc (127.0.0.1:5900)"]
    SSH -->|独立 SSH Direct TCP/IP Channel| X2["打印机 B x11vnc (127.0.0.1:5900)"]
```

## 2. Moonraker 自动发现与安全恢复时序

```mermaid
sequenceDiagram
    participant App as Printer Console
    participant DM as Discovery Manager
    participant Printer as Moonraker (_moonraker._tcp)
    participant Svc as Application Service
    participant SSH as SSH Manager
    participant VNC as VNC Manager

    App->>DM: 启动 mDNS 自动发现
    DM->>Printer: PTR 查询 _moonraker._tcp.local.
    Printer-->>DM: SRV / TXT(uuid,version) / A
    DM->>Printer: GET /server/info & /machine/system_info
    alt 首次发现新设备
        DM->>Svc: 注册为未授权发现设备 (device.discovered)
    else 同 UUID 设备 IP 变更且原 IP 已离线
        DM->>Svc: OnAddressChanged(oldHost -> newHost)
        Svc->>SSH: ProbeHostKeyMatches(newHost, 原 trusted Key)
        alt SSH 公钥一致
            Svc->>SSH: 迁移信任并断开旧连接，更新 DB
            Svc->>VNC: 有界并发自动恢复 VNC
        else SSH 公钥不匹配
            Svc-->>App: 拒绝继承信任，发出 device.identity_conflict
        end
    end
```

## 3. 分层状态机

平台独立维护 `DiscoveryState`、`NetworkState / Reachability`、`SSHState`、`VNCState`、`StreamState`、`ControlMode`：

```mermaid
stateDiagram-v2
    [*] --> UNKNOWN
    UNKNOWN --> OFFLINE: 连续健康检测失败 (>=3)
    UNKNOWN --> IDENTITY_CONFLICT: UUID冲突或IP变更后HostKey不匹配
    UNKNOWN --> HOST_KEY_UNTRUSTED: 未知 SSH 公钥
    UNKNOWN --> HOST_KEY_MISMATCH: 公钥指纹变更
    UNKNOWN --> AUTH_FAILED: SSH 认证失败
    UNKNOWN --> SSH_CONNECTED: SSH 握手成功
    OFFLINE --> SSH_CONNECTED: 健康检测恢复上线且已授权自动重连
    SSH_CONNECTED --> VNC_NOT_INSTALLED: 未安装 x11vnc
    SSH_CONNECTED --> PORT_CONFLICT: 非回环或占用冲突
    SSH_CONNECTED --> VNC_STARTING: 串行启动 x11vnc
    VNC_STARTING --> VNC_READY: ss + RFB 握手就绪
    VNC_READY --> STREAMING: 建立 WebSocket RFB 流
    STREAMING --> RECONNECTING: 网络波动（退避重连）
    RECONNECTING --> STREAMING: 恢复成功
```

## 4. 核心代码调用链

- **自动发现与 IP 迁移链**：`discovery.RealMDNSBrowser` → `discovery.MoonrakerManager.HandleMDNSEvent` → `ProbeMoonrakerHTTP` → `reconcileWithManaged` → `application.handleDiscoveredAddressChange` → `ssh.ProbeHostKeyMatches` → `scheduleAutoConnect`。
- **Web 看屏与控制链**：`api.handleVNCWebSocket` → `application.OpenWebVNCTunnel` → `ssh.DialTCP` → `proxy.BridgeSession` → `proxy.ForwardClientRFB`（校验 `control.HasSessionWriteLease`）。
- **AI 截图与操作链**：`mcp.registerTools` → `application.GetScreenshot` / `Click` → `control.AuthorizeSession` → `rfb.Manager.CaptureScreenshot` / `Click` → `kward/go-vnc` → `ssh.DialTCP`。
