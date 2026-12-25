package storage

import (
	"context"
	"testing"
	"time"
)

func TestQueryAuditFiltersAndPagination(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	records := []AuditRecord{
		{Timestamp: base, ActorType: "web", ClientID: "c1", DeviceID: "dev-1", Action: "device.create", ParamsSummary: "host=10.0.0.1", Result: "ok"},
		{Timestamp: base.Add(1 * time.Minute), ActorType: "mcp", ClientID: "ai-1", DeviceID: "dev-1", Action: "control.acquire", ParamsSummary: "mode=AI", Result: "denied", ErrorMsg: "busy"},
		{Timestamp: base.Add(2 * time.Minute), ActorType: "web", ClientID: "c1", DeviceID: "dev-2", Action: "terminal.exec", ParamsSummary: "cmd=uname", Result: "ok"},
		{Timestamp: base.Add(3 * time.Minute), ActorType: "mcp", ClientID: "ai-1", DeviceID: "dev-2", Action: "device.test", ParamsSummary: "probe moonraker", Result: "ok"},
	}
	for _, r := range records {
		if err := st.InsertAudit(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	got, total, err := st.QueryAudit(ctx, AuditQuery{ActorType: "mcp", Limit: 1, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 1 || got[0].DeviceID != "dev-2" {
		t.Fatalf("unexpected filtered page 1: total=%d got=%+v", total, got)
	}

	gotQ, totalQ, err := st.QueryAudit(ctx, AuditQuery{Query: "moonraker", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if totalQ != 1 || len(gotQ) != 1 || gotQ[0].Action != "device.test" {
		t.Fatalf("unexpected keyword search result: total=%d got=%+v", totalQ, gotQ)
	}

	// PruneAudit with maxRows > count must delete nothing.
	if err := st.PruneAudit(ctx, 10, 0); err != nil {
		t.Fatal(err)
	}
	if _, totalAll, err := st.QueryAudit(ctx, AuditQuery{Limit: 10}); err != nil || totalAll != 4 {
		t.Fatalf("expected 4 rows preserved when maxRows>count, got total=%d err=%v", totalAll, err)
	}

	// PruneAudit with maxRows=2 must retain only the newest 2 rows.
	if err := st.PruneAudit(ctx, 2, 0); err != nil {
		t.Fatal(err)
	}
	kept, totalKept, err := st.QueryAudit(ctx, AuditQuery{Limit: 10})
	if err != nil || totalKept != 2 || len(kept) != 2 {
		t.Fatalf("expected 2 rows after prune, got total=%d len=%d err=%v", totalKept, len(kept), err)
	}
	if kept[0].Action != "device.test" || kept[1].Action != "terminal.exec" {
		t.Fatalf("unexpected retained rows after prune: %+v", kept)
	}
}
