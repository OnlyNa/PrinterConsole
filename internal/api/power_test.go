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

func TestDevicePowerRESTEndpoints(t *testing.T) {
	mrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Ready"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/machine/system_info":
			_, _ = w.Write([]byte(`{
				"result": {
					"system_info": {
						"available_services": ["moonraker", "klipper", "crowsnest"],
						"service_state": {
							"klipper": {"active_state": "active", "sub_state": "running"},
							"moonraker": {"active_state": "active", "sub_state": "running"}
						}
					}
				}
			}`))
		case r.Method == http.MethodPost && (r.URL.Path == "/printer/firmware_restart" ||
			r.URL.Path == "/machine/services/restart" ||
			r.URL.Path == "/machine/reboot"):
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
		Name:          "Power-Test-Printer",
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

	// 1. Overview
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/power/overview", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET power/overview failed: %d %s", rec.Code, rec.Body.String())
	}
	var overview application.DevicePowerOverview
	if err := json.Unmarshal(rec.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if !overview.Reachable || overview.KlippyState != "ready" || len(overview.Services) != 3 {
		t.Fatalf("unexpected overview: %+v", overview)
	}

	// 2. Action without confirmed=true fails with 400
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/power/action", bytes.NewBufferString(`{"action":"firmware_restart","confirmed":false}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unconfirmed power action, got %d", rec.Code)
	}

	// 3. Stopping moonraker is denied
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/power/action", bytes.NewBufferString(`{"action":"service_stop","service":"moonraker","confirmed":true}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("expected stopping moonraker to fail, got 200")
	}

	// 4. Confirmed firmware_restart & service_restart succeed
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/power/action", bytes.NewBufferString(`{"action":"firmware_restart","confirmed":true}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST firmware_restart failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices/"+devID+"/power/action", bytes.NewBufferString(`{"action":"service_restart","service":"klipper","confirmed":true}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST service_restart failed: %d %s", rec.Code, rec.Body.String())
	}
}
