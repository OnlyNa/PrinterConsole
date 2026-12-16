package discovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchMoonrakerPrintJobStatesAndUnavailableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/printing/printer/objects/query":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"result": {
					"status": {
						"print_stats": {"state": "printing", "filename": "bracket.gcode", "print_duration": 185.5},
						"virtual_sdcard": {"progress": 0.42}
					}
				}
			}`))
		case "/paused/printer/objects/query":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"result": {
					"status": {
						"print_stats": {"state": "paused", "filename": "cover.gcode"},
						"virtual_sdcard": {"progress": 0.75}
					}
				}
			}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	st1 := FetchMoonrakerPrintJob(context.Background(), srv.URL+"/printing")
	if !st1.Available || st1.State != "printing" || st1.Filename != "bracket.gcode" || st1.Progress != 0.42 {
		t.Fatalf("unexpected printing job result: %+v", st1)
	}

	st2 := FetchMoonrakerPrintJob(context.Background(), srv.URL+"/paused")
	if !st2.Available || st2.State != "paused" || st2.Filename != "cover.gcode" {
		t.Fatalf("unexpected paused job result: %+v", st2)
	}

	stErr := FetchMoonrakerPrintJob(context.Background(), srv.URL+"/unavailable")
	if stErr.Available {
		t.Fatalf("expected Available=false on HTTP 500, got %+v", stErr)
	}
}
