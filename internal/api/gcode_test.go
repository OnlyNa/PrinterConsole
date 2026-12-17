package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestGcodeRESTEndpointsAndPresets(t *testing.T) {
	mrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Printer is ready"}}`))
		case "/printer/gcode/help":
			_, _ = w.Write([]byte(`{"result":{"STATUS":"Status report"}}`))
		case "/printer/objects/list":
			_, _ = w.Write([]byte(`{"result":{"objects":["gcode_macro START_PRINT"]}}`))
		case "/server/gcode_store":
			_, _ = w.Write([]byte(`{"result":{"gcode_store":[{"message":"STATUS","time":123,"type":"command"}]}}`))
		case "/printer/gcode/script":
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		case "/printer/emergency_stop":
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mrSrv.Close()

	u, _ := url.Parse(mrSrv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	st, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.DBPath = ":memory:"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sec, err := security.NewSecretStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := application.NewService(cfg, st, sec, log)
	defer svc.Close()

	view, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:          "API-Test-Printer",
		Host:          host,
		SSHPort:       22,
		SSHUser:       "anisoprint",
		AuthType:      device.AuthKey,
		MoonrakerPort: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	devID := view.Device.ID

	h := api.NewServer(cfg, svc, nil, nil, log).Handler()

	// 1. Console state
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/gcode/console", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET gcode/console failed: %d %s", rec.Code, rec.Body.String())
	}
	var state application.GcodeConsoleState
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if !state.Reachable || state.KlippyState != "ready" || len(state.Macros) != 1 || len(state.Store) != 1 {
		t.Fatalf("unexpected console state: %+v", state)
	}

	// 2. Execute G-code
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/gcode/execute", bytes.NewBufferString(`{"script":"M105"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST gcode/execute failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Emergency stop without confirmation must fail with 400
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/gcode/emergency-stop", bytes.NewBufferString(`{"confirmed":false}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unconfirmed emergency-stop, got %d", rec.Code)
	}

	// 4. Emergency stop with confirmed=true succeeds
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/gcode/emergency-stop", bytes.NewBufferString(`{"confirmed":true}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST emergency-stop failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Presets CRUD
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/gcode/presets", bytes.NewBufferString(`{"device_id":"`+devID+`","name":"查温","script":"M105"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST gcode/presets failed: %d %s", rec.Code, rec.Body.String())
	}
	var created storage.GcodePresetRecord
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/gcode/presets?device_id="+devID, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET gcode/presets failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:8080/api/v1/gcode/presets/"+created.ID, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE gcode/presets failed: %d %s", rec.Code, rec.Body.String())
	}
}
