package application

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"printer-console/internal/device"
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

func TestMoonrakerBaseURLRoutePrefix(t *testing.T) {
	dev := &device.Device{
		Host:                 "192.168.1.50",
		MoonrakerPort:        7125,
		MoonrakerRoutePrefix: "printer2",
	}
	got := moonrakerBaseURL(dev)
	if got != "http://192.168.1.50:7125/printer2" {
		t.Fatalf("expected http://192.168.1.50:7125/printer2, got %q", got)
	}
}

func TestFetchMoonrakerLogTailRangeAndBoundedStream(t *testing.T) {
	// 1. Server supporting Range requests (206 Partial Content)
	rangeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Range"); got != "bytes=-4096" {
			t.Fatalf("expected Range header bytes=-4096, got %q", got)
		}
		var sb strings.Builder
		for i := 1; i <= 250; i++ {
			fmt.Fprintf(&sb, "line-%03d\n", i)
		}
		body := sb.String()
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 100-%d/%d", 100+len(body)-1, 100+len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(body))
	}))
	defer rangeSrv.Close()

	res, err := fetchMoonrakerLogTail(context.Background(), rangeSrv.URL, "klippy.log", 180, 4096)
	if err != nil {
		t.Fatalf("fetchMoonrakerLogTail 206 failed: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("expected Truncated=true for partial range response")
	}
	if res.LinesReturned != 180 {
		t.Fatalf("expected 180 lines returned, got %d", res.LinesReturned)
	}
	if !strings.HasPrefix(res.Content, "line-071\n") || !strings.HasSuffix(res.Content, "line-250") {
		t.Fatalf("unexpected tail content slice: %q", res.Content[:minInt(32, len(res.Content))])
	}

	// 2. Server ignoring Range (returns 200 OK with large stream > maxBytes)
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		payload := strings.Repeat("A123456789\n", 1200) // ~13.2 KB > 4096 bytes
		_, _ = w.Write([]byte(payload))
	}))
	defer bigSrv.Close()

	res2, err := fetchMoonrakerLogTail(context.Background(), bigSrv.URL, "moonraker.log", 100, 4096)
	if err != nil {
		t.Fatalf("fetchMoonrakerLogTail 200 bounded failed: %v", err)
	}
	if !res2.Truncated {
		t.Fatalf("expected Truncated=true when 200 OK stream exceeds maxBytes")
	}
	if res2.LinesReturned > 100 || res2.LinesReturned == 0 {
		t.Fatalf("expected 1..100 lines, got %d", res2.LinesReturned)
	}
}

func TestPreviewDeviceLogFileRejectsPathTraversal(t *testing.T) {
	svc := &Service{}
	if _, err := svc.PreviewDeviceLogFile(context.Background(), "dev-1", "../etc/passwd", 100, 4096); err == nil {
		t.Fatal("expected error for path traversal in PreviewDeviceLogFile")
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
