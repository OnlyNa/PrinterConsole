package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"printer-console/internal/monitor"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLatestUpdateIncludesNotesAndSize(t *testing.T) {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "windows" && runtime.GOOS != "linux") {
		t.Skip("platform has no release asset")
	}
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != releaseURL {
			t.Fatalf("unexpected request %s", r.URL)
		}
		body := `[
			{"tag_name":"v999.0.1-rc1","prerelease":true,"body":"预览版"},
			{"tag_name":"v999.0.0","body":"  第一项\n第二项\n\n**Full Changelog**: https://example.org/  ","assets":[
				{"name":"PrinterConsole-windows-amd64.exe","size":36},
				{"name":"printer-console-linux-amd64","size":36}
			]}
		]`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	info, err := latestUpdate(context.Background(), client)
	if err != nil || !info.Available || info.Latest != "v999.0.0" || info.Notes != "第一项\n第二项" || info.Size != 36 {
		t.Fatalf("unexpected release %+v: %v", info, err)
	}
}

func TestLatestUpdateMergesMultiVersionNotes(t *testing.T) {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "windows" && runtime.GOOS != "linux") {
		t.Skip("platform has no release asset")
	}
	oldVer := Version
	Version = "0.2.1"
	t.Cleanup(func() { Version = oldVer })
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		body := `[
			{"tag_name":"v0.2.4","body":"新增固件进度\n\n**Full Changelog**: https://example.org/4","assets":[
				{"name":"PrinterConsole-windows-amd64.exe","size":40},
				{"name":"printer-console-linux-amd64","size":40}
			]},
			{"tag_name":"v0.2.3","body":"修复发现连接\n\n**Full Changelog**: https://example.org/3"},
			{"tag_name":"v0.2.2","body":"## What's Changed\n\n**Full Changelog**: https://example.org/2"},
			{"tag_name":"v0.2.1","body":"旧版本不应出现"}
		]`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	info, err := latestUpdate(context.Background(), client)
	if err != nil || !info.Available || info.Latest != "v0.2.4" {
		t.Fatalf("unexpected release %+v: %v", info, err)
	}
	want := "## v0.2.4\n\n新增固件进度\n\n## v0.2.3\n\n修复发现连接"
	if info.Notes != want {
		t.Fatalf("unexpected merged notes:\ngot:  %q\nwant: %q", info.Notes, want)
	}
}

func TestCleanReleaseBodyStripsDownloadSections(t *testing.T) {
	raw := "- 新增功能 A\n\n## 下载\n\n| 平台 | 文件 |\n| --- | --- |\n| Win | exe |\n\n**Full Changelog**: https://example.org"
	if got := cleanReleaseBody(raw); got != "- 新增功能 A" {
		t.Fatalf("unexpected cleaned body: %q", got)
	}
}

func TestStripLeadingVersionHeading(t *testing.T) {
	raw := "## 0.2.9 (2026-12-25)\n\n### 🐛 问题修复\n\n- 修复固件升级"
	if got := stripLeadingVersionHeading(raw, "v0.2.9"); got != "### 🐛 问题修复\n\n- 修复固件升级" {
		t.Fatalf("unexpected stripped body: %q", got)
	}
	other := "### ✨ 新功能\n\n- 新增设备发现"
	if got := stripLeadingVersionHeading(other, "v0.2.9"); got != other {
		t.Fatalf("expected non-version heading untouched, got %q", got)
	}
}

func TestPreviewNotes(t *testing.T) {
	info := updateInfo{Current: "v0.2.1", Latest: "v0.2.3", Notes: "改进控制页\n\n**Full Changelog**: https://example.org/"}
	if got := previewNotes(info); got != "改进控制页" {
		t.Fatalf("expected release notes, got %q", got)
	}
	info.Notes = "**Full Changelog**: https://example.org/"
	if got := previewNotes(info); got != "" {
		t.Fatalf("expected empty notes when release has no body, got %q", got)
	}
}

func TestWriteUpdateProgressAndVerification(t *testing.T) {
	data := strings.Repeat("abc", 32768)
	size := int64(len(data))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	p := &updateProgress{}
	for _, input := range []string{data, data[:20], data + "x", "x" + data[1:]} {
		p.set("downloading", size)
		if p.snapshot()["downloaded"] != int64(0) {
			t.Fatal("stale download count on retry")
		}
		err := writeUpdate(io.Discard, strings.NewReader(input), size, digest, p)
		if (err == nil) != (input == data) {
			t.Fatalf("unexpected verification result for %d bytes: %v", len(input), err)
		}
		got := p.snapshot()
		if got["stage"] != "verifying" || got["downloaded"] != int64(len(input)) || got["total"] != size {
			t.Fatalf("bad progress: %v", got)
		}
	}
}

