.PHONY: all web embed test icon build-windows build-linux clean

all: build-windows build-linux

web:
	cd web && npm install && npm run build
	rm -rf internal/webui/dist
	cp -r web/dist internal/webui/dist

test:
	go fmt ./...
	go vet ./...
	go test -v ./...
	cd web && npm test

icon: cmd/printer-console/rsrc_windows_amd64.syso

cmd/printer-console/rsrc_windows_amd64.syso: web/public/favicon.ico
	go run github.com/akavel/rsrc@v0.10.2 -ico web/public/favicon.ico -o cmd/printer-console/rsrc_windows_amd64.syso

build-windows: web icon
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-H=windowsgui -s -w" -o dist/PrinterConsole-windows-amd64.exe ./cmd/printer-console
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-mcp-adapter-windows-amd64.exe ./cmd/mcp-adapter

build-linux: web
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-linux-amd64 ./cmd/printer-console
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/printer-console-mcp-adapter-linux-amd64 ./cmd/mcp-adapter

clean:
	rm -rf dist web/dist
