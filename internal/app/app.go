package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	mcpserver "printer-console/internal/mcp"
	"printer-console/internal/security"
	"printer-console/internal/storage"
	"printer-console/internal/webui"
)

var Version = "0.1.0"

// Runtime holds all initialized components for clean lifecycle & shutdown.
type Runtime struct {
	Config      config.Config
	Store       *storage.Store
	Secrets     *security.SecretStore
	Service     *application.Service
	HTTPServer  *http.Server
	Listener    net.Listener
	ListenURL   string
	Log         *slog.Logger
	UpdateReady <-chan string
	cancelBg    context.CancelFunc
}

// Start initializes storage, secret vault, application services, MCP handler,
// and the local HTTP/WebSocket server.
func Start(cfg config.Config, log *slog.Logger) (*Runtime, error) {
	if log == nil {
		log = slog.Default()
	}

	validAddr, err := config.ValidateListenAddr(cfg.ListenAddr, cfg.AllowLAN)
	if err != nil {
		return nil, fmt.Errorf("invalid listen address %q: %w", cfg.ListenAddr, err)
	}
	cfg.ListenAddr = validAddr

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(cfg.DataDir, "printer-console.db")
	}

	store, err := storage.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	secrets, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		_ = store.Close()
		return nil, err
	}

	if cfg.MCPToken == "" {
		revokedVal, revokedOK, _ := store.GetSetting(context.Background(), "mcp_token_revoked")
		if !(revokedOK && revokedVal == "true") {
			tok, err := secrets.Get("mcp:token")
			if err != nil {
				if !errors.Is(err, security.ErrSecretNotFound) {
					_ = store.Close()
					return nil, err
				}
				tok, err = security.GenerateRandomToken(24)
				if err != nil {
					_ = store.Close()
					return nil, err
				}
				if err := secrets.Set("mcp:token", tok); err != nil {
					_ = store.Close()
					return nil, err
				}
			}
			cfg.MCPToken = tok
		}
	}

	svc := application.NewService(cfg, store, secrets, log)
	mcpHandler := mcpserver.NewHTTPHandler(svc, cfg.MCPToken, cfg.AllowLAN, log)

	var webFS fs.FS
	if distFS, err := webui.DistFS(); err == nil {
		webFS = distFS
	}

	srv := api.NewServer(cfg, svc, mcpHandler, webFS, log)
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		svc.Close()
		_ = store.Close()
		return nil, fmt.Errorf("listen %s failed (port may already be in use by another instance): %w", cfg.ListenAddr, err)
	}

	actualAddr := ln.Addr().String()
	cfg.ListenAddr = actualAddr
	updateReady := make(chan string, 1)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	updater := newUpdateService(store, svc.MonitorHub(), log, updateReady)
	updater.start(bgCtx)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/update", security.LocalHTTPGuard(false, updater.handler()))
	mux.Handle("/", srv.Handler())
	httpSrv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	rt := &Runtime{
		Config:      cfg,
		Store:       store,
		Secrets:     secrets,
		Service:     svc,
		HTTPServer:  httpSrv,
		Listener:    ln,
		ListenURL:   "http://" + actualAddr,
		Log:         log,
		UpdateReady: updateReady,
		cancelBg:    bgCancel,
	}

	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server stopped with error", "err", err)
		}
	}()

	return rt, nil
}

func (r *Runtime) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if r.cancelBg != nil {
		r.cancelBg()
	}
	err := r.HTTPServer.Shutdown(ctx)
	r.Service.Close()
	if sErr := r.Store.Close(); sErr != nil && err == nil {
		err = sErr
	}
	return err
}
