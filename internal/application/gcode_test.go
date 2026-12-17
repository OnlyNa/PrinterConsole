package application

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"printer-console/internal/device"
)

func createTestMoonrakerDevice(t *testing.T, svc *Service, srvURL string) *device.Device {
	t.Helper()
	u, err := url.Parse(srvURL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)
	view, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:          "Gcode-Test-Printer",
		Host:          host,
		SSHPort:       22,
		SSHUser:       "anisoprint",
		AuthType:      device.AuthKey,
		MoonrakerPort: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &view.Device
}

func TestValidateGcodeScript(t *testing.T) {
	if _, err := ValidateGcodeScript("   \n  "); err == nil {
		t.Fatalf("expected error for blank script")
	}
	if _, err := ValidateGcodeScript("G28\x00"); err == nil {
		t.Fatalf("expected error for NUL control byte")
	}
	if _, err := ValidateGcodeScript(strings.Repeat("A", maxGcodeScriptBytes+1)); err == nil {
		t.Fatalf("expected error for oversized script")
	}
	got, err := ValidateGcodeScript("  M105\r\nG28  \r\n")
	if err != nil || got != "M105\nG28" {
		t.Fatalf("unexpected normalized script: %q, err=%v", got, err)
	}
}

func TestGcodeExecutionStoreCapabilitiesAndAudit(t *testing.T) {
	var executed []string
	var stopped bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Printer is ready"}}`))
		case "/printer/gcode/help":
			_, _ = w.Write([]byte(`{"result":{"STATUS":"Status report","MY_MACRO":"Run macro"}}`))
		case "/printer/objects/list":
			_, _ = w.Write([]byte(`{"result":{"objects":["gcode_macro MY_MACRO"]}}`))
		case "/server/gcode_store":
			_, _ = w.Write([]byte(`{"result":{"gcode_store":[{"message":"STATUS","time":100,"type":"command"}]}}`))
		case "/printer/gcode/script":
			var body struct {
				Script string `json:"script"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			executed = append(executed, body.Script)
			if body.Script == "FAIL" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Unknown command:\"FAIL\""}}`))
				return
			}
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		case "/printer/emergency_stop":
			stopped = true
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := newTestService(t)
	ctx := context.Background()
	dev := createTestMoonrakerDevice(t, svc, srv.URL)

	state, err := svc.GetGcodeConsoleState(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Reachable || state.KlippyState != "ready" || len(state.Macros) != 1 || len(state.Store) != 1 {
		t.Fatalf("unexpected console state: %+v", state)
	}

	res, err := svc.ExecuteGcode(ctx, dev.ID, "web-console", "M105\nSTATUS")
	if err != nil || !res.OK || len(executed) != 1 || executed[0] != "M105\nSTATUS" {
		t.Fatalf("ExecuteGcode failed: res=%+v err=%v", res, err)
	}

	if _, err := svc.ExecuteGcode(ctx, dev.ID, "web-console", "FAIL"); err == nil {
		t.Fatalf("expected error for FAIL gcode")
	}

	if err := svc.EmergencyStopGcode(ctx, dev.ID, "web-console"); err != nil || !stopped {
		t.Fatalf("EmergencyStopGcode failed: stopped=%v err=%v", stopped, err)
	}

	logs, err := svc.ListAuditLogs(ctx, dev.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var foundExec, foundErr, foundStop bool
	for _, l := range logs {
		if l.Action == "gcode.exec" && l.Result == "ok" && strings.Contains(l.ParamsSummary, "M105; STATUS") {
			foundExec = true
		}
		if l.Action == "gcode.exec" && l.Result == "error" {
			foundErr = true
		}
		if l.Action == "gcode.emergency_stop" && l.Result == "ok" {
			foundStop = true
		}
	}
	if !foundExec || !foundErr || !foundStop {
		t.Fatalf("missing expected audit logs: exec=%v err=%v stop=%v logs=%+v", foundExec, foundErr, foundStop, logs)
	}
}

func TestGcodeAuthRequiredAndPresetsLifecycle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	svc := newTestService(t)
	ctx := context.Background()
	dev := createTestMoonrakerDevice(t, svc, srv.URL)

	state, err := svc.GetGcodeConsoleState(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !state.AuthRequired {
		t.Fatalf("expected state.AuthRequired=true, got %+v", state)
	}
	if _, err := svc.ExecuteGcode(ctx, dev.ID, "web-console", "M105"); !errors.Is(err, ErrMoonrakerAuthRequired) {
		t.Fatalf("expected ErrMoonrakerAuthRequired, got %v", err)
	}

	// Preset CRUD
	p, err := svc.CreateGcodePreset(ctx, "web-console", GcodePresetInput{
		DeviceID:    dev.ID,
		Name:        "查温",
		Script:      "M105",
		Description: "检查温度",
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListGcodePresets(ctx, dev.ID)
	if err != nil || len(list) != 1 || list[0].ID != p.ID {
		t.Fatalf("unexpected preset list: %+v err=%v", list, err)
	}
	updated, err := svc.UpdateGcodePreset(ctx, "web-console", p.ID, GcodePresetInput{
		DeviceID: "",
		Name:     "全局查温",
		Script:   "M105",
	})
	if err != nil || updated.DeviceID != "" || updated.Name != "全局查温" {
		t.Fatalf("UpdateGcodePreset failed: %+v err=%v", updated, err)
	}
	if err := svc.DeleteGcodePreset(ctx, "web-console", p.ID); err != nil {
		t.Fatal(err)
	}
}
