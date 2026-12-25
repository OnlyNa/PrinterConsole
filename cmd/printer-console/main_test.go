package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestEnsureNoBrowserArg(t *testing.T) {
	got := ensureNoBrowserArg([]string{"--listen", "127.0.0.1:8080"})
	want := []string{"--listen", "127.0.0.1:8080", "--no-browser"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got2 := ensureNoBrowserArg([]string{"--no-browser", "--listen", "127.0.0.1:8080"})
	want2 := []string{"--no-browser", "--listen", "127.0.0.1:8080"}
	if !reflect.DeepEqual(got2, want2) {
		t.Fatalf("got %v, want %v", got2, want2)
	}
}

func TestProbeExistingInstance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/update" && r.URL.Query().Get("progress") == "1" {
			_ = json.NewEncoder(w).Encode(map[string]any{"current": "v0.2.0", "available": false})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	url, ok := probeExistingInstance(addr)
	if !ok || url != srv.URL {
		t.Fatalf("expected (%q, true), got (%q, %v)", srv.URL, url, ok)
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer other.Close()

	if _, ok := probeExistingInstance(strings.TrimPrefix(other.URL, "http://")); ok {
		t.Fatalf("expected non-PrinterConsole server to return false")
	}
}
