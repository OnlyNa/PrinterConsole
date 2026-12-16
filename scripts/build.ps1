$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

Write-Host "==> Building frontend..."
Push-Location web
npm run build
Pop-Location

Write-Host "==> Syncing embedded web assets..."
if (Test-Path "internal/webui/dist") {
    Remove-Item -Recurse -Force "internal/webui/dist"
}
Copy-Item -Recurse "web/dist" "internal/webui/dist"

New-Item -ItemType Directory -Force -Path "dist" | Out-Null

$env:CGO_ENABLED = "0"

Write-Host "==> Building Windows amd64 binaries..."
$env:GOOS = "windows"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w" -o "dist/PrinterConsole-windows-amd64.exe" ./cmd/printer-console
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
go build -trimpath -ldflags="-s -w" -o "dist/printer-console-mcp-adapter-windows-amd64.exe" ./cmd/mcp-adapter
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "==> Building Linux amd64 binaries..."
$env:GOOS = "linux"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w" -o "dist/printer-console-linux-amd64" ./cmd/printer-console
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
go build -trimpath -ldflags="-s -w" -o "dist/printer-console-mcp-adapter-linux-amd64" ./cmd/mcp-adapter
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Remove-Item Env:GOOS -ErrorAction SilentlyContinue
Remove-Item Env:GOARCH -ErrorAction SilentlyContinue

Write-Host "==> Build complete. Artifacts in ./dist:"
Get-ChildItem dist | Format-Table Name, Length, LastWriteTime
