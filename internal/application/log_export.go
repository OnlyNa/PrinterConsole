package application

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

// DeviceLogFile represents one remote log artifact in printer_data/logs.
type DeviceLogFile struct {
	Path     string  `json:"path"`
	Size     int64   `json:"size"`
	Modified float64 `json:"modified,omitempty"`
}

var rotatedLogPattern = regexp.MustCompile(`(?i)(\.(log)\.\d+|\.\d{4}-\d{2}-\d{2}(_\d{2}-\d{2}-\d{2})?(\.log)?)$`)

func moonrakerBaseURL(dev *device.Device) string {
	port := dev.MoonrakerPort
	if port <= 0 {
		port = 7125
	}
	host := dev.Host
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	prefix := discovery.SanitizeRoutePrefix(dev.MoonrakerRoutePrefix)
	return fmt.Sprintf("http://%s:%d%s", host, port, prefix)
}

func sanitizeLogRelPath(rel string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"))
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("invalid log path")
	}
	return cleaned, nil
}

func sanitizeArchiveFilenamePart(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == '.':
			b.WriteRune('-')
		default:
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "printer"
	}
	return out
}

func normalizeExportScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "recent", "quick":
		return "recent"
	case "logs_only", "logs":
		return "logs_only"
	default:
		return "full"
	}
}

func isRecentRelevantLog(relPath string) bool {
	p := strings.ToLower(strings.ReplaceAll(relPath, "\\", "/"))
	if strings.HasPrefix(p, "ai_errors/") {
		return false
	}
	if strings.HasPrefix(p, "print_logs/") {
		// Keep print_logs cleanly; they are compact per-day files.
		return true
	}
	if strings.Contains(p, "fibretouch-ai.20") && strings.HasSuffix(p, ".log") {
		return false
	}
	return !rotatedLogPattern.MatchString(p)
}

// ListDeviceLogs lists printer_data/logs files via Moonraker HTTP first, falling back to SSH.
func (s *Service) ListDeviceLogs(ctx context.Context, deviceID string) ([]DeviceLogFile, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	if files, err := listMoonrakerRootFiles(ctx, moonrakerBaseURL(dev), "logs"); err == nil {
		sort.Slice(files, func(i, j int) bool { return files[i].Modified > files[j].Modified })
		return files, nil
	}

	// Fallback to SSH listing when Moonraker HTTP is unreachable or auth-gated.
	cmd := `find /home/anisoprint/printer_data/logs -maxdepth 3 -type f -printf '%P\t%s\t%T@\n' 2>/dev/null | sort`
	res, err := s.ssh.RunCommand(ctx, dev, cmd, "")
	if err != nil {
		return nil, fmt.Errorf("list device logs via HTTP and SSH failed: %w", err)
	}
	var out []DeviceLogFile
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		var sz int64
		var mod float64
		_, _ = fmt.Sscan(parts[1], &sz)
		if len(parts) >= 3 {
			_, _ = fmt.Sscan(parts[2], &mod)
		}
		out = append(out, DeviceLogFile{
			Path:     strings.ReplaceAll(parts[0], "\\", "/"),
			Size:     sz,
			Modified: mod,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Modified > out[j].Modified })
	return out, nil
}

// ExportDeviceLogsZip exports printer logs into a .zip stream matching the native
// FibreTouch上位机 package format (config/ + logs/ + release_info*.json), using zero
// temporary storage on the printer itself.
func (s *Service) ExportDeviceLogsZip(ctx context.Context, deviceID, scope string, w io.Writer) (string, int, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return "", 0, err
	}

	normScope := normalizeExportScope(scope)
	slug := sanitizeArchiveFilenamePart(dev.Name + "_" + dev.Host)
	filename := fmt.Sprintf("FibreTouch_Log_%s_%s.zip", slug, time.Now().Format("2006-01-02_15-04-05"))

	count, err := s.exportLogsViaSSH(ctx, dev, normScope, w)
	if err != nil {
		// Fallback to Moonraker HTTP if SSH isn't usable yet.
		httpCount, httpErr := exportLogsViaMoonrakerHTTP(ctx, moonrakerBaseURL(dev), normScope, w)
		if httpErr != nil {
			s.audit.Record(ctx, storage.AuditRecord{
				ActorType:     "web",
				ClientID:      "web-operator",
				DeviceID:      deviceID,
				Action:        "logs.export",
				ParamsSummary: "scope=" + normScope,
				Result:        "error",
				ErrorMsg:      err.Error(),
			})
			return "", 0, fmt.Errorf("log export failed (ssh: %v; http: %w)", err, httpErr)
		}
		count = httpCount
	}

	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      "web-operator",
		DeviceID:      deviceID,
		Action:        "logs.export",
		ParamsSummary: fmt.Sprintf("scope=%s entries=%d file=%s", normScope, count, filename),
		Result:        "ok",
	})
	return filename, count, nil
}

func (s *Service) exportLogsViaSSH(ctx context.Context, dev *device.Device, scope string, w io.Writer) (int, error) {
	tarCmd := buildRemoteTarExportCommand(scope)

	pr, pw := io.Pipe()
	var sshErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sshErr = s.ssh.RunCommandStreamStdout(ctx, dev, tarCmd, pw)
		_ = pw.CloseWithError(sshErr)
	}()

	count, convErr := tarGzipToZip(pr, w, scope)
	_ = pr.Close()
	wg.Wait()

	if convErr != nil {
		if sshErr != nil {
			return count, sshErr
		}
		return count, convErr
	}
	if sshErr != nil && count == 0 {
		return 0, sshErr
	}
	if count == 0 {
		return 0, fmt.Errorf("empty log archive from printer")
	}
	return count, nil
}

