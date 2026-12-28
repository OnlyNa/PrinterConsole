package discovery

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"printer-console/internal/device"
)

// sharedMoonrakerTransport reuses pooled connections across Moonraker HTTP
// probes and status polls instead of creating a fresh http.Transport per call
// (which would leak idle keep-alive sockets and exhaust Moonraker's FD limit).
var sharedMoonrakerTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	TLSClientConfig:       &tls.Config{InsecureSkipVerify: true}, // LAN self-signed certs
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   2,
	IdleConnTimeout:       30 * time.Second,
	TLSHandshakeTimeout:   5 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64*1024))
	_ = body.Close()
}

// MoonrakerProbeResult captures the outcome of probing Moonraker's HTTP API.
type MoonrakerProbeResult struct {
	Reachable       bool
	AuthRequired    bool
	Version         string
	FirmwareVersion string
	UUID            string
	Hostname        string
	MACAddress      string
	AllMACs         []string
	KlippyState     string
	Error           string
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

	client := newMoonrakerHTTPClient(timeout)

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

	// Best-effort parallel queries for system_info (MAC / hostname), firmware_version, and instance_uuid if missing.
	var (
		wg        sync.WaitGroup
		fetchedID string
		fwVer     string
		mac       string
		allMACs   []string
		host      string
	)
	if out.UUID == "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fetchedID = fetchMoonrakerUUID(ctx, client, baseURL)
		}()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		fwVer = fetchMoonrakerDatabaseString(ctx, client, baseURL, "fibretouch", "firmware_version")
	}()
	go func() {
		defer wg.Done()
		mac, allMACs, host = fetchSystemInfo(ctx, client, baseURL, probedIP)
	}()
	wg.Wait()

	if out.UUID == "" && fetchedID != "" {
		out.UUID = fetchedID
	}
	if fwVer != "" {
		out.FirmwareVersion = fwVer
	}
	if mac != "" || len(allMACs) > 0 || host != "" {
		out.MACAddress = mac
		out.AllMACs = allMACs
		out.Hostname = host
	}
	return out
}

func fetchMoonrakerUUID(ctx context.Context, client *http.Client, baseURL string) string {
	return fetchMoonrakerDatabaseString(ctx, client, baseURL, "moonraker", "instance_uuid")
}

func fetchMoonrakerDatabaseString(ctx context.Context, client *http.Client, baseURL, namespace, key string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/server/database/item?namespace=%s&key=%s", baseURL, namespace, key), nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var res struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&res); err != nil {
		return ""
	}
	if res.Result.Value == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(res.Result.Value))
}

// FetchMoonrakerFirmwareVersion queries Moonraker's fibretouch namespace for the
// current printer firmware_version. Returns empty string on error or if unset.
func FetchMoonrakerFirmwareVersion(ctx context.Context, baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	return fetchMoonrakerDatabaseString(reqCtx, newMoonrakerHTTPClient(2500*time.Millisecond), base, "fibretouch", "firmware_version")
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
	defer drainAndClose(resp.Body)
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
	client := newMoonrakerHTTPClient(2500 * time.Millisecond)
	resp, err := client.Do(req)
	if err != nil {
		return &device.PrintJobStatus{Available: false, Error: err.Error()}
	}
	defer drainAndClose(resp.Body)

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

// MoonrakerRequestError captures HTTP, authentication, or transport failures from Moonraker.
type MoonrakerRequestError struct {
	StatusCode   int
	AuthRequired bool
	Unreachable  bool
	Message      string
	Err          error
}

func (e *MoonrakerRequestError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("Moonraker HTTP %d", e.StatusCode)
	}
	return "Moonraker request failed"
}

func (e *MoonrakerRequestError) Unwrap() error {
	return e.Err
}

// MoonrakerGcodeStoreEntry represents one line in Moonraker's /server/gcode_store.
type MoonrakerGcodeStoreEntry struct {
	Message string  `json:"message"`
	Time    float64 `json:"time"`
	Type    string  `json:"type"`
}

