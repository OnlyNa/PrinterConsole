package discovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var validMoonrakerServicePattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

// MoonrakerServiceStatus represents one systemd service managed by Moonraker.
type MoonrakerServiceStatus struct {
	Name        string `json:"name"`
	ActiveState string `json:"active_state,omitempty"`
	SubState    string `json:"sub_state,omitempty"`
}

// MoonrakerPowerOverview summarizes Klippy state and manageable host services.
type MoonrakerPowerOverview struct {
	Endpoint     string                   `json:"endpoint"`
	Reachable    bool                     `json:"reachable"`
	AuthRequired bool                     `json:"auth_required,omitempty"`
	Error        string                   `json:"error,omitempty"`
	KlippyState  string                   `json:"klippy_state,omitempty"`
	StateMessage string                   `json:"state_message,omitempty"`
	Services     []MoonrakerServiceStatus `json:"services"`
}

// ValidateMoonrakerServiceName checks whether a systemd service name is safe to pass to Moonraker.
func ValidateMoonrakerServiceName(service string) (string, error) {
	trimmed := strings.TrimSpace(service)
	if trimmed == "" {
		return "", fmt.Errorf("service name is required")
	}
	if !validMoonrakerServicePattern.MatchString(trimmed) {
		return "", fmt.Errorf("invalid service name %q", trimmed)
	}
	return trimmed, nil
}

func serviceSortWeight(name string) int {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "klipper":
		return 0
	case "moonraker":
		return 1
	case "klipperscreen":
		return 2
	case "crowsnest":
		return 3
	default:
		return 10
	}
}

// FetchMoonrakerPowerOverview queries Klippy state and Moonraker system services.
func FetchMoonrakerPowerOverview(ctx context.Context, baseURLs []string) (MoonrakerPowerOverview, error) {
	timeout := 4 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	out := MoonrakerPowerOverview{
		Services: []MoonrakerServiceStatus{},
	}
	if len(baseURLs) > 0 {
		out.Endpoint = baseURLs[0]
	}

	var infoResp struct {
		Result struct {
			State        string `json:"state"`
			StateMessage string `json:"state_message"`
		} `json:"result"`
	}
	activeBase, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodGet, "/printer/info", nil, &infoResp)
	if err != nil {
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

	out.Endpoint = activeBase
	out.Reachable = true

	var sysResp struct {
		Result struct {
			SystemInfo struct {
				AvailableServices []string `json:"available_services"`
				ServiceState      map[string]struct {
					ActiveState string `json:"active_state"`
					SubState    string `json:"sub_state"`
				} `json:"service_state"`
			} `json:"system_info"`
		} `json:"result"`
	}
	var sysErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, sysErr = doMoonrakerJSON(reqCtx, client, []string{activeBase}, http.MethodGet, "/machine/system_info", nil, &sysResp)
	}()
	wg.Wait()

	if sysErr == nil {
		seen := make(map[string]struct{})
		services := make([]MoonrakerServiceStatus, 0, len(sysResp.Result.SystemInfo.AvailableServices))
		for _, rawName := range sysResp.Result.SystemInfo.AvailableServices {
			name := strings.TrimSpace(rawName)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			st := sysResp.Result.SystemInfo.ServiceState[name]
			services = append(services, MoonrakerServiceStatus{
				Name:        name,
				ActiveState: strings.TrimSpace(st.ActiveState),
				SubState:    strings.TrimSpace(st.SubState),
			})
		}
		for rawName, st := range sysResp.Result.SystemInfo.ServiceState {
			name := strings.TrimSpace(rawName)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			services = append(services, MoonrakerServiceStatus{
				Name:        name,
				ActiveState: strings.TrimSpace(st.ActiveState),
				SubState:    strings.TrimSpace(st.SubState),
			})
		}
		sort.Slice(services, func(i, j int) bool {
			wi, wj := serviceSortWeight(services[i].Name), serviceSortWeight(services[j].Name)
			if wi != wj {
				return wi < wj
			}
			return strings.ToLower(services[i].Name) < strings.ToLower(services[j].Name)
		})
		out.Services = services
	}

	return out, nil
}

func isTransientDisconnectDuringRestart(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset")
}

// RestartMoonrakerKlipper invokes Moonraker's /printer/restart endpoint.
func RestartMoonrakerKlipper(ctx context.Context, baseURLs []string) error {
	timeout := 10 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/printer/restart", map[string]any{}, nil)
	return err
}

// FirmwareRestartMoonraker invokes Moonraker's /printer/firmware_restart endpoint.
func FirmwareRestartMoonraker(ctx context.Context, baseURLs []string) error {
	timeout := 10 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/printer/firmware_restart", map[string]any{}, nil)
	return err
}

// ControlMoonrakerService invokes /machine/services/{action}?service={name}.
// Action must be one of "start", "stop", or "restart".
func ControlMoonrakerService(ctx context.Context, baseURLs []string, service, action string) error {
	cleanSvc, err := ValidateMoonrakerServiceName(service)
	if err != nil {
		return err
	}
	cleanAction := strings.ToLower(strings.TrimSpace(action))
	switch cleanAction {
	case "start", "stop", "restart":
	default:
		return fmt.Errorf("unsupported service action %q", action)
	}

	timeout := 15 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	path := fmt.Sprintf("/machine/services/%s?service=%s", cleanAction, url.QueryEscape(cleanSvc))
	_, err = doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, path, map[string]any{}, nil)
	if err != nil && strings.EqualFold(cleanSvc, "moonraker") && cleanAction == "restart" && isTransientDisconnectDuringRestart(err) {
		// Moonraker may tear down its own HTTP server immediately while restarting.
		return nil
	}
	return err
}

// RebootMoonrakerHost invokes Moonraker's /machine/reboot endpoint.
func RebootMoonrakerHost(ctx context.Context, baseURLs []string) error {
	timeout := 10 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/machine/reboot", map[string]any{}, nil)
	if err != nil && isTransientDisconnectDuringRestart(err) {
		return nil
	}
	return err
}

// ShutdownMoonrakerHost invokes Moonraker's /machine/shutdown endpoint.
func ShutdownMoonrakerHost(ctx context.Context, baseURLs []string) error {
	timeout := 10 * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := newMoonrakerHTTPClient(timeout)
	_, err := doMoonrakerJSON(reqCtx, client, baseURLs, http.MethodPost, "/machine/shutdown", map[string]any{}, nil)
	if err != nil && isTransientDisconnectDuringRestart(err) {
		return nil
	}
	return err
}
