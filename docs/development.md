# 开发与构建指南

## 环境要求

- Go 1.24+（当前开发与验证使用 Go 1.27.4，无 CGO 依赖 `CGO_ENABLED=0`）
- Node.js 20+ / npm 10+（仅构建前端时需要；运行最终产物不需要 Node.js）

## 本地开发运行

1. 前端开发服务器（带 `/api`、`/ws`、`/mcp` 代理到 `127.0.0.1:8080`）：
   ```bash
   cd web
   npm install
   npm run dev
   ```
2. 后端服务：
   ```bash
   go run ./cmd/printer-console --no-browser
   ```

## 生产构建（Windows / Linux 单文件）

Windows PowerShell:
```powershell
.\scripts\build.ps1
```

Linux / macOS:
```bash
./scripts/build.sh
```

构建脚本会先编译 `web/dist`，将其同步至 `internal/webui/dist` 由 Go `embed` 内嵌，再交叉编译无 CGO 依赖的单文件产物到 `dist/`：
- `dist/PrinterConsole-windows-amd64.exe`
- `dist/printer-console-mcp-adapter-windows-amd64.exe`
- `dist/printer-console-linux-amd64`
- `dist/printer-console-mcp-adapter-linux-amd64`

## 常用命令行参数

`PrinterConsole`:
- `--listen 127.0.0.1:8080`：修改监听地址与端口
- `--data-dir <path>`：自定义 SQLite 与加密凭据存储目录
- `--mcp-token <token>`：指定 MCP Bearer Token
- `--no-browser`：启动时不自动打开浏览器
- `--allow-lan`：显式允许非回环地址监听（默认关闭，仅建议受控内网使用）

`printer-console-mcp-adapter`:
- `--url http://127.0.0.1:8080/mcp`：主服务 MCP 地址
- `--token <token>`：Bearer Token（未传时自动读取 `PRINTER_CONSOLE_MCP_TOKEN` 或本地 `secrets.enc`）
- `--client-id <name>`：写入审计日志的客户端标识
