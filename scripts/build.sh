#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT_DIR"

echo "==> Building frontend..."
(cd web && npm run build)

echo "==> Syncing embedded web assets..."
rm -rf internal/webui/dist
cp -r web/dist internal/webui/dist

mkdir -p dist

echo "==> Ensuring Windows icon resource..."
if [ ! -f cmd/printer-console/rsrc_windows_amd64.syso ] || [ web/public/favicon.ico -nt cmd/printer-console/rsrc_windows_amd64.syso ]; then
  go run github.com/akavel/rsrc@v0.10.2 -ico web/public/favicon.ico -o cmd/printer-console/rsrc_windows_amd64.syso
fi

echo "==> Building Windows amd64 binaries..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-H=windowsgui -s -w" -o dist/PrinterConsole-windows-amd64.exe ./cmd/printer-console
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-mcp-adapter-windows-amd64.exe ./cmd/mcp-adapter

echo "==> Building Linux amd64 binaries..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-linux-amd64 ./cmd/printer-console
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-mcp-adapter-linux-amd64 ./cmd/mcp-adapter

echo "==> Build complete:"
ls -lh dist/