// MoonrakerGcodeCommand describes one command or macro registered in Klipper.
type MoonrakerGcodeCommand struct {
	Name    string `json:"name"`
	Help    string `json:"help,omitempty"`
	IsMacro bool   `json:"is_macro,omitempty"`
}

// MoonrakerMacroParam describes one parameter parsed from a Klipper gcode_macro template.
type MoonrakerMacroParam struct {
	Name         string `json:"name"`
	DefaultValue string `json:"default_value,omitempty"`
}

// MoonrakerGcodeMacro describes one Klipper gcode_macro with optional description and parameters.
type MoonrakerGcodeMacro struct {
	Name        string                `json:"name"`
	Description string                `json:"description,omitempty"`
	Internal    bool                  `json:"internal,omitempty"`
	Params      []MoonrakerMacroParam `json:"params,omitempty"`
}

// MoonrakerGcodeCapabilities summarizes Klipper runtime state, registered commands, and macros.
type MoonrakerGcodeCapabilities struct {
	KlippyState  string                  `json:"klippy_state"`
	StateMessage string                  `json:"state_message,omitempty"`
	Commands     []MoonrakerGcodeCommand `json:"commands"`
	Macros       []string                `json:"macros"`
	MacroDetails []MoonrakerGcodeMacro   `json:"macro_details"`
}

var (
	// Matches:
	// - params.NAME | default(VAL) / params.NAME|d(VAL)
	// - params['NAME'] | default(VAL) / params["NAME"]|default(VAL)
	// - params.get('NAME', VAL) / params.get("NAME", VAL)
	// - params.NAME / params['NAME'] / params["NAME"]
	macroParamPattern = regexp.MustCompile(
		`(?i)\bparams(?:\s*\.\s*get\s*\(\s*['"]([A-Za-z0-9_]+)['"](?:\s*,\s*([^)]+))?\s*\)|\s*\.\s*([A-Za-z0-9_]+)(?:\s*\|\s*(?:default|d)\s*\(\s*([^)]*)\s*\))?|\s*\[\s*['"]([A-Za-z0-9_]+)['"]\s*\](?:\s*\|\s*(?:default|d)\s*\(\s*([^)]*)\s*\))?)`,
	)
	macroReservedParamNames = map[string]struct{}{
		"GET":    {},
		"ITEMS":  {},
		"KEYS":   {},
		"VALUES": {},
		"COPY":   {},
		"POP":    {},
		"UPDATE": {},
	}
)

func cleanMacroDefaultValue(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	// If default(val, true) has a second boolean arg, strip the trailing comma argument.
	if idx := strings.Index(val, ","); idx >= 0 {
		prefix := strings.TrimSpace(val[:idx])
		if prefix != "" && !strings.HasPrefix(prefix, "'") && !strings.HasPrefix(prefix, `"`) {
			val = prefix
		} else if (strings.HasPrefix(prefix, "'") && strings.HasSuffix(prefix, "'")) ||
			(strings.HasPrefix(prefix, `"`) && strings.HasSuffix(prefix, `"`)) {
			val = prefix
		}
	}
	if len(val) >= 2 && ((val[0] == '\'' && val[len(val)-1] == '\'') || (val[0] == '"' && val[len(val)-1] == '"')) {
		val = val[1 : len(val)-1]
	}
	val = strings.TrimSpace(val)
	// Skip complex Jinja expressions (e.g. printer.configfile.settings...) as literal defaults.
	if strings.Contains(val, "printer.") || strings.Contains(val, "(") || strings.Contains(val, "{") {
		return ""
	}
	if len(val) > 64 {
		val = val[:64]
	}
	return val
}

