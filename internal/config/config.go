package config

import (
	"net"
	"os"
	"path/filepath"
	"time"
)

// Config holds runtime configuration for Printer Console.
type Config struct {
	ListenAddr         string
	DataDir            string
	DBPath             string
	MCPToken           string
	OpenBrowser        bool
	AllowLAN           bool
	LeaseTTL           time.Duration
	AuditMaxRows       int
	AuditRetentionDays int
	RFBIdleTimeout     time.Duration
}

// DefaultDataDir returns a user-writable application data directory.
func DefaultDataDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "PrinterConsole")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".printer-console")
	}
	return "data"
}

// DefaultConfig builds the default safe local-only configuration.
func DefaultConfig() Config {
	dataDir := DefaultDataDir()
	return Config{
		ListenAddr:         "127.0.0.1:8080",
		DataDir:            dataDir,
		DBPath:             filepath.Join(dataDir, "printer-console.db"),
		OpenBrowser:        true,
		AllowLAN:           false,
		LeaseTTL:           2 * time.Minute,
		AuditMaxRows:       50000,
		AuditRetentionDays: 30,
		RFBIdleTimeout:     60 * time.Second,
	}
}

// ValidateListenAddr verifies that the listen address stays bound to loopback
// unless AllowLAN is explicitly enabled.
func ValidateListenAddr(addr string, allowLAN bool) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if host == "" {
		if !allowLAN {
			host = "127.0.0.1"
		}
	} else if !allowLAN {
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", &net.AddrError{Err: "non-loopback bind requires explicit AllowLAN", Addr: addr}
		}
	}
	return net.JoinHostPort(host, port), nil
}
