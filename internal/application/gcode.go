package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"printer-console/internal/device"
	"printer-console/internal/discovery"
	"printer-console/internal/storage"
)

const (
	maxGcodeScriptBytes = 16 * 1024
	maxPresetNameRunes  = 64
	maxPresetDescRunes  = 240
)

var (
	ErrMoonrakerAuthRequired = errors.New("moonraker authentication required")
	ErrMoonrakerUnreachable  = errors.New("moonraker unreachable")
)

type GcodeConsoleState struct {
	DeviceID     string                               `json:"device_id"`
	Endpoint     string                               `json:"endpoint"`
	Reachable    bool                                 `json:"reachable"`
	AuthRequired bool                                 `json:"auth_required,omitempty"`
	Error        string                               `json:"error,omitempty"`
	KlippyState  string                               `json:"klippy_state,omitempty"`
	StateMessage string                               `json:"state_message,omitempty"`
	Commands     []discovery.MoonrakerGcodeCommand    `json:"commands"`
	Macros       []string                             `json:"macros"`
	MacroDetails []discovery.MoonrakerGcodeMacro      `json:"macro_details"`
	Store        []discovery.MoonrakerGcodeStoreEntry `json:"store"`
}

type GcodeExecResult struct {
	OK         bool   `json:"ok"`
	Script     string `json:"script"`
	DurationMs int64  `json:"duration_ms"`
}

type GcodePresetInput struct {
	DeviceID    string `json:"device_id"`
	Name        string `json:"name"`
	Script      string `json:"script"`
	Description string `json:"description"`
	SortOrder   int    `json:"sort_order"`
}

func moonrakerURLsForDevice(dev *device.Device) []string {
	if dev == nil {
		return nil
	}
	return discovery.MoonrakerBaseURLs(dev.Host, dev.MoonrakerPort, dev.MoonrakerHTTPSPort, dev.MoonrakerRoutePrefix)
}

func wrapMoonrakerError(err error) error {
	if err == nil {
		return nil
	}
	var reqErr *discovery.MoonrakerRequestError
	if errors.As(err, &reqErr) {
		if reqErr.AuthRequired {
			return fmt.Errorf("%w: %s", ErrMoonrakerAuthRequired, reqErr.Message)
		}
		if reqErr.Unreachable {
			return fmt.Errorf("%w: %s", ErrMoonrakerUnreachable, reqErr.Message)
		}
	}
	return err
}

// ValidateGcodeScript normalizes line endings and validates size/character safety.
func ValidateGcodeScript(raw string) (string, error) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	norm = strings.TrimSpace(norm)
	if norm == "" {
		return "", fmt.Errorf("gcode script is required")
	}
	if len(norm) > maxGcodeScriptBytes {
		return "", fmt.Errorf("gcode script exceeds %d bytes", maxGcodeScriptBytes)
	}
	if !utf8.ValidString(norm) {
		return "", fmt.Errorf("gcode script must be valid UTF-8")
	}
	for _, r := range norm {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return "", fmt.Errorf("gcode script contains unsupported control character")
		}
	}
	return norm, nil
}

func summarizeGcodeForAudit(script string) string {
	lines := strings.Split(script, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t != "" {
			parts = append(parts, t)
		}
	}
	joined := strings.Join(parts, "; ")
	if len(joined) > 160 {
		return joined[:157] + "..."
	}
	return joined
}

func (s *Service) GetGcodeConsoleState(ctx context.Context, deviceID string) (GcodeConsoleState, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return GcodeConsoleState{}, err
	}
	urls := moonrakerURLsForDevice(dev)
	endpoint := ""
	if len(urls) > 0 {
		endpoint = urls[0]
	}
	out := GcodeConsoleState{
		DeviceID:     dev.ID,
		Endpoint:     endpoint,
		Commands:     []discovery.MoonrakerGcodeCommand{},
		Macros:       []string{},
		MacroDetails: []discovery.MoonrakerGcodeMacro{},
		Store:        []discovery.MoonrakerGcodeStoreEntry{},
	}

	var (
		caps         discovery.MoonrakerGcodeCapabilities
		capErr       error
		storeEntries []discovery.MoonrakerGcodeStoreEntry
		storeErr     error
		wg           sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		caps, capErr = discovery.FetchMoonrakerGcodeCapabilities(ctx, urls)
	}()
	go func() {
		defer wg.Done()
		storeEntries, storeErr = discovery.FetchMoonrakerGcodeStore(ctx, urls, 120)
	}()
	wg.Wait()

	if capErr != nil {
		var reqErr *discovery.MoonrakerRequestError
		if errors.As(capErr, &reqErr) {
			out.AuthRequired = reqErr.AuthRequired
			out.Reachable = !reqErr.Unreachable
			out.Error = reqErr.Message
		} else {
			out.Error = capErr.Error()
		}
		return out, nil
	}

	out.Reachable = true
	out.KlippyState = caps.KlippyState
	out.StateMessage = caps.StateMessage
	out.Commands = caps.Commands
	out.Macros = caps.Macros
	if caps.MacroDetails != nil {
		out.MacroDetails = caps.MacroDetails
	}
	if storeErr == nil && storeEntries != nil {
		out.Store = storeEntries
	}
	return out, nil
}

func (s *Service) GetGcodeStore(ctx context.Context, deviceID string, count int) ([]discovery.MoonrakerGcodeStoreEntry, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	entries, err := discovery.FetchMoonrakerGcodeStore(ctx, moonrakerURLsForDevice(dev), count)
	if err != nil {
		return nil, wrapMoonrakerError(err)
	}
	return entries, nil
}

