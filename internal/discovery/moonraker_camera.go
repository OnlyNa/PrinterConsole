package discovery

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"printer-console/internal/device"
)

// MoonrakerWebcam represents a webcam entry returned by Moonraker's
// /server/webcams/list API (or legacy Mainsail DB fallback).
type MoonrakerWebcam struct {
	UID            string `json:"uid"`
	Name           string `json:"name"`
	Location       string `json:"location"`
	Service        string `json:"service"`
	Enabled        bool   `json:"enabled"`
	TargetFPS      int    `json:"target_fps"`
	TargetFPSIdle  int    `json:"target_fps_idle"`
	StreamURL      string `json:"stream_url"`
	SnapshotURL    string `json:"snapshot_url"`
	FlipHorizontal bool   `json:"flip_horizontal"`
	FlipVertical   bool   `json:"flip_vertical"`
	Rotation       int    `json:"rotation"`
	AspectRatio    string `json:"aspect_ratio"`
}

type rawMoonrakerWebcam struct {
	UID            string `json:"uid"`
	Name           string `json:"name"`
	Location       string `json:"location"`
	Service        string `json:"service"`
	Enabled        *bool  `json:"enabled"`
	TargetFPS      int    `json:"target_fps"`
	TargetFPSIdle  int    `json:"target_fps_idle"`
	StreamURL      string `json:"stream_url"`
	SnapshotURL    string `json:"snapshot_url"`
	FlipHorizontal bool   `json:"flip_horizontal"`
	FlipVertical   bool   `json:"flip_vertical"`
	Rotation       int    `json:"rotation"`
	AspectRatio    string `json:"aspect_ratio"`
}

func (r rawMoonrakerWebcam) normalize(index int) MoonrakerWebcam {
	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = fmt.Sprintf("Camera %d", index+1)
	}
	uid := strings.TrimSpace(r.UID)
	if uid == "" {
		uid = fmt.Sprintf("cam-%d", index)
	}
	rot := r.Rotation % 360
	if rot < 0 {
		rot += 360
	}
	return MoonrakerWebcam{
		UID:            uid,
		Name:           name,
		Location:       strings.TrimSpace(r.Location),
		Service:        strings.TrimSpace(r.Service),
		Enabled:        enabled,
		TargetFPS:      r.TargetFPS,
		TargetFPSIdle:  r.TargetFPSIdle,
		StreamURL:      strings.TrimSpace(r.StreamURL),
		SnapshotURL:    strings.TrimSpace(r.SnapshotURL),
		FlipHorizontal: r.FlipHorizontal,
		FlipVertical:   r.FlipVertical,
		Rotation:       rot,
		AspectRatio:    strings.TrimSpace(r.AspectRatio),
	}
}

// FetchMoonrakerWebcams retrieves configured webcams from Moonraker's
// /server/webcams/list endpoint, falling back to Mainsail DB if needed.
func FetchMoonrakerWebcams(ctx context.Context, baseURLs []string) (string, []MoonrakerWebcam, error) {
	timeout := 4 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)

	var listResp struct {
		Result struct {
			Webcams []rawMoonrakerWebcam `json:"webcams"`
		} `json:"result"`
	}
	activeBase, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/server/webcams/list", nil, &listResp)
	if err == nil {
		cams := make([]MoonrakerWebcam, 0, len(listResp.Result.Webcams))
		for i, raw := range listResp.Result.Webcams {
			cams = append(cams, raw.normalize(i))
		}
		return activeBase, cams, nil
	}

	var reqErr *MoonrakerRequestError
	if errors.As(err, &reqErr) && (reqErr.AuthRequired || reqErr.Unreachable) {
		return activeBase, nil, err
	}

	// Fallback for older Moonraker/Mainsail setups storing webcams in moonraker DB.
	var dbResp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
	}
	if dbBase, dbErr := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/server/database/item?namespace=mainsail&key=webcams", nil, &dbResp); dbErr == nil {
		if dbBase != "" {
			activeBase = dbBase
		}
		var arr []rawMoonrakerWebcam
		if json.Unmarshal(dbResp.Result.Value, &arr) == nil {
			cams := make([]MoonrakerWebcam, 0, len(arr))
			for i, raw := range arr {
				cams = append(cams, raw.normalize(i))
			}
			return activeBase, cams, nil
		}
		var m map[string]rawMoonrakerWebcam
		if json.Unmarshal(dbResp.Result.Value, &m) == nil {
			cams := make([]MoonrakerWebcam, 0, len(m))
			i := 0
			for key, raw := range m {
				if raw.UID == "" {
					raw.UID = key
				}
				cams = append(cams, raw.normalize(i))
				i++
			}
			return activeBase, cams, nil
		}
	}

	// If /server/webcams/list returned 404 or unsupported, verify Moonraker itself is reachable.
	var infoResp struct {
		Result struct {
			MoonrakerVersion string `json:"moonraker_version"`
		} `json:"result"`
	}
	if srvBase, srvErr := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/server/info", nil, &infoResp); srvErr == nil {
		return srvBase, []MoonrakerWebcam{}, nil
	}

	return activeBase, nil, err
}

