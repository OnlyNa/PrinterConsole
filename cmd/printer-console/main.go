package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"printer-console/internal/app"
	"printer-console/internal/config"
)

func main() {
	cfg := config.DefaultConfig()
	var (
		noBrowser bool
		showVer   bool
	)

	flag.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP/WS/MCP listen address (default 127.0.0.1:8080)")
	flag.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "Data directory for SQLite and encrypted secrets")
	flag.StringVar(&cfg.MCPToken, "mcp-token", os.Getenv("PRINTER_CONSOLE_MCP_TOKEN"), "Override MCP Bearer token")
	flag.BoolVar(&cfg.AllowLAN, "allow-lan", false, "Allow non-loopback bind (use with caution)")
	flag.BoolVar(&noBrowser, "no-browser", false, "Do not automatically open the web browser on startup")
	flag.BoolVar(&showVer, "version", false, "Print version and exit")
	flag.Parse()

	if showVer {
		fmt.Printf("printer-console v%s (%s/%s)\n", app.Version, runtime.GOOS, runtime.GOARCH)
		return
	}

	cfg.OpenBrowser = !noBrowser
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	rt, err := app.Start(cfg, logger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error starting Printer Console: %v\n", err)
		os.Exit(1)
	}

	logger.Info("Printer Console listening",
		"url", rt.ListenURL,
		"mcp_endpoint", rt.ListenURL+"/mcp",
		"data_dir", rt.Config.DataDir,
	)

	if cfg.OpenBrowser {
		openBrowser(rt.ListenURL)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	var updatedExecutable string
	select {
	case <-sigCh:
	case updatedExecutable = <-rt.UpdateReady:
	}

	logger.Info("Shutting down Printer Console...")
	shutCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := rt.Shutdown(shutCtx); err != nil {
		logger.Error("shutdown error", "err", err)
		os.Exit(1)
	}
	if updatedExecutable != "" {
		cmd := exec.Command(updatedExecutable, os.Args[1:]...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			logger.Error("restart after update failed", "err", err)
			if err := os.Rename(updatedExecutable+".previous", updatedExecutable); err != nil {
				logger.Error("restore previous executable failed", "err", err)
			}
			os.Exit(1)
		}
	}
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