func (s *Service) ExecuteGcode(ctx context.Context, deviceID, clientID, rawScript string) (GcodeExecResult, error) {
	if s.Firmware.Busy(deviceID) {
		return GcodeExecResult{}, errors.New("固件任务尚未完成")
	}
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return GcodeExecResult{}, err
	}
	script, err := ValidateGcodeScript(rawScript)
	if err != nil {
		s.audit.Record(ctx, storage.AuditRecord{
			ActorType:     "web",
			ClientID:      clientID,
			DeviceID:      deviceID,
			Action:        "gcode.exec",
			ParamsSummary: "invalid_script",
			Result:        "denied",
			ErrorMsg:      err.Error(),
		})
		return GcodeExecResult{}, err
	}

	start := time.Now()
	err = discovery.ExecuteMoonrakerGcode(ctx, moonrakerURLsForDevice(dev), script)
	durMs := time.Since(start).Milliseconds()

	result := "ok"
	errMsg := ""
	if err != nil {
		result = "error"
		errMsg = err.Error()
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "gcode.exec",
		ParamsSummary: fmt.Sprintf("script=%q duration_ms=%d", summarizeGcodeForAudit(script), durMs),
		Result:        result,
		ErrorMsg:      errMsg,
	})
	if err != nil {
		return GcodeExecResult{}, wrapMoonrakerError(err)
	}
	return GcodeExecResult{
		OK:         true,
		Script:     script,
		DurationMs: durMs,
	}, nil
}

func (s *Service) EmergencyStopGcode(ctx context.Context, deviceID, clientID string) error {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	err = discovery.EmergencyStopMoonraker(ctx, moonrakerURLsForDevice(dev))
	result := "ok"
	errMsg := ""
	if err != nil {
		result = "error"
		errMsg = err.Error()
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "gcode.emergency_stop",
		ParamsSummary: "M112 / emergency_stop",
		Result:        result,
		ErrorMsg:      errMsg,
	})
	return wrapMoonrakerError(err)
}

func (s *Service) normalizeGcodePresetInput(ctx context.Context, in GcodePresetInput) (GcodePresetInput, error) {
	in.DeviceID = strings.TrimSpace(in.DeviceID)
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)

	if in.Name == "" {
		return in, fmt.Errorf("preset name is required")
	}
	if utf8.RuneCountInString(in.Name) > maxPresetNameRunes {
		return in, fmt.Errorf("preset name exceeds %d characters", maxPresetNameRunes)
	}
	if utf8.RuneCountInString(in.Description) > maxPresetDescRunes {
		return in, fmt.Errorf("preset description exceeds %d characters", maxPresetDescRunes)
	}
	script, err := ValidateGcodeScript(in.Script)
	if err != nil {
		return in, err
	}
	in.Script = script

	if in.DeviceID != "" {
		if _, err := s.store.GetDevice(ctx, in.DeviceID); err != nil {
			return in, err
		}
	}
	return in, nil
}

func (s *Service) ListGcodePresets(ctx context.Context, deviceID string) ([]*storage.GcodePresetRecord, error) {
	return s.store.ListGcodePresets(ctx, deviceID)
}

func (s *Service) CreateGcodePreset(ctx context.Context, clientID string, in GcodePresetInput) (*storage.GcodePresetRecord, error) {
	norm, err := s.normalizeGcodePresetInput(ctx, in)
	if err != nil {
		return nil, err
	}
	rec := &storage.GcodePresetRecord{
		ID:          "gp-" + uuid.NewString()[:8],
		DeviceID:    norm.DeviceID,
		Name:        norm.Name,
		Script:      norm.Script,
		Description: norm.Description,
		SortOrder:   norm.SortOrder,
	}
	if err := s.store.CreateGcodePreset(ctx, rec); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      norm.DeviceID,
		Action:        "gcode.preset_create",
		ParamsSummary: fmt.Sprintf("name=%q scope=%s", rec.Name, presetScopeLabel(rec.DeviceID)),
		Result:        "ok",
	})
	return rec, nil
}

func (s *Service) UpdateGcodePreset(ctx context.Context, clientID, id string, in GcodePresetInput) (*storage.GcodePresetRecord, error) {
	existing, err := s.store.GetGcodePreset(ctx, id)
	if err != nil {
		return nil, err
	}
	norm, err := s.normalizeGcodePresetInput(ctx, in)
	if err != nil {
		return nil, err
	}
	existing.DeviceID = norm.DeviceID
	existing.Name = norm.Name
	existing.Script = norm.Script
	existing.Description = norm.Description
	existing.SortOrder = norm.SortOrder
	if err := s.store.UpdateGcodePreset(ctx, existing); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      existing.DeviceID,
		Action:        "gcode.preset_update",
		ParamsSummary: fmt.Sprintf("id=%s name=%q scope=%s", existing.ID, existing.Name, presetScopeLabel(existing.DeviceID)),
		Result:        "ok",
	})
	return existing, nil
}

func (s *Service) DeleteGcodePreset(ctx context.Context, clientID, id string) error {
	existing, err := s.store.GetGcodePreset(ctx, id)
	if err != nil {
		return err
	}
	if err := s.store.DeleteGcodePreset(ctx, id); err != nil {
		return err
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      existing.DeviceID,
		Action:        "gcode.preset_delete",
		ParamsSummary: fmt.Sprintf("id=%s name=%q", existing.ID, existing.Name),
		Result:        "ok",
	})
	return nil
}

func presetScopeLabel(deviceID string) string {
	if deviceID == "" {
		return "global"
	}
	return "device"
}
