package api_test

import (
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
	"time"

	"printer-console/internal/api"
	"printer-console/internal/application"
	"printer-console/internal/config"
	"printer-console/internal/device"
	"printer-console/internal/security"
	"printer-console/internal/storage"
)

func TestDeviceCameraEndpoints(t *testing.T) {
	mockMoonraker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/webcams/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"webcams": []map[string]any{
						{
							"uid":             "cam-main",
							"name":            "机内摄像头",
							"service":         "mjpegstreamer",
							"enabled":         true,
							"stream_url":      "/webcam/?action=stream",
							"snapshot_url":    "/webcam/?action=snapshot",
							"flip_horizontal": true,
							"rotation":        90,
						},
					},
				},
			})
		case "/webcam/":
			switch r.URL.Query().Get("action") {
			case "snapshot":
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte("fake-jpeg-bytes"))
			case "stream":
				w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
				_, _ = w.Write([]byte("--frame\r\nContent-Type: image/jpeg\r\n\r\nframe1\r\n"))
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockMoonraker.Close()

	u, err := url.Parse(mockMoonraker.URL)
	if err != nil {
		t.Fatalf("parse mock url: %v", err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}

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

	created, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:          "CamPrinter",
		Host:          host,
		SSHPort:       22,
		SSHUser:       "anisoprint",
		AuthType:      device.AuthKey,
		MoonrakerPort: port,
	})
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}

	handler := api.NewServer(cfg, svc, nil, nil, log).Handler()

	// 1. List cameras
	reqList := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/devices/"+created.Device.ID+"/cameras", nil)
	recList := httptest.NewRecorder()
	handler.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /cameras status = %d, body = %s", recList.Code, recList.Body.String())
	}
	var state application.DeviceCamerasState
	if err := json.Unmarshal(recList.Body.Bytes(), &state); err != nil {
		t.Fatalf("unmarshal cameras state: %v", err)
	}
	if !state.Reachable || len(state.Cameras) != 1 {
		t.Fatalf("unexpected cameras state: %+v", state)
	}
	if state.Cameras[0].Name != "机内摄像头" || !state.Cameras[0].FlipHorizontal || state.Cameras[0].Rotation != 90 {
		t.Fatalf("unexpected camera metadata: %+v", state.Cameras[0])
	}

	// 2. Snapshot proxy + download header
	reqSnap := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/devices/"+created.Device.ID+"/camera/snapshot?cam=cam-main&download=1", nil)
	recSnap := httptest.NewRecorder()
	handler.ServeHTTP(recSnap, reqSnap)
	if recSnap.Code != http.StatusOK {
		t.Fatalf("GET /camera/snapshot status = %d, body = %s", recSnap.Code, recSnap.Body.String())
	}
	if recSnap.Body.String() != "fake-jpeg-bytes" {
		t.Fatalf("unexpected snapshot body: %q", recSnap.Body.String())
	}
	if recSnap.Header().Get("Content-Disposition") == "" {
		t.Fatalf("expected Content-Disposition header for download=1")
	}

	// 3. Stream proxy
	reqStream := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/devices/"+created.Device.ID+"/camera/stream?cam=cam-main", nil)
	recStream := httptest.NewRecorder()
	handler.ServeHTTP(recStream, reqStream)
	if recStream.Code != http.StatusOK {
		t.Fatalf("GET /camera/stream status = %d, body = %s", recStream.Code, recStream.Body.String())
	}
	if ct := recStream.Header().Get("Content-Type"); ct != "multipart/x-mixed-replace; boundary=frame" {
		t.Fatalf("unexpected stream Content-Type: %q", ct)
	}
	if recStream.Body.String() == "" {
		t.Fatalf("expected non-empty stream body")
	}
	if recStream.Header().Get("Connection") != "close" {
		t.Fatalf("expected Connection: close header on stream response, got %q", recStream.Header().Get("Connection"))
	}
}

func TestDeviceCameraStream_ClientCancelStopsHangingUpstream(t *testing.T) {
	upstreamStarted := make(chan struct{}, 1)
	mockMoonraker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/webcams/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"webcams": []map[string]any{
						{
							"uid":        "cam-hang",
							"name":       "HangCam",
							"service":    "mjpegstreamer",
							"enabled":    true,
							"stream_url": "/webcam/?action=stream",
						},
					},
				},
			})
		case "/webcam/":
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case upstreamStarted <- struct{}{}:
			default:
			}
			// Stall indefinitely until the client cancels the request.
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockMoonraker.Close()

	u, err := url.Parse(mockMoonraker.URL)
	if err != nil {
		t.Fatalf("parse mock url: %v", err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}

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

	created, err := svc.CreateDevice(context.Background(), device.DeviceInput{
		Name:          "HangPrinter",
		Host:          host,
		SSHPort:       22,
		SSHUser:       "anisoprint",
		AuthType:      device.AuthKey,
		MoonrakerPort: port,
	})
	if err != nil {
		t.Fatalf("CreateDevice: %v", err)
	}

	handler := api.NewServer(cfg, svc, nil, nil, log).Handler()
	reqCtx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/devices/"+created.Device.ID+"/camera/stream?cam=cam-hang", nil).WithContext(reqCtx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()

	select {
	case <-upstreamStarted:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for upstream camera stream to start")
	}

	// Cancel client request while upstream is stalled; handler must exit promptly.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("camera stream handler did not exit promptly after client cancellation")
	}
}
