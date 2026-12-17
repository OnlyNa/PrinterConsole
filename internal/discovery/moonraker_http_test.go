package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMoonrakerBaseURLs(t *testing.T) {
	urls := MoonrakerBaseURLs("192.168.1.50", 7125, 7130, "/printer2/")
	if len(urls) != 2 || urls[0] != "http://192.168.1.50:7125/printer2" || urls[1] != "https://192.168.1.50:7130/printer2" {
		t.Fatalf("unexpected URLs: %#v", urls)
	}

	fallback := MoonrakerBaseURLs("fe80::1", 0, 0, "../bad")
	if len(fallback) != 1 || fallback[0] != "http://[fe80::1]:7125" {
		t.Fatalf("unexpected fallback URLs: %#v", fallback)
	}
}

func TestExecuteMoonrakerGcodeAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/printer/gcode/script":
			var body struct {
				Script string `json:"script"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if body.Script == "BAD_CMD" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Unknown command:\"BAD_CMD\""}}`))
				return
			}
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		case "/auth/printer/gcode/script":
			w.WriteHeader(http.StatusUnauthorized)
		case "/ok/printer/emergency_stop":
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := ExecuteMoonrakerGcode(context.Background(), []string{srv.URL + "/ok"}, "STATUS"); err != nil {
		t.Fatalf("expected ok gcode exec, got: %v", err)
	}

	err := ExecuteMoonrakerGcode(context.Background(), []string{srv.URL + "/ok"}, "BAD_CMD")
	var reqErr *MoonrakerRequestError
	if !errors.As(err, &reqErr) || reqErr.StatusCode != http.StatusBadRequest || reqErr.Message != `Unknown command:"BAD_CMD"` {
		t.Fatalf("expected Moonraker error message, got: %v", err)
	}

	err = ExecuteMoonrakerGcode(context.Background(), []string{srv.URL + "/auth"}, "STATUS")
	if !errors.As(err, &reqErr) || !reqErr.AuthRequired {
		t.Fatalf("expected AuthRequired error, got: %v", err)
	}

	if err := EmergencyStopMoonraker(context.Background(), []string{srv.URL + "/ok"}); err != nil {
		t.Fatalf("expected ok emergency stop, got: %v", err)
	}
}

func TestFetchMoonrakerGcodeStoreAndCapabilities(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/gcode_store":
			_, _ = w.Write([]byte(`{
				"result": {
					"gcode_store": [
						{"message": "STATUS", "time": 1700000000.5, "type": "command"},
						{"message": "// Klipper state: Ready", "time": 1700000000.6, "type": "response"}
					]
				}
			}`))
		case "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Printer is ready"}}`))
		case "/printer/gcode/help":
			_, _ = w.Write([]byte(`{"result":{"STATUS":"Report the printer status","PRINT_START":"Custom start macro"}}`))
		case "/printer/objects/list":
			_, _ = w.Write([]byte(`{"result":{"objects":["toolhead","gcode_macro PRINT_START","gcode_macro LOAD_FILAMENT"]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := FetchMoonrakerGcodeStore(context.Background(), []string{srv.URL}, 50)
	if err != nil {
		t.Fatalf("FetchMoonrakerGcodeStore failed: %v", err)
	}
	if len(store) != 2 || store[0].Message != "STATUS" || store[1].Type != "response" {
		t.Fatalf("unexpected gcode_store: %#v", store)
	}

	caps, err := FetchMoonrakerGcodeCapabilities(context.Background(), []string{srv.URL})
	if err != nil {
		t.Fatalf("FetchMoonrakerGcodeCapabilities failed: %v", err)
	}
	if caps.KlippyState != "ready" || caps.StateMessage != "Printer is ready" {
		t.Fatalf("unexpected state: %+v", caps)
	}
	if len(caps.Macros) != 2 || caps.Macros[0] != "LOAD_FILAMENT" || caps.Macros[1] != "PRINT_START" {
		t.Fatalf("unexpected macros: %#v", caps.Macros)
	}
	if len(caps.Commands) != 3 {
		t.Fatalf("expected 3 merged commands, got: %#v", caps.Commands)
	}
}