func buildRemoteTarExportCommand(scope string) string {
	// Stream gzipped tar without writing temporary files on printer eMMC.
	switch scope {
	case "logs_only":
		return "tar --ignore-failed-read -h -czf - -C /home/anisoprint/printer_data logs"
	case "recent":
		return "tar --ignore-failed-read -h -czf - " +
			"--exclude='logs/*.log.[0-9]*' " +
			"--exclude='logs/harbormaster.log.20*' " +
			"--exclude='logs/moonraker.log.20*' " +
			"--exclude='logs/crowsnest.log.20*' " +
			"--exclude='logs/fibretouch-ai.20*' " +
			"--exclude='logs/ai_errors/*' " +
			"-C /home/anisoprint/printer_data config logs " +
			"-C /home/anisoprint sk3-ota/release_info.json release_info_cn.json release_info_en.json"
	default:
		return "tar --ignore-failed-read -h -czf - -C /home/anisoprint/printer_data config logs -C /home/anisoprint sk3-ota/release_info.json release_info_cn.json release_info_en.json"
	}
}

func tarGzipToZip(r io.Reader, w io.Writer, scope string) (int, error) {
	gzr, err := gzip.NewReader(r)
	if err != nil {
		return 0, err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	zw := zip.NewWriter(w)

	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = zw.Close()
			return count, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		cleaned, cleanErr := sanitizeLogRelPath(hdr.Name)
		if cleanErr != nil {
			continue
		}
		if scope == "recent" && strings.HasPrefix(cleaned, "logs/") && !isRecentRelevantLog(strings.TrimPrefix(cleaned, "logs/")) {
			continue
		}

		zh := &zip.FileHeader{
			Name:     cleaned,
			Method:   zip.Deflate,
			Modified: hdr.ModTime,
		}
		entryW, err := zw.CreateHeader(zh)
		if err != nil {
			_ = zw.Close()
			return count, err
		}
		if _, err := io.Copy(entryW, tr); err != nil {
			_ = zw.Close()
			return count, err
		}
		count++
	}
	if err := zw.Close(); err != nil {
		return count, err
	}
	return count, nil
}

func exportLogsViaMoonrakerHTTP(ctx context.Context, baseURL, scope string, w io.Writer) (int, error) {
	logFiles, err := listMoonrakerRootFiles(ctx, baseURL, "logs")
	if err != nil {
		return 0, err
	}
	var cfgFiles []DeviceLogFile
	if scope != "logs_only" {
		cfgFiles, _ = listMoonrakerRootFiles(ctx, baseURL, "config")
	}

	client := &http.Client{Timeout: 30 * time.Second}
	zw := zip.NewWriter(w)
	count := 0

	downloadRoot := func(root string, list []DeviceLogFile) {
		for _, f := range list {
			cleaned, cleanErr := sanitizeLogRelPath(f.Path)
			if cleanErr != nil {
				continue
			}
			if root == "logs" && scope == "recent" && !isRecentRelevantLog(cleaned) {
				continue
			}
			u := buildMoonrakerFileURL(baseURL, root, cleaned)
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if reqErr != nil {
				continue
			}
			resp, respErr := client.Do(req)
			if respErr != nil || resp.StatusCode != http.StatusOK {
				if resp != nil {
					_ = resp.Body.Close()
				}
				continue
			}
			mod := time.Now()
			if f.Modified > 0 {
				mod = time.Unix(int64(f.Modified), 0)
			}
			zh := &zip.FileHeader{
				Name:     root + "/" + cleaned,
				Method:   zip.Deflate,
				Modified: mod,
			}
			ew, ewErr := zw.CreateHeader(zh)
			if ewErr == nil {
				if _, cpErr := io.Copy(ew, resp.Body); cpErr == nil {
					count++
				}
			}
			_ = resp.Body.Close()
		}
	}

	downloadRoot("config", cfgFiles)
	downloadRoot("logs", logFiles)

	if err := zw.Close(); err != nil {
		return count, err
	}
	if count == 0 {
		return 0, fmt.Errorf("no files downloaded from Moonraker")
	}
	return count, nil
}

// StreamDeviceLogFile downloads a single file from printer_data/logs into w.
func (s *Service) StreamDeviceLogFile(ctx context.Context, deviceID, relPath string, w io.Writer) (string, error) {
	cleaned, err := sanitizeLogRelPath(relPath)
	if err != nil {
		return "", err
	}
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return "", err
	}

	// Try Moonraker HTTP first for speed.
	client := &http.Client{Timeout: 20 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildMoonrakerFileURL(moonrakerBaseURL(dev), "logs", cleaned), nil)
	if err == nil {
		if resp, doErr := client.Do(req); doErr == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				_, copyErr := io.Copy(w, resp.Body)
				return path.Base(cleaned), copyErr
			}
		}
	}

	// Fallback to SSH cat with strictly quoted remote path.
	remotePath := "/home/anisoprint/printer_data/logs/" + cleaned
	if err := s.ssh.RunCommandStreamStdout(ctx, dev, "cat "+security.ShellQuote(remotePath), w); err != nil {
		return "", err
	}
	return path.Base(cleaned), nil
}

func listMoonrakerRootFiles(ctx context.Context, baseURL, root string) ([]DeviceLogFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/server/files/list?root="+url.QueryEscape(root), nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("moonraker /server/files/list?root=%s status=%d", root, resp.StatusCode)
	}
	var payload struct {
		Result []DeviceLogFile `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Result, nil
}

func buildMoonrakerFileURL(baseURL, root, cleanedRelPath string) string {
	segs := strings.Split(cleanedRelPath, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.TrimRight(baseURL, "/") + "/server/files/" + url.PathEscape(root) + "/" + strings.Join(segs, "/")
}
