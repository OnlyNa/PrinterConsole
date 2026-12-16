# 测试与验收说明

## 1. 自动化测试命令

### Go 后端与集成测试
```bash
go fmt ./...
go vet ./...
go test -v ./...
```
> 注：Windows 环境当前以 `CGO_ENABLED=0` 运行且未安装 `gcc`；`-race` 检测需在安装有 CGO 工具链的 Linux 或 Windows MinGW 环境执行。

### 前端类型检查、单元测试与生产构建
```bash
cd web
npm run build
npm test
```

## 2. 验证范围区分

为保证报告客观真实，严格区分以下三类验证层级：

1. **已真实执行并通过的单元测试与集成测试**：
   - 安全与输入校验（命令注入拦截、DPAPI/AES-GCM 静态加密、HostKey 未知/变更拒绝、DNS Rebinding/Origin 拦截）：`internal/security/security_test.go`
   - SQLite 设备持久化、v1→v2 增量迁移、known_hosts、审计日志及裁剪：`internal/storage/sqlite_test.go`
   - Control Manager 租约互斥、`READ_ONLY` 拒绝、人工接管抢占、过期与会话绑定：`internal/control/manager_test.go`
   - VNC 生命周期（未安装时不自动 apt、显式授权传 stdin 密码、外部监听端口冲突识别、仅停止受管 PID 不执行 `pkill`）：`internal/vnc/lifecycle_test.go`
   - 协议感知 RFB 网关（模拟绕过前端直接发送 `KeyEvent`/`PointerEvent`/`ClientCutText` 被服务端丢弃、撤销后释放按下按键、未知 opcode 断开）：`internal/proxy/rfb_gate_test.go`
   - 服务端 RFB Client（Real RFC 6143 3.8 服务端对接、PNG 像素解码校验、越界坐标拒绝、`frame_id` 过期拒绝、不支持 Unicode 字符拒绝、画面变化检测）：`internal/rfb/client_test.go`
   - Moonraker 自动发现（HTTP `/server/info` 与 `401` 认证区分、物理/虚拟网卡分类、mDNS 线协议解析与 Goodbye、实网 UDP mDNS/QU 收发、重复公告去重、UUID 冲突拦截、3 次失败离线与恢复）：`internal/discovery/moonraker_test.go`、`internal/discovery/scanner_test.go`
   - 端到端全链路集成测试（真实进程内 SSH Server + `direct-tcpip` + RFC 6143 VNC Server + HTTP/WS 代理 + MCP 18 个工具 + Moonraker 发现授权与防劫持 IP 迁移）：`tests/e2e_integration_test.go`
   - 前端 Pinia 状态与构建：`web/src/__tests__/console.spec.ts` + `vue-tsc --noEmit` + `vite build`
2. **模拟/真实浏览器界面检查**：
   - 使用真实构建后的单可执行文件启动本地服务，通过浏览器检查多窗口尺寸响应式布局、发现设置页、状态统计与离线零 CDN 资源。
3. **真实物理打印机硬件待验收项**：
   - 由于当前开发环境中无真实 SK3 物理打印机接入，真实 Moonraker 打印机跨路由器/交换机组播发现、Wi-Fi/VPN 热切换现网表现、板端 `x11vnc -noxdamage` CPU/内存开销与物理触控响应延迟保留为现场待验收项。
