package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

const releaseURL = "https://api.github.com/repos/OnlyNa/PrinterConsole/releases/latest"
const maxUpdateSize = 128 << 20

var releaseTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type releaseAsset struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type updateInfo struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	asset     releaseAsset
}

func latestUpdate(ctx context.Context, client *http.Client) (updateInfo, error) {
	info := updateInfo{Current: "v" + Version}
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
	var release struct {
		Tag        string         `json:"tag_name"`
		Draft      bool           `json:"draft"`
		Prerelease bool           `json:"prerelease"`
		Assets     []releaseAsset `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&release); err != nil {
		return info, err
	}
	latest := releaseTag.FindStringSubmatch(release.Tag)
	current := releaseTag.FindStringSubmatch(info.Current)
	if latest == nil || current == nil || release.Draft || release.Prerelease {
		return info, errors.New("invalid stable release version")
	}
	info.Latest = release.Tag
	newer := false
	for i := 1; i <= 3; i++ {
		next, nextErr := strconv.ParseUint(latest[i], 10, 64)
		old, oldErr := strconv.ParseUint(current[i], 10, 64)
		if nextErr != nil || oldErr != nil {
			return info, errors.New("invalid release version number")
		}
		if next != old {
			newer = next > old
			break
		}
	}
	if !newer {
		return info, nil
	}
	name := ""
	switch {
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		name = "PrinterConsole-windows-amd64.exe"
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		name = "printer-console-linux-amd64"
	default:
		return info, errors.New("no updater for this platform")
	}
	for _, asset := range release.Assets {
		if asset.Name == name {
			info.asset = asset
			info.Available = true
			return info, nil
		}
	}
	return info, errors.New("release asset missing for this platform")
}

func installUpdate(ctx context.Context, client *http.Client, info updateInfo) (string, error) {
	digest, ok := strings.CutPrefix(info.asset.Digest, "sha256:")
	if decoded, err := hex.DecodeString(digest); !ok || err != nil || len(decoded) != sha256.Size {
		return "", errors.New("release asset has no valid SHA-256 digest")
	}
	if info.asset.Size <= 0 || info.asset.Size > maxUpdateSize {
		return "", errors.New("invalid release asset size")
	}
	url := "https://github.com/OnlyNa/PrinterConsole/releases/download/" + info.Latest + "/" + info.asset.Name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub download: HTTP %d", res.StatusCode)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(exe), ".printer-console-update-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(temp, hash), io.LimitReader(res.Body, info.asset.Size+1))
	closeErr := temp.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return "", err
	}
	if n != info.asset.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), digest) {
		return "", errors.New("release asset failed size or SHA-256 verification")
	}
	if err := os.Chmod(temp.Name(), 0o755); err != nil {
		return "", err
	}
	backup := exe + ".previous"
	_ = os.Remove(backup)
	if err := os.Rename(exe, backup); err != nil {
		return "", fmt.Errorf("back up current executable: %w", err)
	}
	if err := os.Rename(temp.Name(), exe); err != nil {
		return "", errors.Join(err, os.Rename(backup, exe))
	}
	return exe, nil
}

func updateHandler(ready chan<- string) http.Handler {
	client := &http.Client{Timeout: 2 * time.Minute}
	var mu sync.Mutex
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
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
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
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		info, err := latestUpdate(ctx, client)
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
		exe, err := installUpdate(r.Context(), client, info)
		if err != nil {
			fail(http.StatusInternalServerError, err)
			return
		}
		installed = true
		w.WriteHeader(http.StatusAccepted)
		ready <- exe
	})
}
