# MCP 接入指南

Printer Console 默认在 `http://127.0.0.1:8080/mcp` 提供标准 **MCP Streamable HTTP** 接口，并随发布包提供 `printer-console-mcp-adapter` 作为 **stdio 适配器**（转发至运行中的主服务，避免双开 SQLite 或控制权冲突）。

## 1. 获取认证 Token

启动 `Printer Console` 后，进入 Web 界面 **MCP 与设置** 页面即可查看并复制当前本机生成的 `Bearer Token`（也可通过 `--mcp-token` 或环境变量 `PRINTER_CONSOLE_MCP_TOKEN` 覆盖）。

## 2. Streamable HTTP 客户端配置示例

### Claude Code / 支持 Streamable HTTP 的 MCP 客户端
```json
{
  "mcpServers": {
    "printer-console": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer <YOUR_MCP_TOKEN>"
      }
    }
  }
}
```

### Stdio 适配器配置（适用于仅支持 stdio 的客户端）
```json
{
  "mcpServers": {
    "printer-console": {
      "command": "C:/path/to/printer-console-mcp-adapter-windows-amd64.exe",
      "args": [
        "--url", "http://127.0.0.1:8080/mcp",
        "--client-id", "claude-desktop"
      ],
      "env": {
        "PRINTER_CONSOLE_MCP_TOKEN": "<YOUR_MCP_TOKEN>"
      }
    }
  }
}
```

## 3. 安全提示

- 即使绑定在 `127.0.0.1`，`/mcp` 仍强制校验 `Host`、`Origin` 与 `Authorization: Bearer <token>`。
- 本平台不主动上传截图到任何云端；但当外部 AI 客户端将 `get_screenshot` 返回的图像发送给其对接的大模型服务时，屏幕画面内容将经过该模型服务商处理。涉及敏感信息或未授权设备时请保持设备 AI 权限为 `READ_ONLY` 或 `DISABLED`。
