package api_test

import (
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestEmbeddedStaticCachingAndGzip(t *testing.T) {
	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.DBPath = ":memory:"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sec, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.NewService(cfg, st, sec, log)
	defer svc.Close()

	largeJS := strings.Repeat("console.log('printer-console-bundle');\n", 120)
	webFS := fstest.MapFS{
		"index.html":           &fstest.MapFile{Data: []byte("<!doctype html><html><body>app</body></html>")},
		"assets/app-abc123.js": &fstest.MapFile{Data: []byte(largeJS)},
	}

	handler := api.NewServer(cfg, svc, nil, webFS, log).Handler()

	// 1. Hashed asset returns immutable Cache-Control, ETag, and gzip body when accepted.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/assets/app-abc123.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("expected immutable Cache-Control, got %q", cc)
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", ce)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header")
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	decompressed, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decompressed) != largeJS {
		t.Fatalf("decompressed mismatch: err=%v len=%d", err, len(decompressed))
	}

	// 2. Conditional GET with matching ETag returns 304 Not Modified with empty body.
	req304 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/assets/app-abc123.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304, got %d bytes", rec304.Body.Len())
	}

	// 3. SPA index fallback returns no-cache + ETag.
	reqIndex := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/settings", nil)
	recIndex := httptest.NewRecorder()
	handler.ServeHTTP(recIndex, reqIndex)
	if recIndex.Code != http.StatusOK {
		t.Fatalf("expected 200 for SPA fallback, got %d", recIndex.Code)
	}
	if cc := recIndex.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("expected Cache-Control: no-cache on index.html, got %q", cc)
	}
	if !strings.Contains(recIndex.Body.String(), "<body>app</body>") {
		t.Fatalf("unexpected index fallback body: %q", recIndex.Body.String())
	}
}
