package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"printer-console/internal/discovery"
	"printer-console/internal/storage"
)

type PowerActionType string

const (
	PowerActionKlipperRestart  PowerActionType = "klipper_restart"
	PowerActionFirmwareRestart PowerActionType = "firmware_restart"
	PowerActionServiceRestart  PowerActionType = "service_restart"
	PowerActionServiceStart    PowerActionType = "service_start"
	PowerActionServiceStop     PowerActionType = "service_stop"
	PowerActionHostReboot      PowerActionType = "host_reboot"
	PowerActionHostShutdown    PowerActionType = "host_shutdown"
)

type DevicePowerOverview struct {
	DeviceID     string                             `json:"device_id"`
	Endpoint     string                             `json:"endpoint"`
	Reachable    bool                               `json:"reachable"`
	AuthRequired bool                               `json:"auth_required,omitempty"`
	Error        string                             `json:"error,omitempty"`
	KlippyState  string                             `json:"klippy_state,omitempty"`
	StateMessage string                             `json:"state_message,omitempty"`
	Services     []discovery.MoonrakerServiceStatus `json:"services"`
}

type DevicePowerActionInput struct {
	Action  PowerActionType `json:"action"`
	Service string          `json:"service,omitempty"`
}

type DevicePowerActionResult struct {
	OK         bool            `json:"ok"`
	Action     PowerActionType `json:"action"`
	Service    string          `json:"service,omitempty"`
	DurationMs int64           `json:"duration_ms"`
}

func (s *Service) GetDevicePowerOverview(ctx context.Context, deviceID string) (DevicePowerOverview, error) {
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return DevicePowerOverview{}, err
	}
	urls := moonrakerURLsForDevice(dev)
	endpoint := ""
	if len(urls) > 0 {
		endpoint = urls[0]
	}
	out := DevicePowerOverview{
		DeviceID: dev.ID,
		Endpoint: endpoint,
		Services: []discovery.MoonrakerServiceStatus{},
	}

	overview, err := discovery.FetchMoonrakerPowerOverview(ctx, urls)
	if err != nil {
		var reqErr *discovery.MoonrakerRequestError
		if errors.As(err, &reqErr) {
			out.AuthRequired = reqErr.AuthRequired
			out.Reachable = !reqErr.Unreachable
			out.Error = reqErr.Message
		} else {
			out.Error = err.Error()
		}
		return out, nil
	}

	out.Endpoint = overview.Endpoint
	out.Reachable = overview.Reachable
	out.KlippyState = overview.KlippyState
	out.StateMessage = overview.StateMessage
	if overview.Services != nil {
		out.Services = overview.Services
	}
	return out, nil
}

func (s *Service) ExecuteDevicePowerAction(ctx context.Context, deviceID, clientID string, in DevicePowerActionInput) (DevicePowerActionResult, error) {
	if s.Firmware.Busy(deviceID) {
		return DevicePowerActionResult{}, errors.New("固件任务尚未完成，暂不允许执行重启或电源操作")
	}
	dev, err := s.store.GetDevice(ctx, deviceID)
	if err != nil {
		return DevicePowerActionResult{}, err
	}

	action := PowerActionType(strings.ToLower(strings.TrimSpace(string(in.Action))))
	serviceName := strings.TrimSpace(in.Service)
	switch action {
	case PowerActionKlipperRestart, PowerActionFirmwareRestart, PowerActionHostReboot, PowerActionHostShutdown:
		serviceName = ""
	case PowerActionServiceRestart, PowerActionServiceStart, PowerActionServiceStop:
		cleanSvc, valErr := discovery.ValidateMoonrakerServiceName(serviceName)
		if valErr != nil {
			s.audit.Record(ctx, storage.AuditRecord{
				ActorType:     "web",
				ClientID:      clientID,
				DeviceID:      deviceID,
				Action:        "power." + string(action),
				ParamsSummary: fmt.Sprintf("service=%q", serviceName),
				Result:        "denied",
				ErrorMsg:      valErr.Error(),
			})
			return DevicePowerActionResult{}, valErr
		}
		serviceName = cleanSvc
		if action == PowerActionServiceStop && strings.EqualFold(serviceName, "moonraker") {
			denyErr := errors.New("为防止远程管理失联，不允许停止 moonraker 服务，仅支持重启")
			s.audit.Record(ctx, storage.AuditRecord{
				ActorType:     "web",
				ClientID:      clientID,
				DeviceID:      deviceID,
				Action:        "power." + string(action),
				ParamsSummary: fmt.Sprintf("service=%q", serviceName),
				Result:        "denied",
				ErrorMsg:      denyErr.Error(),
			})
			return DevicePowerActionResult{}, denyErr
		}
	default:
		return DevicePowerActionResult{}, fmt.Errorf("unsupported power action %q", in.Action)
	}

	urls := moonrakerURLsForDevice(dev)
	start := time.Now()
	switch action {
	case PowerActionKlipperRestart:
		err = discovery.RestartMoonrakerKlipper(ctx, urls)
	case PowerActionFirmwareRestart:
		err = discovery.FirmwareRestartMoonraker(ctx, urls)
	case PowerActionServiceRestart:
		err = discovery.ControlMoonrakerService(ctx, urls, serviceName, "restart")
	case PowerActionServiceStart:
		err = discovery.ControlMoonrakerService(ctx, urls, serviceName, "start")
	case PowerActionServiceStop:
		err = discovery.ControlMoonrakerService(ctx, urls, serviceName, "stop")
	case PowerActionHostReboot:
		err = discovery.RebootMoonrakerHost(ctx, urls)
	case PowerActionHostShutdown:
		err = discovery.ShutdownMoonrakerHost(ctx, urls)
	}
	durMs := time.Since(start).Milliseconds()

	result := "ok"
	errMsg := ""
	if err != nil {
		result = "error"
		errMsg = err.Error()
	}
	summary := fmt.Sprintf("action=%s duration_ms=%d", action, durMs)
	if serviceName != "" {
		summary = fmt.Sprintf("action=%s service=%s duration_ms=%d", action, serviceName, durMs)
	}
	s.audit.Record(ctx, storage.AuditRecord{
		ActorType:     "web",
		ClientID:      clientID,
		DeviceID:      deviceID,
		Action:        "power." + string(action),
		ParamsSummary: summary,
		Result:        result,
		ErrorMsg:      errMsg,
	})
	if err != nil {
		return DevicePowerActionResult{}, wrapMoonrakerError(err)
	}
	return DevicePowerActionResult{
		OK:         true,
		Action:     action,
		Service:    serviceName,
		DurationMs: durMs,
	}, nil
}
