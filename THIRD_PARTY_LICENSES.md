# Third-Party Licenses

Printer Console embeds or links the following open-source components:

## Go Backend Dependencies (`go.mod`)

| Module | License | Purpose |
| --- | --- | --- |
| `golang.org/x/crypto` | BSD-3-Clause | SSH client, key parsing, `known_hosts` |
| `golang.org/x/sys` | BSD-3-Clause | OS primitives & Windows DPAPI / OpenSSH agent pipe |
| `github.com/gorilla/websocket` | BSD-2-Clause | WebSocket transport for VNC proxy and live events |
| `modernc.org/sqlite` | BSD-3-Clause | Pure-Go CGO-free SQLite database driver |
| `github.com/modelcontextprotocol/go-sdk` | MIT | Official Go MCP SDK (Streamable HTTP & Stdio) |
| `github.com/kward/go-vnc` | MIT | RFC 6143 RFB protocol client |
| `github.com/miekg/dns` | BSD-3-Clause | DNS / mDNS packet encoding & parsing |
| `golang.org/x/net` | BSD-3-Clause | IPv4 / IPv6 multicast PacketConn |
| `github.com/google/uuid` | BSD-3-Clause | Unique ID generation for devices, leases, sessions |

## Frontend Dependencies (`web/package.json`)

| Package | License | Purpose |
| --- | --- | --- |
| `@novnc/novnc` | MPL-2.0 | Browser HTML5 VNC / RFB client |
| `vue` | MIT | Reactive UI framework |
| `pinia` | MIT | State management |
| `naive-ui` | MIT | Desktop-density UI component library |
