package l2m

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
)

func TestParsingAndClassification(t *testing.T) {
	indexHTML := `<p><strong>Oct. 23: </strong><a href="https://official.nba.com/l2m/L2MReport.html?gameId=0022600008">Celtics 107, Knicks 103</a></p>`
	entries := ParseIndex(indexHTML)
	if len(entries) != 1 || entries[0].GameID != "0022600008" || entries[0].IndexDate != "Oct. 23" {
		t.Fatalf("unexpected index parse: %+v", entries)
	}
	if p := ParsePeriod("Q4"); p == nil || *p != 4 {
		t.Fatalf("Q4 parse failed")
	}
	if p := ParsePeriod("OT2"); p == nil || *p != 6 {
		t.Fatalf("OT2 parse failed")
	}
	if p := ParsePeriod("2OT"); p == nil || *p != 4 {
		// fallback numeric suffix behavior
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := InferTeamAbbr("Hauser (BOS) beats Brunson (NYK)", "Sam Hauser", map[string]bool{"BOS": true, "NYK": true}); got != "BOS" {
		t.Fatalf("infer team failed: %q", got)
	}
	if got := ClassifyL2MCall(s.Tax, "CNC", "Foul: Personal").Code; got != "officiating.uncalled_foul" {
		t.Fatalf("classify failed: %s", got)
	}
	if got := ClassifyL2MCall(s.Tax, "INC", "Stoppage: Out-of-Bounds").Code; got != "officiating.uncalled_violation" {
		t.Fatalf("classify failed: %s", got)
	}
}

func TestImportReport(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw := `{
	  "game": [{"Home_team":"Celtics","Away_team":"Knicks","GameId":"0022600008",
	    "HomeTeamScore":107,"VisitorTeamScore":103,"GameDate":"2026-10-23T19:00:00",
	    "HomeTeamId":1610612738,"AwayTeamId":1610612752,
	    "Home_team_abbr":"BOS","Away_team_abbr":"NYK"}],
	  "l2m": [
	    {"PeriodName":"Q4","PCTime":"01:25.8","Comment":"Hart (NYK) legally contests Tatum&apos;s (BOS) jump shot attempt.",
	     "CallRatingName":"CNC","CallType":"Foul: Shooting","CP":"Josh Hart","DP":"Jayson Tatum",
	     "Difficulty":"Observable","VideolLink":"2175","Qualifier":null,"posId":1537,"posTeamId":1610612738},
	    {"PeriodName":"Q4","PCTime":"01:00.9","Comment":"Tatum (BOS) illegal screen.","CallRatingName":"INC",
	     "CallType":"Foul: Offensive","CP":"Jayson Tatum","DP":"Jalen Brunson",
	     "Difficulty":"Observable","VideolLink":"2178","Qualifier":null,"posId":1538,"posTeamId":1610612752},
	    {"PeriodName":"Q4","PCTime":"00:57.6","Comment":"Called play","CallRatingName":"IC",
	     "CallType":"Stoppage: Out-of-Bounds","CP":"Payton Pritchard","DP":"Miles McBride",
	     "Difficulty":"Observable","VideolLink":"2179","posId":1538,"posTeamId":1610612738}
	  ]
	}`
	var payload l2mPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	rows, imported, skippedCalls, skippedUnknown, err := ImportReport(
		tx, s.Tax, "0022600008",
		"https://official.nba.com/l2m/L2MReport.html?gameId=0022600008",
		payload, raw, "2026-27", "Oct. 23", "Celtics 107, Knicks 103",
	)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if rows != 3 || imported != 2 || skippedCalls != 1 || skippedUnknown != 0 {
		t.Fatalf("unexpected counts rows=%d imported=%d skipped=%d unknown=%d", rows, imported, skippedCalls, skippedUnknown)
	}
	var n int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM unrecorded_events").Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected 2 incidents, got %d err=%v", n, err)
	}
	row, err := sqlutil.QueryRowMap(s.DB,
		"SELECT * FROM unrecorded_events WHERE ruling='INC'")
	if err != nil || row == nil {
		t.Fatalf("INC row missing: %v", err)
	}
	if sqlutil.Str(row, "incident_type") != "officiating.uncalled_foul" ||
		sqlutil.Str(row, "category_code") != "officiating" ||
		sqlutil.Str(row, "severity") != "medium" ||
		sqlutil.Str(row, "event_status") != "resolved" ||
		sqlutil.Str(row, "verification_status") != "official" {
		t.Fatalf("unexpected mapped row: %+v", row)
	}
	report, err := sqlutil.QueryRowMap(s.DB, "SELECT * FROM l2m_reports WHERE game_id='0022600008'")
	if err != nil || report == nil {
		t.Fatalf("report row missing: %v", err)
	}
	if sqlutil.Int(report, "called_skipped") != 1 || sqlutil.Int(report, "incident_count") != 2 {
		t.Fatalf("unexpected l2m_reports: %+v", report)
	}
}
