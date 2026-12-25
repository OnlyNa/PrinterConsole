package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"printer-console/internal/monitor"
	"printer-console/internal/storage"
)

const repoURL = "https://api.github.com/repos/OnlyNa/PrinterConsole"
const releaseURL = repoURL + "/releases?per_page=20"
const maxUpdateSize = 128 << 20
const maxExpandedReleases = 5
const (
	updateAutoCheckKey  = "update.auto_check"
	updateStartupDelay  = 30 * time.Second
	updateCheckInterval = 6 * time.Hour
)

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type releaseAsset struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type githubRelease struct {
	Tag        string         `json:"tag_name"`
	Body       string         `json:"body"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}

type updateInfo struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Notes     string `json:"notes"`
	Size      int64  `json:"size"`
	CheckedAt string `json:"checked_at,omitempty"`
	AutoCheck bool   `json:"auto_check"`
	asset     releaseAsset
}

func parseSemver(tag string) ([3]uint64, bool) {
	var parts [3]uint64
	m := releaseTag.FindStringSubmatch(tag)
	if m == nil {
		return parts, false
	}
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return parts, false
		}
		parts[i] = v
	}
	return parts, true
}

func compareSemver(a, b string) (int, bool) {
	va, okA := parseSemver(a)
	vb, okB := parseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1, true
		}
		if va[i] > vb[i] {
			return 1, true
		}
	}
	return 0, true
}

func cleanReleaseBody(body string) string {
	if before, _, found := strings.Cut(body, "**Full Changelog**:"); found {
		body = before
	}
	body = stripDownloadSections(body)
	body = strings.TrimSpace(body)
	if body == "" || body == "## What's Changed" {
		return ""
	}
	return body
}

// stripLeadingVersionHeading removes a redundant "## 0.2.9 (2026-12-25)" line
// at the start of a release body when mergeReleaseNotes already adds "## v0.2.9".
func stripLeadingVersionHeading(body, tag string) string {
	ver := strings.TrimPrefix(tag, "v")
	lines := strings.SplitN(body, "\n", 2)
	if len(lines) == 0 {
		return body
	}
	first := strings.TrimSpace(lines[0])
	if strings.HasPrefix(first, "## ") && (strings.HasPrefix(first[3:], ver) || strings.HasPrefix(first[3:], tag)) {
		if len(lines) == 1 {
			return ""
		}
		return strings.TrimSpace(lines[1])
	}
	return body
}

// stripDownloadSections removes "## 下载" / "### Downloads" sections intended for GitHub Release web visitors.
func stripDownloadSections(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	skipLevel := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if level, title, ok := parseMarkdownHeading(trimmed); ok {
			if skipLevel > 0 {
				if level <= skipLevel {
					skipLevel = 0
				} else {
					continue
				}
			}
			lower := strings.ToLower(strings.TrimSpace(title))
			if lower == "下载" || lower == "download" || lower == "downloads" {
				skipLevel = level
				continue
			}
		}
		if skipLevel > 0 {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimRight(strings.Join(out, "\n"), " \t\n-")
}

func parseMarkdownHeading(trimmed string) (int, string, bool) {
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	return level, strings.TrimSpace(trimmed[level+1:]), true
}

func mergeReleaseNotes(releases []githubRelease) string {
	var sections []string
	omitted := 0
	for _, rel := range releases {
		body := cleanReleaseBody(rel.Body)
		if body == "" {
			continue
		}
		if len(sections) >= maxExpandedReleases {
			omitted++
			continue
		}
		if len(releases) == 1 {
			sections = append(sections, body)
		} else {
			trimmed := stripLeadingVersionHeading(body, rel.Tag)
			if trimmed == "" {
				continue
			}
			sections = append(sections, "## "+rel.Tag+"\n\n"+trimmed)
		}
	}
	if omitted > 0 {
		sections = append(sections, fmt.Sprintf("…… 还有 %d 个更早版本的更新说明", omitted))
	}
	return strings.Join(sections, "\n\n")
}

func latestUpdate(ctx context.Context, client *http.Client) (updateInfo, error) {
	info := updateInfo{Current: "v" + Version}
	if _, ok := parseSemver(info.Current); !ok {
		return info, errors.New("invalid stable release version")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseURL, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := client.Do(req)
	if err != nil {
		return info, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return info, nil
	}
	if res.StatusCode != http.StatusOK {
		return info, fmt.Errorf("GitHub release: HTTP %d", res.StatusCode)
	}
	var releases []githubRelease
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&releases); err != nil {
		return info, err
	}
	var stable []githubRelease
	for _, rel := range releases {
		if rel.Draft || rel.Prerelease {
			continue
		}
		if _, ok := parseSemver(rel.Tag); ok {
			stable = append(stable, rel)
		}
	}
	if len(stable) == 0 {
		return info, errors.New("invalid stable release version")
	}
	// Sort stable releases descending by semver (newest first).
	for i := 0; i < len(stable); i++ {
		for j := i + 1; j < len(stable); j++ {
			if cmp, ok := compareSemver(stable[j].Tag, stable[i].Tag); ok && cmp > 0 {
				stable[i], stable[j] = stable[j], stable[i]
			}
		}
	}
	latest := stable[0]
	info.Latest = latest.Tag
	cmp, _ := compareSemver(latest.Tag, info.Current)
	if cmp <= 0 {
		return info, nil
	}
	var inRange []githubRelease
	for _, rel := range stable {
		if c, ok := compareSemver(rel.Tag, info.Current); ok && c > 0 {
			inRange = append(inRange, rel)
		}
	}
	info.Notes = mergeReleaseNotes(inRange)
	name := ""
	switch {
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		name = "PrinterConsole-windows-amd64.exe"
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		name = "printer-console-linux-amd64"
	default:
		return info, errors.New("no updater for this platform")
	}
	for _, asset := range latest.Assets {
		if asset.Name == name {
			info.asset = asset
			info.Size = asset.Size
			info.Available = true
			return info, nil
		}
	}
	return info, errors.New("release asset missing for this platform")
}

// previewNotes returns cleaned release notes from the GitHub release body.
// When a release has no user-facing notes, it returns an empty string rather
// than falling back to raw git commit subjects.
func previewNotes(info updateInfo) string {
	return cleanReleaseBody(info.Notes)
}

// Progress reads must remain available while the installer holds its lock.
type updateProgress struct {
	mu                sync.Mutex
	stage             string
	downloaded, total int64
}

func (p *updateProgress) set(stage string, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stage = stage
	p.total = total
	if stage == "checking" || stage == "downloading" {
		p.downloaded = 0
	}
}

func (p *updateProgress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.downloaded += int64(len(b))
	return len(b), nil
}

func (p *updateProgress) snapshot() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{
		"current": "v" + Version, "stage": p.stage,
		"downloaded": p.downloaded, "total": p.total,
	}
}

func writeUpdate(dst io.Writer, src io.Reader, size int64, digest string, progress *updateProgress) error {
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash, progress), io.LimitReader(src, size+1))
	if err != nil {
		return err
	}
	progress.set("verifying", size)
	if n != size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest) {
		return errors.New("release asset failed size or SHA-256 verification")
	}
	return nil
}

// Resolve the running binary once at startup. The browser, working directory
// and release asset name must never determine the installation destination.
func updateTarget() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func installUpdate(ctx context.Context, client *http.Client, info updateInfo, progress *updateProgress, exe string) error {
	digest, ok := strings.CutPrefix(info.asset.Digest, "sha256:")
	if decoded, err := hex.DecodeString(digest); !ok || err != nil || len(decoded) != sha256.Size {
		return errors.New("release asset has no valid SHA-256 digest")
	}
	if info.asset.Size <= 0 || info.asset.Size > maxUpdateSize {
		return errors.New("invalid release asset size")
	}
	// Open the temporary file before requesting the asset. A failed write
	// check must stop the update, with no fallback to a different directory.
	temp, err := os.CreateTemp(filepath.Dir(exe), ".printer-console-update-*")
	if err != nil {
		return fmt.Errorf("无法在程序目录 %s 创建更新文件，请检查写入权限: %w", filepath.Dir(exe), err)
	}
	defer os.Remove(temp.Name())
	err = downloadUpdate(ctx, client, info, progress, temp, digest)
	if err := errors.Join(err, temp.Close()); err != nil {
		return err
	}
	progress.set("installing", info.asset.Size)
	if err := os.Chmod(temp.Name(), 0o755); err != nil {
		return err
	}
	backup := exe + ".previous"
	_ = os.Remove(backup)
	if err := os.Rename(exe, backup); err != nil {
		return fmt.Errorf("back up current executable: %w", err)
	}
	if err := os.Rename(temp.Name(), exe); err != nil {
		return errors.Join(err, os.Rename(backup, exe))
	}
	return nil
}

func downloadUpdate(ctx context.Context, client *http.Client, info updateInfo, progress *updateProgress, dst io.Writer, digest string) error {
	progress.set("downloading", info.asset.Size)
	url := "https://github.com/OnlyNa/PrinterConsole/releases/download/" + info.Latest + "/" + info.asset.Name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub download: HTTP %d", res.StatusCode)
	}
	return writeUpdate(dst, res.Body, info.asset.Size, digest, progress)
}

type updateService struct {
	store     *storage.Store
	hub       *monitor.Hub
	log       *slog.Logger
	client    *http.Client
	ready     chan<- string
	cacheMu   sync.RWMutex
	cached    *updateInfo
	autoCheck bool
}

func newUpdateService(store *storage.Store, hub *monitor.Hub, log *slog.Logger, ready chan<- string) *updateService {
	if log == nil {
		log = slog.Default()
	}
	autoCheck := true
	if store != nil {
		if val, ok, err := store.GetSetting(context.Background(), updateAutoCheckKey); err == nil && ok && val == "0" {
			autoCheck = false
		}
	}
	return &updateService{
		store:     store,
		hub:       hub,
		log:       log,
		client:    &http.Client{Timeout: 2 * time.Minute},
		ready:     ready,
		autoCheck: autoCheck,
	}
}

func (s *updateService) isAutoCheck() bool {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return s.autoCheck
}

func (s *updateService) setAutoCheck(ctx context.Context, enabled bool) error {
	if s.store != nil {
		val := "0"
		if enabled {
			val = "1"
		}
		if err := s.store.SetSetting(ctx, updateAutoCheckKey, val); err != nil {
			return err
		}
	}
	s.cacheMu.Lock()
	s.autoCheck = enabled
	if s.cached != nil {
		s.cached.AutoCheck = enabled
	}
	s.cacheMu.Unlock()
	return nil
}

func (s *updateService) cachedSnapshot() updateInfo {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	if s.cached != nil {
		cp := *s.cached
		cp.AutoCheck = s.autoCheck
		return cp
	}
	return updateInfo{
		Current:   "v" + Version,
		AutoCheck: s.autoCheck,
	}
}

func (s *updateService) checkAndCache(ctx context.Context) (updateInfo, error) {
	info, err := latestUpdate(ctx, s.client)
	if err != nil {
		return info, err
	}
	if info.Available {
		info.Notes = previewNotes(info)
	}
	info.CheckedAt = time.Now().UTC().Format(time.RFC3339)

	s.cacheMu.Lock()
	info.AutoCheck = s.autoCheck
	cp := info
	s.cached = &cp
	s.cacheMu.Unlock()

	if info.Available && s.hub != nil {
		s.hub.Broadcast(monitor.Event{
			Type:      "update.available",
			Payload:   info,
			Timestamp: time.Now().UTC(),
		})
	}
	return info, nil
}

func (s *updateService) silentCheck(ctx context.Context) {
	if !s.isAutoCheck() {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.checkAndCache(checkCtx); err != nil {
		s.log.Debug("background update check skipped", "err", err)
	}
}

func (s *updateService) start(ctx context.Context) {
	go func() {
		timer := time.NewTimer(updateStartupDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.silentCheck(ctx)
		}

		ticker := time.NewTicker(updateCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.silentCheck(ctx)
			}
		}
	}()
}

func updateHandler(ready chan<- string) http.Handler {
	return newUpdateService(nil, nil, nil, ready).handler()
}

func (s *updateService) handler() http.Handler {
	exe, targetErr := updateTarget()
	var mu sync.Mutex
	progress := &updateProgress{stage: "idle"}
	installed := false
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		fail := func(status int, err error) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": err.Error()}})
		}
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !peer.Addr().Unmap().IsLoopback() {
			fail(http.StatusForbidden, errors.New("updates must be run from the host computer"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodPatch {
			w.Header().Set("Allow", "GET, POST, PATCH")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Method == http.MethodPatch {
			var body struct {
				AutoCheck bool `json:"auto_check"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
				fail(http.StatusBadRequest, errors.New("invalid request body"))
				return
			}
			if err := s.setAutoCheck(r.Context(), body.AutoCheck); err != nil {
				fail(http.StatusInternalServerError, err)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"auto_check": body.AutoCheck})
			return
		}
		if targetErr != nil {
			fail(http.StatusInternalServerError, fmt.Errorf("无法确定当前程序路径: %w", targetErr))
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("progress") == "1" {
			status := progress.snapshot()
			status["executable"] = exe
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("cached") == "1" {
			_ = json.NewEncoder(w).Encode(s.cachedSnapshot())
			return
		}
		if r.Method == http.MethodPost {
			if !releaseTag.MatchString(r.Header.Get("X-PrinterConsole-Update")) {
				fail(http.StatusBadRequest, errors.New("missing confirmed release version"))
				return
			}
			if !mu.TryLock() {
				fail(http.StatusConflict, errors.New("update already in progress"))
				return
			}
			defer mu.Unlock()
			if installed {
				fail(http.StatusConflict, errors.New("update already installed"))
				return
			}
			progress.set("checking", 0)
			defer func() {
				if !installed {
					progress.set("failed", 0)
				}
			}()
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		var info updateInfo
		if r.Method == http.MethodGet {
			info, err = s.checkAndCache(ctx)
		} else {
			info, err = latestUpdate(ctx, s.client)
		}
		cancel()
		if err != nil {
			fail(http.StatusBadGateway, err)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(info)
			return
		}
		if !info.Available || info.Latest != r.Header.Get("X-PrinterConsole-Update") {
			fail(http.StatusConflict, errors.New("release changed, check for updates again"))
			return
		}
		if err := installUpdate(r.Context(), s.client, info, progress, exe); err != nil {
			fail(http.StatusInternalServerError, err)
			return
		}
		installed = true
		progress.set("restarting", info.Size)
		w.WriteHeader(http.StatusAccepted)
		s.ready <- exe
	})
}