// ParseKlipperMacroParams extracts unique parameter names and literal defaults from a gcode_macro template.
func ParseKlipperMacroParams(gcode string) []MoonrakerMacroParam {
	if strings.TrimSpace(gcode) == "" {
		return nil
	}
	matches := macroParamPattern.FindAllStringSubmatch(gcode, -1)
	if len(matches) == 0 {
		return nil
	}
	order := make([]string, 0, len(matches))
	defaults := make(map[string]string, len(matches))
	for _, m := range matches {
		var name, defRaw string
		switch {
		case m[1] != "":
			name = m[1]
			defRaw = m[2]
		case m[3] != "":
			name = m[3]
			defRaw = m[4]
		case m[5] != "":
			name = m[5]
			defRaw = m[6]
		default:
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(name))
		if upper == "" {
			continue
		}
		if _, reserved := macroReservedParamNames[upper]; reserved {
			continue
		}
		cleanedDef := cleanMacroDefaultValue(defRaw)
		if _, exists := defaults[upper]; !exists {
			order = append(order, upper)
			defaults[upper] = cleanedDef
		} else if defaults[upper] == "" && cleanedDef != "" {
			defaults[upper] = cleanedDef
		}
	}
	if len(order) == 0 {
		return nil
	}
	out := make([]MoonrakerMacroParam, 0, len(order))
	for _, name := range order {
		out = append(out, MoonrakerMacroParam{
			Name:         name,
			DefaultValue: defaults[name],
		})
	}
	return out
}

// MoonrakerBaseURLs builds candidate HTTP/HTTPS Moonraker base URLs with sanitized route_prefix.
// Falls back to port 7125 over HTTP when no valid HTTP or HTTPS port is configured.
func MoonrakerBaseURLs(host string, port, httpsPort int, routePrefix string) []string {
	cleanHost := strings.TrimSpace(host)
	cleanHost = strings.TrimPrefix(cleanHost, "[")
	cleanHost = strings.TrimSuffix(cleanHost, "]")
	if cleanHost == "" {
		return nil
	}
	prefix := SanitizeRoutePrefix(routePrefix)
	basePath := ""
	if prefix != "" {
		basePath = "/" + prefix
	}

	var urls []string
	if port > 0 && port <= 65535 {
		urls = append(urls, fmt.Sprintf("http://%s%s", net.JoinHostPort(cleanHost, strconv.Itoa(port)), basePath))
	}
	if httpsPort > 0 && httpsPort <= 65535 {
		urls = append(urls, fmt.Sprintf("https://%s%s", net.JoinHostPort(cleanHost, strconv.Itoa(httpsPort)), basePath))
	}
	if len(urls) == 0 {
		urls = append(urls, fmt.Sprintf("http://%s%s", net.JoinHostPort(cleanHost, "7125"), basePath))
	}
	return urls
}

func newMoonrakerHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: sharedMoonrakerTransport,
	}
}

func extractMoonrakerError(status int, body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed != "" {
		var obj struct {
			Error any `json:"error"`
		}
		if err := json.Unmarshal(body, &obj); err == nil && obj.Error != nil {
			switch v := obj.Error.(type) {
			case string:
				if msg := strings.TrimSpace(v); msg != "" {
					return msg
				}
			case map[string]any:
				if msg, ok := v["message"].(string); ok && strings.TrimSpace(msg) != "" {
					return strings.TrimSpace(msg)
				}
			}
		}
		if len(trimmed) <= 240 {
			return fmt.Sprintf("Moonraker HTTP %d: %s", status, trimmed)
		}
	}
	return fmt.Sprintf("Moonraker HTTP %d", status)
}

