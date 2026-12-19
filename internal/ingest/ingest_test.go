package ingest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/LEVERKUSEN17/pbp-incidents/internal/ingest"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/summarize"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestIngestAbsorbAndIdempotency(t *testing.T) {
	s := openTestStore(t)
	raw, err := os.ReadFile("../../examples/breaking_events.json")
	if err != nil {
		t.Fatal(err)
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	result, err := ingest.IngestPayload(s, payload)
	if err != nil {
		t.Fatal(err)
	}
	if result.Totals.Created != 3 || result.Totals.Absorbed != 1 || result.Totals.Rejected != 0 || result.Totals.Breaking != 2 {
		t.Fatalf("unexpected totals: %+v", result.Totals)
	}
	actions := make([]string, len(result.Results))
	for i, r := range result.Results {
		actions[i] = r.Action
	}
	if actions[0] != "created" || actions[1] != "absorbed" || actions[2] != "created" || actions[3] != "created" {
		t.Fatalf("unexpected actions: %v", actions)
	}
	inc, err := sqlutil.QueryRowMap(s.DB, "SELECT * FROM unrecorded_events WHERE incident_id = 1")
	if err != nil {
		t.Fatal(err)
	}
	if sqlutil.Str(inc, "incident_type") != "crowd_environment.object_thrown" ||
		sqlutil.Str(inc, "category_code") != "crowd_environment" ||
		sqlutil.Str(inc, "subcategory_code") != "objects" {
		t.Fatalf("classification mismatch: %+v", inc)
	}
	if sqlutil.Str(inc, "event_status") != "monitoring" ||
		sqlutil.Str(inc, "verification_status") != "corroborated" ||
		sqlutil.Int(inc, "absorption_count") != 2 {
		t.Fatalf("absorption state mismatch: %+v", inc)
	}
	var evCount int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM incident_evidence WHERE incident_id = 1").Scan(&evCount); err != nil {
		t.Fatal(err)
	}
	if evCount != 2 {
		t.Fatalf("expected 2 evidence rows, got %d", evCount)
	}

	// Rerun must be idempotent (all duplicates, no state regression).
	result2, err := ingest.IngestPayload(s, payload)
	if err != nil {
		t.Fatal(err)
	}
	if result2.Totals.Duplicate != 4 || result2.Totals.Created != 0 || result2.Totals.Absorbed != 0 {
		t.Fatalf("rerun not idempotent: %+v", result2.Totals)
	}
	inc2, _ := sqlutil.QueryRowMap(s.DB, "SELECT * FROM unrecorded_events WHERE incident_id = 1")
	if sqlutil.Int(inc2, "absorption_count") != 2 || sqlutil.Str(inc2, "event_status") != "monitoring" {
		t.Fatalf("duplicate rerun mutated state: %+v", inc2)
	}

	// Summary + persistence.
	summary, err := summarize.BuildSummary(s, summarize.Filters{GameID: "EXAMPLE-20261219-BOS"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Totals.Incidents != 3 || summary.Totals.Breaking != 2 || summary.Totals.Games != 1 {
		t.Fatalf("unexpected summary totals: %+v", summary.Totals)
	}
	if len(summary.ByCategory) != 3 || len(summary.ByType) != 3 {
		t.Fatalf("unexpected summary breakdown: %+v %+v", summary.ByCategory, summary.ByType)
	}
	id, err := summarize.PersistSummary(s, "game", "EXAMPLE-20261219-BOS", summary)
	if err != nil || id == 0 {
		t.Fatalf("persist failed: %v id=%d", err, id)
	}
}

func TestValidationRejectedLogged(t *testing.T) {
	s := openTestStore(t)
	payload := map[string]any{
		"game_id": "G-BAD",
		"classification": map[string]any{
			"category": "crowd_environment", "subcategory": "objects",
			"type": "player_conduct.player_protest", "pbp_recorded": false,
		},
		"description": "bad classification",
		"source":      map[string]any{"source_type": "manual"},
	}
	result, err := ingest.IngestPayload(s, payload)
	if err != nil {
		t.Fatal(err)
	}
	if result.Totals.Rejected != 1 || result.Results[0].Action != "rejected" {
		t.Fatalf("expected rejection: %+v", result)
	}
	row, err := sqlutil.QueryRowMap(s.DB, "SELECT action, error FROM incident_ingestions ORDER BY ingest_id DESC LIMIT 1")
	if err != nil {
		t.Fatal(err)
	}
	if sqlutil.Str(row, "action") != "rejected" || sqlutil.Str(row, "error") == "" {
		t.Fatalf("rejection not logged: %+v", row)
	}
}
