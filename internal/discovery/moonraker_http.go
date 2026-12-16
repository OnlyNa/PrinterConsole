package discovery

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"printer-console/internal/device"
)

// MoonrakerProbeResult captures the outcome of probing Moonraker's HTTP API.
type MoonrakerProbeResult struct {
	Reachable    bool
	AuthRequired bool
	Version      string
	UUID         string
	Hostname     string
	MACAddress   string
	AllMACs      []string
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
		res := probeBaseURL(ctx, client, baseURL, ip)
		if res.Reachable {
			return res
		}
		lastErr = res.Error
	}
	return MoonrakerProbeResult{Reachable: false, Error: lastErr}
}

func probeBaseURL(ctx context.Context, client *http.Client, baseURL, probedIP string) MoonrakerProbeResult {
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
	if mac, allMACs, host := fetchSystemInfo(ctx, client, baseURL, probedIP); mac != "" || len(allMACs) > 0 || host != "" {
		out.MACAddress = mac
		out.AllMACs = allMACs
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

func isVirtualInterfaceName(name string) bool {
	l := strings.ToLower(strings.TrimSpace(name))
	if l == "" || l == "lo" {
		return true
	}
	for _, p := range []string{"docker", "br-", "veth", "virbr", "tun", "tap", "wg", "tailscale", "zt"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

func isWiredInterfaceName(name string) bool {
	l := strings.ToLower(strings.TrimSpace(name))
	for _, p := range []string{"eth", "enp", "eno", "ens", "enx", "em", "ethernet"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

func fetchSystemInfo(ctx context.Context, client *http.Client, baseURL, probedIP string) (mac string, allMACs []string, hostname string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/machine/system_info", nil)
	if err != nil {
		return "", nil, ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, ""
	}
	var res struct {
		Result struct {
			SystemInfo struct {
				Network map[string]struct {
					MacAddress  string `json:"mac_address"`
					IPAddresses []struct {
						Address string `json:"address"`
					} `json:"ip_addresses"`
				} `json:"network"`
				HostInfo struct {
					Hostname string `json:"hostname"`
				} `json:"host_info"`
			} `json:"system_info"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&res); err != nil {
		return "", nil, ""
	}
	hostname = strings.TrimSpace(res.Result.SystemInfo.HostInfo.Hostname)

	ifNames := make([]string, 0, len(res.Result.SystemInfo.Network))
	for ifName := range res.Result.SystemInfo.Network {
		ifNames = append(ifNames, ifName)
	}
	sort.Strings(ifNames)

	macSet := make(map[string]struct{})
	var ipMatchedMAC string
	var wiredMAC string
	var fallbackMAC string

	for _, ifName := range ifNames {
		if isVirtualInterfaceName(ifName) {
			continue
		}
		ni := res.Result.SystemInfo.Network[ifName]
		normMAC := strings.ToLower(strings.TrimSpace(ni.MacAddress))
		if normMAC == "" || normMAC == "00:00:00:00:00:00" {
			continue
		}
		if _, seen := macSet[normMAC]; !seen {
			macSet[normMAC] = struct{}{}
			allMACs = append(allMACs, normMAC)
		}
		if probedIP != "" && ipMatchedMAC == "" {
			for _, addr := range ni.IPAddresses {
				if strings.TrimSpace(addr.Address) == probedIP {
					ipMatchedMAC = normMAC
					break
				}
			}
		}
		if wiredMAC == "" && isWiredInterfaceName(ifName) {
			wiredMAC = normMAC
		}
		if fallbackMAC == "" {
			fallbackMAC = normMAC
		}
	}
	sort.Strings(allMACs)

	switch {
	case ipMatchedMAC != "":
		mac = ipMatchedMAC
	case wiredMAC != "":
		mac = wiredMAC
	default:
		mac = fallbackMAC
	}
	return mac, allMACs, hostname
}

// FetchMoonrakerPrintJob queries Moonraker's /printer/objects/query endpoint for
// decoupled print job state and progress. Failures never propagate as device errors;
// they return Available=false cleanly.
func FetchMoonrakerPrintJob(ctx context.Context, baseURL string) *device.PrintJobStatus {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return &device.PrintJobStatus{Available: false, Error: "missing moonraker base url"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/printer/objects/query?print_stats&virtual_sdcard", nil)
	if err != nil {
		return &device.PrintJobStatus{Available: false, Error: err.Error()}
	}
	client := &http.Client{
		Timeout: 2500 * time.Millisecond,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return &device.PrintJobStatus{Available: false, Error: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &device.PrintJobStatus{
			Available: false,
			Error:     fmt.Sprintf("HTTP %d", resp.StatusCode),
		}
	}

	var payload struct {
		Result struct {
			Status struct {
				PrintStats struct {
					Filename      string  `json:"filename"`
					State         string  `json:"state"`
					Message       string  `json:"message"`
					PrintDuration float64 `json:"print_duration"`
				} `json:"print_stats"`
				VirtualSDCard struct {
					Progress float64 `json:"progress"`
				} `json:"virtual_sdcard"`
			} `json:"status"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&payload); err != nil {
		return &device.PrintJobStatus{Available: false, Error: err.Error()}
	}

	ps := payload.Result.Status.PrintStats
	progress := payload.Result.Status.VirtualSDCard.Progress
	if progress < 0 {
		progress = 0
	} else if progress > 1 {
		progress = 1
	}
	now := time.Now().UTC()
	state := strings.ToLower(strings.TrimSpace(ps.State))
	if state == "" {
		state = "standby"
	}
	return &device.PrintJobStatus{
		Available:        true,
		State:            state,
		Filename:         strings.TrimSpace(ps.Filename),
		Progress:         progress,
		PrintDurationSec: ps.PrintDuration,
		UpdatedAt:        &now,
		Error:            strings.TrimSpace(ps.Message),
	}
}
