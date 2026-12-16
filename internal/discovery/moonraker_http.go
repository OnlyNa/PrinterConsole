package discovery

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// MoonrakerProbeResult captures the outcome of probing Moonraker's HTTP API.
type MoonrakerProbeResult struct {
	Reachable    bool
	AuthRequired bool
	Version      string
	UUID         string
	Hostname     string
	MACAddress   string
	KlippyState  string
	Error        string
}

// SanitizeRoutePrefix ensures an mDNS-supplied route_prefix cannot smuggle schemes,
// host overrides, query params, or path traversals into HTTP requests.
func SanitizeRoutePrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	p = strings.Trim(p, "/")
	if p == "" || strings.Contains(p, "..") || strings.ContainsAny(p, " \t\r\n?#@\\:") {
		return ""
	}
	return p
}

// ProbeMoonrakerHTTP verifies Moonraker API availability using the discovered IP,
// HTTP/HTTPS port, and optional route_prefix (never hardcoding 7125).
// HTTP 401/403 is treated as reachable + AuthRequired=true, NOT offline.
func ProbeMoonrakerHTTP(ctx context.Context, ip string, port, httpsPort int, routePrefix string, timeout time.Duration) MoonrakerProbeResult {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	prefix := SanitizeRoutePrefix(routePrefix)
	basePath := ""
	if prefix != "" {
		basePath = "/" + prefix
	}

	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // LAN self-signed certs
		},
	}

	var schemes []struct {
		scheme string
		port   int
	}
	if port > 0 && port <= 65535 {
		schemes = append(schemes, struct {
			scheme string
			port   int
		}{"http", port})
	}
	if httpsPort > 0 && httpsPort <= 65535 {
		schemes = append(schemes, struct {
			scheme string
			port   int
		}{"https", httpsPort})
	}
	if len(schemes) == 0 {
		return MoonrakerProbeResult{Error: "no valid Moonraker port"}
	}

	var lastErr string
	for _, target := range schemes {
		baseURL := fmt.Sprintf("%s://%s%s", target.scheme, net.JoinHostPort(ip, strconv.Itoa(target.port)), basePath)
		res := probeBaseURL(ctx, client, baseURL)
		if res.Reachable {
			return res
		}
		lastErr = res.Error
	}
	return MoonrakerProbeResult{Reachable: false, Error: lastErr}
}

func probeBaseURL(ctx context.Context, client *http.Client, baseURL string) MoonrakerProbeResult {
	var out MoonrakerProbeResult

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/server/info", nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	resp, err := client.Do(req)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		out.Reachable = true
		out.AuthRequired = true
		out.Error = fmt.Sprintf("Moonraker authentication required (HTTP %d)", resp.StatusCode)
		return out
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Error = fmt.Sprintf("Moonraker /server/info HTTP %d", resp.StatusCode)
		return out
	}

	var serverInfo struct {
		Result struct {
			MoonrakerVersion string `json:"moonraker_version"`
			KlippyState      string `json:"klippy_state"`
			InstanceUUID     string `json:"instance_uuid"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &serverInfo); err != nil {
		out.Error = fmt.Sprintf("invalid Moonraker JSON: %v", err)
		return out
	}
	out.Reachable = true
	out.Version = strings.TrimSpace(serverInfo.Result.MoonrakerVersion)
	out.KlippyState = strings.TrimSpace(serverInfo.Result.KlippyState)
	out.UUID = strings.TrimSpace(serverInfo.Result.InstanceUUID)

	// Best-effort query for system_info (MAC / hostname) and instance_uuid if missing.
	if out.UUID == "" {
		if uuid := fetchMoonrakerUUID(ctx, client, baseURL); uuid != "" {
			out.UUID = uuid
		}
	}
	if mac, host := fetchSystemInfo(ctx, client, baseURL); mac != "" || host != "" {
		out.MACAddress = mac
		out.Hostname = host
	}
	return out
}

func fetchMoonrakerUUID(ctx context.Context, client *http.Client, baseURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/server/database/item?namespace=moonraker&key=instance_uuid", nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&res); err != nil {
		return ""
	}
	return strings.TrimSpace(res.Result.Value)
}

func fetchSystemInfo(ctx context.Context, client *http.Client, baseURL string) (mac, hostname string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/machine/system_info", nil)
	if err != nil {
		return "", ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ""
	}
	var res struct {
		Result struct {
			SystemInfo struct {
				Network map[string]struct {
					MacAddress string `json:"mac_address"`
				} `json:"network"`
				HostInfo struct {
					Hostname string `json:"hostname"`
				} `json:"host_info"`
			} `json:"system_info"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&res); err != nil {
		return "", ""
	}
	hostname = strings.TrimSpace(res.Result.SystemInfo.HostInfo.Hostname)
	for ifName, ni := range res.Result.SystemInfo.Network {
		if ifName == "lo" || ni.MacAddress == "" || ni.MacAddress == "00:00:00:00:00:00" {
			continue
		}
		mac = strings.ToLower(strings.TrimSpace(ni.MacAddress))
		break
	}
	return mac, hostname
}