func doMoonrakerJSON(ctx context.Context, client *http.Client, baseURLs []string, method, pathAndQuery string, reqBody any, dst any) (string, error) {
	if len(baseURLs) == 0 {
		return "", &MoonrakerRequestError{Unreachable: true, Message: "missing moonraker base url"}
	}

	var payload []byte
	if reqBody != nil {
		var err error
		payload, err = json.Marshal(reqBody)
		if err != nil {
			return "", err
		}
	}

	var lastUnreachable *MoonrakerRequestError
	for _, rawBase := range baseURLs {
		base := strings.TrimRight(strings.TrimSpace(rawBase), "/")
		if base == "" {
			continue
		}
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+pathAndQuery, bodyReader)
		if err != nil {
			return "", err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			lastUnreachable = &MoonrakerRequestError{
				Unreachable: true,
				Message:     fmt.Sprintf("Moonraker 不可达: %v", err),
				Err:         err,
			}
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		_ = resp.Body.Close()
		if readErr != nil {
			return base, &MoonrakerRequestError{
				StatusCode: resp.StatusCode,
				Message:    fmt.Sprintf("读取 Moonraker 响应失败: %v", readErr),
				Err:        readErr,
			}
		}

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return base, &MoonrakerRequestError{
				StatusCode:   resp.StatusCode,
				AuthRequired: true,
				Message:      fmt.Sprintf("Moonraker 需要认证 (HTTP %d)", resp.StatusCode),
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return base, &MoonrakerRequestError{
				StatusCode: resp.StatusCode,
				Message:    extractMoonrakerError(resp.StatusCode, raw),
			}
		}
		if dst != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, dst); err != nil {
				return base, fmt.Errorf("invalid Moonraker JSON: %w", err)
			}
		}
		return base, nil
	}

	if lastUnreachable != nil {
		return "", lastUnreachable
	}
	return "", &MoonrakerRequestError{Unreachable: true, Message: "no reachable moonraker endpoint"}
}

// ExecuteMoonrakerGcode sends a G-code script to Moonraker's /printer/gcode/script endpoint.
func ExecuteMoonrakerGcode(ctx context.Context, baseURLs []string, script string) error {
	timeout := 60 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/printer/gcode/script", map[string]string{
		"script": script,
	}, nil)
	return err
}

// EmergencyStopMoonraker triggers Moonraker's /printer/emergency_stop endpoint.
func EmergencyStopMoonraker(ctx context.Context, baseURLs []string) error {
	timeout := 5 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/printer/emergency_stop", map[string]any{}, nil)
	return err
}

// FetchMoonrakerGcodeStore fetches recent G-code commands and Klipper responses from /server/gcode_store.
func FetchMoonrakerGcodeStore(ctx context.Context, baseURLs []string, count int) ([]MoonrakerGcodeStoreEntry, error) {
	if count <= 0 {
		count = 100
	} else if count > 500 {
		count = 500
	}
	timeout := 4 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	var payload struct {
		Result struct {
			GcodeStore []MoonrakerGcodeStoreEntry `json:"gcode_store"`
		} `json:"result"`
	}
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, fmt.Sprintf("/server/gcode_store?count=%d", count), nil, &payload)
	if err != nil {
		return nil, err
	}
	if payload.Result.GcodeStore == nil {
		return []MoonrakerGcodeStoreEntry{}, nil
	}
	return payload.Result.GcodeStore, nil
}

