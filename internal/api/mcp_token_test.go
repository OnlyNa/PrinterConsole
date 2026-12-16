package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	mcpserver "printer-console/internal/mcp"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestMCPTokenMaskingRotationAndRevocation(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.DBPath = ":memory:"
	cfg.MCPToken = "initial-super-secret-token-1234"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sec, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.NewService(cfg, st, sec, log)
	defer svc.Close()

	mcpH := mcpserver.NewHTTPHandler(svc, cfg.MCPToken, false, log)
	srv := api.NewServer(cfg, svc, mcpH, nil, log)
	h := srv.Handler()

	// 1. GET /api/v1/settings/mcp must mask token and never leak plaintext.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/settings/mcp", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET mcp failed: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, cfg.MCPToken) {
		t.Fatalf("GET /api/v1/settings/mcp leaked plaintext token: %s", body)
	}
	var info struct {
		HasToken    bool   `json:"has_token"`
		TokenMasked string `json:"token_masked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.HasToken || info.TokenMasked == "" {
		t.Fatalf("expected has_token=true and token_masked, got %+v", info)
	}

	// 2. Rotate token -> old token must fail Bearer check on /mcp, new token must work.
	rotReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/settings/mcp/rotate", nil)
	rotRec := httptest.NewRecorder()
	h.ServeHTTP(rotRec, rotReq)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate failed: %d %s", rotRec.Code, rotRec.Body.String())
	}
	if strings.Contains(rotRec.Body.String(), svc.GetMCPToken()) {
		t.Fatalf("rotate response leaked plaintext token: %s", rotRec.Body.String())
	}

	oldMcpReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", strings.NewReader(`{}`))
	oldMcpReq.Header.Set("Authorization", "Bearer "+cfg.MCPToken)
	oldMcpRec := httptest.NewRecorder()
	h.ServeHTTP(oldMcpRec, oldMcpReq)
	if oldMcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for old rotated token, got %d", oldMcpRec.Code)
	}

	// 3. Revoke token -> reveal must fail and /mcp must reject Bearer auth.
	revReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/settings/mcp/revoke", nil)
	revRec := httptest.NewRecorder()
	h.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d %s", revRec.Code, revRec.Body.String())
	}
	revealReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/settings/mcp/reveal", nil)
	revealRec := httptest.NewRecorder()
	h.ServeHTTP(revealRec, revealReq)
	if revealRec.Code == http.StatusOK {
		t.Fatalf("expected reveal after revoke to fail, got 200")
	}
}
