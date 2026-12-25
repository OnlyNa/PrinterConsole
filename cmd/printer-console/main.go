package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"printer-console/internal/app"
	"printer-console/internal/config"
)

type trayConfig struct {
	Version   string
	ListenURL string
	DataDir   string
	OnOpen    func()
	OnExit    func()
}

func main() {
	cfg := config.DefaultConfig()
	var (
		noBrowser   bool
		openOnStart bool
		noTray      bool
		showVer     bool
	)

	flag.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP/WS/MCP listen address (default 127.0.0.1:8080)")
	flag.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Data directory for SQLite and encrypted secrets")
	flag.StringVar(&cfg.MCPToken, "mcp-token", os.Getenv("PRINTER_CONSOLE_MCP_TOKEN"), "Override MCP Bearer token")
	flag.BoolVar(&cfg.AllowLAN, "allow-lan", false, "Allow non-loopback bind (use with caution)")
	flag.BoolVar(&noBrowser, "no-browser", false, "Do not automatically open the web browser on startup")
	flag.BoolVar(&openOnStart, "open-browser", false, "Automatically open the web browser even in system tray mode")
	flag.BoolVar(&noTray, "no-tray", false, "Disable system tray icon")
	flag.BoolVar(&showVer, "version", false, "Print version and exit")
	flag.Parse()

	if showVer {
		fmt.Printf("printer-console v%s (%s/%s)\n", app.Version, runtime.GOOS, runtime.GOARCH)
		return
	}

	useTray := !noTray && traySupported()
	cfg.OpenBrowser = !noBrowser && (!useTray || openOnStart)

	logWriter, closeLog := openLogWriter(cfg.DataDir)
	defer closeLog()
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelInfo}))

	rt, err := app.Start(cfg, logger)
	if err != nil {
		if existingURL, ok := probeExistingInstance(cfg.ListenAddr); ok {
			fmt.Printf("Printer Console 已在运行：%s\n", existingURL)
			if !noBrowser {
				openBrowser(existingURL)
			}
			return
		}
		logger.Error("Error starting Printer Console", "err", err)
		fmt.Fprintf(os.Stderr, "Error starting Printer Console: %v\n", err)
		if useTray {
			showErrorDialog("Printer Console 启动失败", fmt.Sprintf("无法启动服务：%v", err))
		}
		os.Exit(1)
	}

	logger.Info("Printer Console listening",
		"url", rt.ListenURL,
		"mcp_endpoint", rt.ListenURL+"/mcp",
		"data_dir", rt.Config.DataDir,
		"tray", useTray,
	)
	fmt.Printf("Printer Console v%s 正在运行：%s（关闭此窗口将停止服务）\n", app.Version, rt.ListenURL)

	if cfg.OpenBrowser {
		openBrowser(rt.ListenURL)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	exitCh := make(chan struct{})
	var exitOnce sync.Once
	triggerExit := func() {
		exitOnce.Do(func() {
			close(exitCh)
		})
	}

	trayCtx, cancelTray := context.WithCancel(context.Background())
	trayDone := make(chan struct{})
	if useTray {
		go func() {
			defer close(trayDone)
			if trayErr := runTray(trayCtx, trayConfig{
				Version:   app.Version,
				ListenURL: rt.ListenURL,
				DataDir:   rt.Config.DataDir,
				OnOpen: func() {
					openBrowser(rt.ListenURL)
				},
				OnExit: triggerExit,
			}); trayErr != nil {
				logger.Error("system tray exited with error", "err", trayErr)
			}
		}()
	} else {
		close(trayDone)
	}

	var updatedExecutable string
	select {
	case <-sigCh:
	case <-exitCh:
	case updatedExecutable = <-rt.UpdateReady:
		// Give the HTTP 202 response a moment to flush to the browser before closing the listener.
		time.Sleep(250 * time.Millisecond)
	}

	cancelTray()
	select {
	case <-trayDone:
	case <-time.After(500 * time.Millisecond):
	}

	logger.Info("Shutting down Printer Console...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutErr := rt.Shutdown(shutCtx)
	if shutErr != nil {
		logger.Error("shutdown error", "err", shutErr)
		if updatedExecutable == "" {
			os.Exit(1)
		}
	}
	if updatedExecutable != "" {
		restartArgs := ensureNoBrowserArg(os.Args[1:])
		if err := startUpdatedProcess(updatedExecutable, restartArgs); err != nil {
			logger.Error("restart after update failed", "err", err)
			if err := os.Rename(updatedExecutable+".previous", updatedExecutable); err != nil {
				logger.Error("restore previous executable failed", "err", err)
			}
			os.Exit(1)
		}
	}
}

func ensureNoBrowserArg(args []string) []string {
	for _, a := range args {
		if a == "--no-browser" || a == "-no-browser" || strings.HasPrefix(a, "--no-browser=") || strings.HasPrefix(a, "-no-browser=") {
			return append([]string(nil), args...)
		}
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, args...)
	out = append(out, "--no-browser")
	return out
}

func probeExistingInstance(listenAddr string) (string, bool) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "", false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	baseURL := "http://" + net.JoinHostPort(host, port)
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get(baseURL + "/api/v1/update?progress=1")
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadGateway {
		return "", false
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", false
	}
	if _, ok := payload["current"]; ok {
		return baseURL, true
	}
	if _, ok := payload["error"]; ok {
		// Still reachable? Confirm with /api/v1/devices.
		devResp, err := client.Get(baseURL + "/api/v1/devices")
		if err != nil {
			return "", false
		}
		defer devResp.Body.Close()
		if devResp.StatusCode == http.StatusOK {
			return baseURL, true
		}
	}
	return "", false
}

func openLogWriter(dataDir string) (io.Writer, func()) {
	if dataDir == "" {
		return os.Stderr, func() {}
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return os.Stderr, func() {}
	}
	f, err := os.OpenFile(filepath.Join(dataDir, "printer-console.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return os.Stderr, func() {}
	}
	return io.MultiWriter(os.Stderr, f), func() { _ = f.Close() }
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
