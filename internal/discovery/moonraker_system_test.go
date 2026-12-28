package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestParseKlipperMacroParams(t *testing.T) {
	gcode := `
{% set BED = params.BED|default(60)|float %}
{% set EXTRUDER = params['EXTRUDER'] | default('210') | float %}
{% set CHAMBER = params.get("CHAMBER", 45) %}
{% set MODE = params.MODE|default("fast", true) %}
{% set DYNAMIC = params.DYN|default(printer.configfile.settings.extruder.min_temp) %}
{% set EXTRA = params.EXTRA %}
{% for k, v in params.items() %}{% endfor %}
{% set BED_AGAIN = params.bed %}
`
	got := ParseKlipperMacroParams(gcode)
	want := []MoonrakerMacroParam{
		{Name: "BED", DefaultValue: "60"},
		{Name: "EXTRUDER", DefaultValue: "210"},
		{Name: "CHAMBER", DefaultValue: "45"},
		{Name: "MODE", DefaultValue: "fast"},
		{Name: "DYN", DefaultValue: ""},
		{Name: "EXTRA", DefaultValue: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseKlipperMacroParams mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestFetchMoonrakerGcodeCapabilitiesWithMacroDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Printer is ready"}}`))
		case "/printer/gcode/help":
			_, _ = w.Write([]byte(`{"result":{"START_PRINT":"Start job","STATUS":"Report status"}}`))
		case "/printer/objects/list":
			_, _ = w.Write([]byte(`{"result":{"objects":["gcode_macro START_PRINT","gcode_macro _INTERNAL_HOME","extruder"]}}`))
		case "/printer/objects/query":
			_, _ = w.Write([]byte(`{
				"result": {
					"status": {
						"configfile": {
							"settings": {
								"gcode_macro start_print": {
									"description": "Custom start sequence",
									"gcode": "{% set BED = params.BED|default(60) %}\n{% set HOTEND = params.HOTEND|default(200) %}"
								},
								"gcode_macro _internal_home": {
									"gcode": "G28"
								}
							}
						}
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	caps, err := FetchMoonrakerGcodeCapabilities(context.Background(), []string{srv.URL})
	if err != nil {
		t.Fatalf("FetchMoonrakerGcodeCapabilities failed: %v", err)
	}
	if len(caps.MacroDetails) != 2 {
		t.Fatalf("expected 2 macro details, got %d (%#v)", len(caps.MacroDetails), caps.MacroDetails)
	}

	var startMacro, internalMacro *MoonrakerGcodeMacro
	for i := range caps.MacroDetails {
		switch caps.MacroDetails[i].Name {
		case "START_PRINT":
			startMacro = &caps.MacroDetails[i]
		case "_INTERNAL_HOME":
			internalMacro = &caps.MacroDetails[i]
		}
	}
	if startMacro == nil || internalMacro == nil {
		t.Fatalf("missing expected macros in %#v", caps.MacroDetails)
	}
	if startMacro.Internal {
		t.Fatalf("expected START_PRINT not internal")
	}
	if !internalMacro.Internal {
		t.Fatalf("expected _INTERNAL_HOME to be internal")
	}
	if startMacro.Description != "Custom start sequence" {
		t.Fatalf("unexpected description: %q", startMacro.Description)
	}
	if len(startMacro.Params) != 2 || startMacro.Params[0].Name != "BED" || startMacro.Params[0].DefaultValue != "60" {
		t.Fatalf("unexpected params: %#v", startMacro.Params)
	}
}

func TestFetchMoonrakerPowerOverviewAndActions(t *testing.T) {
	var called []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = append(called, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/printer/info":
			_, _ = w.Write([]byte(`{"result":{"state":"ready","state_message":"Ready"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/machine/system_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"system_info": map[string]any{
						"available_services": []string{"crowsnest", "moonraker", "klipper"},
						"service_state": map[string]any{
							"klipper":   map[string]string{"active_state": "active", "sub_state": "running"},
							"moonraker": map[string]string{"active_state": "active", "sub_state": "running"},
							"crowsnest": map[string]string{"active_state": "inactive", "sub_state": "dead"},
						},
					},
				},
			})
		case r.Method == http.MethodPost && (r.URL.Path == "/printer/restart" ||
			r.URL.Path == "/printer/firmware_restart" ||
			r.URL.Path == "/machine/services/restart" ||
			r.URL.Path == "/machine/reboot" ||
			r.URL.Path == "/machine/shutdown"):
			_, _ = w.Write([]byte(`{"result":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	overview, err := FetchMoonrakerPowerOverview(ctx, []string{srv.URL})
	if err != nil {
		t.Fatalf("FetchMoonrakerPowerOverview failed: %v", err)
	}
	if !overview.Reachable || overview.KlippyState != "ready" {
		t.Fatalf("unexpected overview: %#v", overview)
	}
	if len(overview.Services) != 3 {
		t.Fatalf("expected 3 services, got %d", len(overview.Services))
	}
	// Verify klipper and moonraker are prioritized first.
	if overview.Services[0].Name != "klipper" || overview.Services[1].Name != "moonraker" {
		t.Fatalf("unexpected service ordering: %#v", overview.Services)
	}

	if err := RestartMoonrakerKlipper(ctx, []string{srv.URL}); err != nil {
		t.Fatalf("RestartMoonrakerKlipper failed: %v", err)
	}
	if err := FirmwareRestartMoonraker(ctx, []string{srv.URL}); err != nil {
		t.Fatalf("FirmwareRestartMoonraker failed: %v", err)
	}
	if err := ControlMoonrakerService(ctx, []string{srv.URL}, "klipper", "restart"); err != nil {
		t.Fatalf("ControlMoonrakerService failed: %v", err)
	}
	if err := ControlMoonrakerService(ctx, []string{srv.URL}, "../bad svc", "restart"); err == nil {
		t.Fatalf("expected invalid service name to be rejected")
	}
	if err := RebootMoonrakerHost(ctx, []string{srv.URL}); err != nil {
		t.Fatalf("RebootMoonrakerHost failed: %v", err)
	}
	if err := ShutdownMoonrakerHost(ctx, []string{srv.URL}); err != nil {
		t.Fatalf("ShutdownMoonrakerHost failed: %v", err)
	}
}