func TestInstallUpdateBesideExecutable(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "程序 目录")
	downloads := filepath.Join(root, "Downloads")
	for _, path := range []string{dir, downloads} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(downloads)
	exe := filepath.Join(dir, "Renamed Console.exe")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	const data = "new binary"
	info := updateInfo{Latest: "v1.0.0", asset: releaseAsset{
		Name: "release.exe", Size: int64(len(data)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(data))),
	}}
	requests := 0
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		files, err := filepath.Glob(filepath.Join(dir, ".printer-console-update-*"))
		if err != nil || len(files) != 1 {
			t.Fatalf("missing temporary file beside executable: %v %v", files, err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	badPath := filepath.Join(root, "missing", "console.exe")
	if err := installUpdate(t.Context(), client, info, &updateProgress{}, badPath); err == nil || requests != 0 {
		t.Fatalf("unavailable directory must stop download: requests=%d, err=%v", requests, err)
	}
	if err := installUpdate(t.Context(), client, info, &updateProgress{}, exe); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{exe: data, exe + ".previous": "old"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s: got %q, %v", path, got, err)
		}
	}
	for path, count := range map[string]int{downloads: 0, dir: 2} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != count {
			t.Fatalf("unexpected contents of %s: %v %v", path, entries, err)
		}
	}
}

func TestUpdateProgressLocalOnly(t *testing.T) {
	handler := updateHandler(nil)
	for _, peer := range []string{"127.0.0.1:1234", "192.0.2.1:1234"} {
		r := httptest.NewRequest("GET", "/api/v1/update?progress=1", nil)
		r.RemoteAddr = peer
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if peer == "192.0.2.1:1234" {
			if w.Code != http.StatusForbidden {
				t.Fatalf("unexpected HTTP %d", w.Code)
			}
			continue
		}
		var result map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result["stage"] != "idle" || result["current"] != "v"+Version {
			t.Fatalf("unexpected progress: %s", w.Body)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(exe)
		if err != nil || result["executable"] != want {
			t.Fatalf("wrong target: %v, want %s (%v)", result["executable"], want, err)
		}
	}
}

func TestUpdateServiceCacheAutoCheckAndBroadcast(t *testing.T) {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "windows" && runtime.GOOS != "linux") {
		t.Skip("platform has no release asset")
	}
	hub := monitor.NewHub()
	sub, unsub := hub.Subscribe()
	defer unsub()

	svc := newUpdateService(nil, hub, nil, nil)
	svc.client = &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		body := `[{"tag_name":"v999.0.0","body":"新功能说明","assets":[
			{"name":"PrinterConsole-windows-amd64.exe","size":42},
			{"name":"printer-console-linux-amd64","size":42}
		]}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}

	handler := svc.handler()

	// 1. Initial cached snapshot before any check
	req := httptest.NewRequest("GET", "/api/v1/update?cached=1", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cached GET failed: %d", rec.Code)
	}
	var snap updateInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Available || !snap.AutoCheck {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}

	// 2. Toggle auto_check via PATCH
	patchReq := httptest.NewRequest("PATCH", "/api/v1/update", strings.NewReader(`{"auto_check":false}`))
	patchReq.RemoteAddr = "127.0.0.1:1234"
	patchRec := httptest.NewRecorder()
	handler.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH failed: %d %s", patchRec.Code, patchRec.Body.String())
	}
	if svc.isAutoCheck() {
		t.Fatalf("expected autoCheck to be false")
	}

	// 3. checkAndCache populates cache and broadcasts update.available
	info, err := svc.checkAndCache(context.Background())
	if err != nil {
		t.Fatalf("checkAndCache: %v", err)
	}
	if !info.Available || info.Latest != "v999.0.0" || info.CheckedAt == "" {
		t.Fatalf("unexpected checkAndCache result: %+v", info)
	}

	select {
	case raw := <-sub:
		var ev monitor.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type != "update.available" {
			t.Fatalf("expected update.available, got %s", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for update.available event")
	}

	// 4. Cached GET now returns available update
	req2 := httptest.NewRequest("GET", "/api/v1/update?cached=1", nil)
	req2.RemoteAddr = "127.0.0.1:1234"
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	var snap2 updateInfo
	if err := json.Unmarshal(rec2.Body.Bytes(), &snap2); err != nil {
		t.Fatal(err)
	}
	if !snap2.Available || snap2.Latest != "v999.0.0" || snap2.AutoCheck {
		t.Fatalf("unexpected cached snapshot after check: %+v", snap2)
	}
}
