package application

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestTarGzipToZipAndRecentFilter(t *testing.T) {
	var tarGzBuf bytes.Buffer
	gzw := gzip.NewWriter(&tarGzBuf)
	tw := tar.NewWriter(gzw)

	addFile := func(name, content string) {
		hdr := &tar.Header{
			Name:    name,
			Mode:    0644,
			Size:    int64(len(content)),
			ModTime: time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	addFile("config/moonraker.conf", "[server]\nport: 7125\n")
	addFile("logs/klippy.log", "klipper active log\n")
	addFile("logs/klippy.log.1", "old rotated log\n")
	addFile("logs/ai_errors/err_0.jpg", "jpeg-bytes")
	addFile("logs/print_logs/anisotouch_2026-12-15.log", "print job log\n")
	addFile("sk3-ota/release_info.json", `{"version":"1.2.3"}`)
	addFile("../../etc/passwd", "should-be-skipped")
	_ = tw.Close()
	_ = gzw.Close()

	var zipOut bytes.Buffer
	count, err := tarGzipToZip(bytes.NewReader(tarGzBuf.Bytes()), &zipOut, "recent")
	if err != nil {
		t.Fatalf("tarGzipToZip failed: %v", err)
	}
	if count != 4 {
		t.Fatalf("expected 4 entries in recent scope (skipping rotated, ai_errors, and traversal), got %d", count)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipOut.Bytes()), int64(zipOut.Len()))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"config/moonraker.conf", "logs/klippy.log", "logs/print_logs/anisotouch_2026-12-15.log", "sk3-ota/release_info.json"} {
		if !names[want] {
			t.Fatalf("missing %s in zip entries %v", want, names)
		}
	}
	if names["logs/klippy.log.1"] || names["logs/ai_errors/err_0.jpg"] || names["../../etc/passwd"] {
		t.Fatalf("unexpected excluded/unsafe entry in zip: %v", names)
	}
}

func TestExportLogsViaMoonrakerHTTPFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/files/list":
			root := r.URL.Query().Get("root")
			w.Header().Set("Content-Type", "application/json")
			if root == "logs" {
				_, _ = w.Write([]byte(`{"result":[{"path":"klippy.log","size":11,"modified":1700000000},{"path":"print_logs/anisotouch_2026-12-15.log","size":9,"modified":1700000000}]}`))
				return
			}
			if root == "config" {
				_, _ = w.Write([]byte(`{"result":[{"path":"printer.cfg","size":10,"modified":1700000000}]}`))
				return
			}
		case "/server/files/logs/klippy.log":
			_, _ = w.Write([]byte("klippy-body"))
			return
		case "/server/files/logs/print_logs/anisotouch_2026-12-15.log":
			_, _ = w.Write([]byte("touch-log"))
			return
		case "/server/files/config/printer.cfg":
			_, _ = w.Write([]byte("[printer]\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	_, portStr, _ := net.SplitHostPort(u.Host)
	_, _ = strconv.Atoi(portStr)

	var buf bytes.Buffer
	count, err := exportLogsViaMoonrakerHTTP(context.Background(), srv.URL, "full", &buf)
	if err != nil {
		t.Fatalf("http export failed: %v", err)
	}
	if count != 3 {
		t.Fatalf("expected 3 archived files, got %d", count)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 3 {
		t.Fatalf("expected 3 files in zip, got %d", len(zr.File))
	}
}
