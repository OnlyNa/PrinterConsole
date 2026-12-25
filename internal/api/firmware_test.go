package api_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestFirmwareCredentialAndGuard(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	vault, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := application.NewService(cfg, st, vault, log)
	defer svc.Close()
	h := api.NewServer(cfg, svc, nil, nil, log).Handler()
	call := func(method, host string, header bool, want int) string {
		req := httptest.NewRequest(method, "http://127.0.0.1/api/v1/settings/firmware-credential", strings.NewReader(`{"password":"test-value"}`))
		req.RemoteAddr = host + ":2323"
		if header {
			req.Header.Set("X-PrinterConsole-Firmware", "1")
		}
		result := httptest.NewRecorder()
		h.ServeHTTP(result, req)
		if result.Code != want || strings.Contains(result.Body.String(), "test-value") {
			t.Fatal(result.Code, result.Body.String())
		}
		return result.Body.String()
	}
	call(http.MethodPut, "192.0.2.1", true, 403)
	call(http.MethodPut, "127.0.0.1", false, 403)
	if !strings.Contains(call(http.MethodPut, "127.0.0.1", true, 200), `"pending":true`) {
		t.Fatal("not pending")
	}
	if !strings.Contains(call(http.MethodGet, "127.0.0.1", true, 200), `"saved":false`) {
		t.Fatal("unverified password saved")
	}
	if !strings.Contains(call(http.MethodDelete, "127.0.0.1", true, 200), `"pending":false`) {
		t.Fatal("not cleared")
	}
}