// ProbeDefaultWebcamSnapshot probes common default webcam endpoints on the printer host
// when Moonraker has no configured webcam entries.
func ProbeDefaultWebcamSnapshot(ctx context.Context, host string) *MoonrakerWebcam {
	cleanHost := strings.Trim(strings.TrimSpace(host), "[]")
	if cleanHost == "" {
		return nil
	}
	candidates := []struct {
		snap   string
		stream string
	}{
		{
			snap:   fmt.Sprintf("http://%s/webcam/?action=snapshot", net.JoinHostPort(cleanHost, "80")),
			stream: fmt.Sprintf("http://%s/webcam/?action=stream", net.JoinHostPort(cleanHost, "80")),
		},
		{
			snap:   fmt.Sprintf("http://%s/?action=snapshot", net.JoinHostPort(cleanHost, "8080")),
			stream: fmt.Sprintf("http://%s/?action=stream", net.JoinHostPort(cleanHost, "8080")),
		},
	}

	probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	client := newMoonrakerHTTPClient(1500 * time.Millisecond)

	for _, c := range candidates {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, c.snap, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		drainAndClose(resp.Body)
		if resp.StatusCode == http.StatusOK && strings.HasPrefix(ct, "image/") {
			return &MoonrakerWebcam{
				UID:         "default-webcam",
				Name:        "默认摄像头",
				Service:     "mjpegstreamer",
				Enabled:     true,
				StreamURL:   c.stream,
				SnapshotURL: c.snap,
			}
		}
	}
	return nil
}

// ResolveDeviceCameraURLs converts a Moonraker-provided stream or snapshot URL into
// safe, reachable candidate URLs targeting only the device's own host/IPs.
func ResolveDeviceCameraURLs(dev *device.Device, activeMoonrakerBase, rawURL string) []string {
	if dev == nil {
		return nil
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}

	cleanDevHost := strings.Trim(strings.TrimSpace(dev.Host), "[]")
	if cleanDevHost == "" {
		return nil
	}

	addUnique := func(list []string, seen map[string]struct{}, candidate string) []string {
		if candidate == "" {
			return list
		}
		if _, ok := seen[candidate]; ok {
			return list
		}
		seen[candidate] = struct{}{}
		return append(list, candidate)
	}

	seen := make(map[string]struct{})
	var out []string

	// Absolute URL
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return nil
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil
		}
		hostname := strings.Trim(u.Hostname(), "[]")
		if hostname == "" {
			return nil
		}
		if isLoopbackOrLocalName(hostname) {
			port := u.Port()
			if port != "" {
				u.Host = net.JoinHostPort(cleanDevHost, port)
			} else {
				u.Host = cleanDevHost
			}
		} else if !isAllowedDeviceHost(dev, hostname) {
			// Prevent SSRF to unrelated hosts.
			return nil
		}
		return addUnique(out, seen, u.String())
	}

	// Relative URL
	relPath := trimmed
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}

	// 1. Standard Nginx reverse proxy on port 80
	out = addUnique(out, seen, fmt.Sprintf("http://%s%s", cleanDevHost, relPath))

	// 2. Active Moonraker origin (if on a non-80 port or HTTPS)
	if activeMoonrakerBase != "" {
		if baseU, err := url.Parse(activeMoonrakerBase); err == nil && baseU.Host != "" {
			out = addUnique(out, seen, fmt.Sprintf("%s://%s%s", baseU.Scheme, baseU.Host, relPath))
		}
	}

	// 3. HTTPS on device if configured
	if dev.MoonrakerHTTPSPort > 0 {
		out = addUnique(out, seen, fmt.Sprintf("https://%s%s", cleanDevHost, relPath))
	}

	// 4. Direct ustreamer/mjpg-streamer on :8080 if path is /webcam/?action=...
	if strings.HasPrefix(relPath, "/webcam/") {
		stripped := strings.TrimPrefix(relPath, "/webcam")
		out = addUnique(out, seen, fmt.Sprintf("http://%s%s", net.JoinHostPort(cleanDevHost, "8080"), stripped))
	} else {
		out = addUnique(out, seen, fmt.Sprintf("http://%s%s", net.JoinHostPort(cleanDevHost, "8080"), relPath))
	}

	return out
}

func isLoopbackOrLocalName(hostname string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isAllowedDeviceHost(dev *device.Device, hostname string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(hostname), "[]"))
	if h == "" {
		return false
	}
	if strings.EqualFold(h, strings.Trim(dev.Host, "[]")) {
		return true
	}
	if dev.MDNSHostname != "" && strings.EqualFold(h, strings.TrimSuffix(strings.TrimSpace(dev.MDNSHostname), ".")) {
		return true
	}
	for _, known := range dev.KnownIPs {
		if strings.EqualFold(h, strings.Trim(strings.TrimSpace(known), "[]")) {
			return true
		}
	}
	return false
}

// sharedCameraStreamTransport is shared across MJPEG stream requests with
// DisableKeepAlives enabled so long-lived streams never pollute or leak idle
// connection pools.
var sharedCameraStreamTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   2500 * time.Millisecond,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	TLSClientConfig:       &tls.Config{InsecureSkipVerify: true},
	TLSHandshakeTimeout:   3 * time.Second,
	ResponseHeaderTimeout: 4 * time.Second,
	DisableKeepAlives:     true,
}

// NewCameraStreamClient returns an HTTP client suitable for long-lived MJPEG streams
// (no overall request timeout, bounded dial & response header timeouts).
func NewCameraStreamClient() *http.Client {
	return &http.Client{
		Transport: sharedCameraStreamTransport,
	}
}

// NewCameraSnapshotClient returns a short-timeout HTTP client for fetching single frames.
func NewCameraSnapshotClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return newMoonrakerHTTPClient(timeout)
}
