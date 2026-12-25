package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"printer-console/internal/device"
)

func TestFetchMoonrakerWebcams_PrimaryAndFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/webcams/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"webcams": []map[string]any{
						{
							"uid":             "cam-1",
							"name":            "Chamber",
							"location":        "printer",
							"service":         "mjpegstreamer-adaptive",
							"enabled":         true,
							"target_fps":      15,
							"stream_url":      "/webcam/?action=stream",
							"snapshot_url":    "/webcam/?action=snapshot",
							"flip_horizontal": true,
							"flip_vertical":   false,
							"rotation":        180,
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base, cams, err := FetchMoonrakerWebcams(context.Background(), []string{srv.URL})
	if err != nil {
		t.Fatalf("FetchMoonrakerWebcams() error = %v", err)
	}
	if base != srv.URL {
		t.Fatalf("expected active base %q, got %q", srv.URL, base)
	}
	if len(cams) != 1 {
		t.Fatalf("expected 1 webcam, got %d", len(cams))
	}
	if cams[0].Name != "Chamber" || !cams[0].FlipHorizontal || cams[0].Rotation != 180 {
		t.Fatalf("unexpected webcam fields: %+v", cams[0])
	}

	// Fallback to Mainsail DB when /server/webcams/list returns 404.
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/server/database/item" && r.URL.Query().Get("namespace") == "mainsail" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"value": []map[string]any{
						{
							"name":        "LegacyCam",
							"stream_url":  "/webcam/?action=stream",
							"snapshot_url": "/webcam/?action=snapshot",
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer fallbackSrv.Close()

	_, fbCams, err := FetchMoonrakerWebcams(context.Background(), []string{fallbackSrv.URL})
	if err != nil {
		t.Fatalf("FetchMoonrakerWebcams(fallback) error = %v", err)
	}
	if len(fbCams) != 1 || fbCams[0].Name != "LegacyCam" || !fbCams[0].Enabled {
		t.Fatalf("unexpected fallback webcams: %+v", fbCams)
	}
}

func TestResolveDeviceCameraURLs(t *testing.T) {
	dev := &device.Device{
		Host:        "192.168.1.50",
		MDNSHostname: "printer-a.local",
		KnownIPs:    []string{"192.168.1.50", "10.0.0.12"},
	}

	// Relative path resolves against port 80, active Moonraker origin, and :8080 fallback.
	rel := ResolveDeviceCameraURLs(dev, "http://192.168.1.50:7125", "/webcam/?action=stream")
	if len(rel) < 3 {
		t.Fatalf("expected >= 3 candidate URLs, got %v", rel)
	}
	if rel[0] != "http://192.168.1.50/webcam/?action=stream" {
		t.Fatalf("unexpected first candidate: %q", rel[0])
	}

	// Loopback host in Moonraker config is rewritten to the device's host.
	loopback := ResolveDeviceCameraURLs(dev, "", "http://127.0.0.1:8080/?action=stream")
	if len(loopback) != 1 || loopback[0] != "http://192.168.1.50:8080/?action=stream" {
		t.Fatalf("expected loopback rewrite, got %v", loopback)
	}

	// Unrelated external host is rejected to prevent SSRF.
	ssrf := ResolveDeviceCameraURLs(dev, "", "http://169.254.169.254/latest/meta-data/")
	if len(ssrf) != 0 {
		t.Fatalf("expected SSRF URL to be rejected, got %v", ssrf)
	}
}