// FetchMoonrakerGcodeCapabilities retrieves Klipper runtime state, registered /printer/gcode/help commands,
// and gcode_macro objects from Moonraker.
func FetchMoonrakerGcodeCapabilities(ctx context.Context, baseURLs []string) (MoonrakerGcodeCapabilities, error) {
	timeout := 4 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	out := MoonrakerGcodeCapabilities{
		Commands:     []MoonrakerGcodeCommand{},
		Macros:       []string{},
		MacroDetails: []MoonrakerGcodeMacro{},
	}

	var infoResp struct {
		Result struct {
			State        string `json:"state"`
			StateMessage string `json:"state_message"`
		} `json:"result"`
	}
	activeBase, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/printer/info", nil, &infoResp)
	if err != nil {
		// Fall back to /server/info when Klipper is disconnected or /printer/info fails cleanly.
		var reqErr *MoonrakerRequestError
		if errors.As(err, &reqErr) && (reqErr.AuthRequired || reqErr.Unreachable) {
			return out, err
		}
		var srvInfo struct {
			Result struct {
				KlippyState string `json:"klippy_state"`
			} `json:"result"`
		}
		var srvErr error
		activeBase, srvErr = doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/server/info", nil, &srvInfo)
		if srvErr != nil {
			return out, err
		}
		out.KlippyState = strings.TrimSpace(srvInfo.Result.KlippyState)
	} else {
		out.KlippyState = strings.TrimSpace(infoResp.Result.State)
		out.StateMessage = strings.TrimSpace(infoResp.Result.StateMessage)
	}

	activeTargets := []string{activeBase}
	var (
		helpResp struct {
			Result map[string]string `json:"result"`
		}
		helpErr  error
		objsResp struct {
			Result struct {
				Objects []string `json:"objects"`
			} `json:"result"`
		}
		objErr  error
		cfgResp struct {
			Result struct {
				Status struct {
					Configfile struct {
						Settings map[string]json.RawMessage `json:"settings"`
					} `json:"configfile"`
				} `json:"status"`
			} `json:"result"`
		}
		cfgErr error
		wg     sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		_, helpErr = doMoonrakerJSON(reqCtx, client, activeTargets, http.MethodGet, "/printer/gcode/help", nil, &helpResp)
	}()
	go func() {
		defer wg.Done()
		_, objErr = doMoonrakerJSON(reqCtx, client, activeTargets, http.MethodGet, "/printer/objects/list", nil, &objsResp)
	}()
	go func() {
		defer wg.Done()
		_, cfgErr = doMoonrakerJSON(reqCtx, client, activeTargets, http.MethodGet, "/printer/objects/query?configfile", nil, &cfgResp)
	}()
	wg.Wait()

	helpMap := make(map[string]string, len(helpResp.Result))
	if helpErr == nil {
		for k, v := range helpResp.Result {
			name := strings.TrimSpace(k)
			if name == "" {
				continue
			}
			helpMap[name] = strings.TrimSpace(v)
		}
	}

	macroSet := map[string]struct{}{}
	macroLowerSet := map[string]struct{}{}
	if objErr == nil {
		for _, obj := range objsResp.Result.Objects {
			const prefix = "gcode_macro "
			if len(obj) > len(prefix) && strings.EqualFold(obj[:len(prefix)], prefix) {
				macroName := strings.TrimSpace(obj[len(prefix):])
				if macroName != "" {
					macroSet[macroName] = struct{}{}
					macroLowerSet[strings.ToLower(macroName)] = struct{}{}
					if _, exists := helpMap[macroName]; !exists {
						helpMap[macroName] = ""
					}
				}
			}
		}
	}

	type macroConfigEntry struct {
		Gcode       string `json:"gcode"`
		Description string `json:"description"`
	}
	macroConfigMap := make(map[string]macroConfigEntry)
	if cfgErr == nil {
		for section, rawSection := range cfgResp.Result.Status.Configfile.Settings {
			const prefix = "gcode_macro "
			if len(section) > len(prefix) && strings.EqualFold(section[:len(prefix)], prefix) {
				macroName := strings.TrimSpace(section[len(prefix):])
				if macroName == "" {
					continue
				}
				var entry macroConfigEntry
				if err := json.Unmarshal(rawSection, &entry); err == nil {
					macroConfigMap[strings.ToLower(macroName)] = entry
				}
			}
		}
	}

	for macro := range macroSet {
		out.Macros = append(out.Macros, macro)
	}
	sort.Strings(out.Macros)

	out.MacroDetails = make([]MoonrakerGcodeMacro, 0, len(out.Macros))
	for _, macro := range out.Macros {
		cfgEntry := macroConfigMap[strings.ToLower(macro)]
		desc := strings.TrimSpace(cfgEntry.Description)
		if desc == "" {
			desc = strings.TrimSpace(helpMap[macro])
		}
		out.MacroDetails = append(out.MacroDetails, MoonrakerGcodeMacro{
			Name:        macro,
			Description: desc,
			Internal:    strings.HasPrefix(macro, "_"),
			Params:      ParseKlipperMacroParams(cfgEntry.Gcode),
		})
	}

	cmdNames := make([]string, 0, len(helpMap))
	for name := range helpMap {
		cmdNames = append(cmdNames, name)
	}
	sort.Strings(cmdNames)

	out.Commands = make([]MoonrakerGcodeCommand, 0, len(cmdNames))
	for _, name := range cmdNames {
		_, isMacro := macroLowerSet[strings.ToLower(name)]
		out.Commands = append(out.Commands, MoonrakerGcodeCommand{
			Name:    name,
			Help:    helpMap[name],
			IsMacro: isMacro,
		})
	}
	return out, nil
}
