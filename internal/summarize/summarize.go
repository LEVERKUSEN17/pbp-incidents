// Package summarize builds scoped digests for breaking-event workflows.
package summarize

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/LEVERKUSEN17/pbp-incidents/internal/model"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
)

type Filters struct {
	GameID       string
	Team         string
	Category     string
	IncidentType string
	Severity     string
	Verification string
	Status       string
	BreakingOnly bool
	DateFrom     string
	DateTo       string
	Player       string
}

func (f Filters) Where() (string, []any) {
	var clauses []string
	var params []any
	if f.GameID != "" {
		clauses = append(clauses, "game_id = ?")
		params = append(params, f.GameID)
	}
	if f.Team != "" {
		team := strings.ToUpper(f.Team)
		clauses = append(clauses, "(team_abbr = ? OR home_abbr = ? OR away_abbr = ?)")
		params = append(params, team, team, team)
	}
	if f.Category != "" {
		clauses = append(clauses, "category_code = ?")
		params = append(params, f.Category)
	}
	if f.IncidentType != "" {
		clauses = append(clauses, "incident_type = ?")
		params = append(params, f.IncidentType)
	}
	if f.Severity != "" {
		clauses = append(clauses, "severity = ?")
		params = append(params, f.Severity)
	}
	if f.Verification != "" {
		clauses = append(clauses, "verification_status = ?")
		params = append(params, f.Verification)
	}
	if f.Status != "" {
		clauses = append(clauses, "event_status = ?")
		params = append(params, f.Status)
	}
	if f.BreakingOnly {
		clauses = append(clauses, "is_breaking = 1")
	}
	if f.DateFrom != "" {
		clauses = append(clauses, "substr(COALESCE(occurred_at, game_date, ''), 1, 10) >= ?")
		params = append(params, f.DateFrom)
	}
	if f.DateTo != "" {
		clauses = append(clauses, "substr(COALESCE(occurred_at, game_date, ''), 1, 10) <= ?")
		params = append(params, f.DateTo)
	}
	if f.Player != "" {
		clauses = append(clauses, "(primary_player LIKE ? OR opponent LIKE ? OR description LIKE ?)")
		like := "%" + f.Player + "%"
		params = append(params, like, like, like)
	}
	where := ""
	if len(clauses) > 0 {
		where = "WHERE " + strings.Join(clauses, " AND ")
	}
	return where, params
}

func (f Filters) mapValue() map[string]any {
	out := map[string]any{}
	if f.GameID != "" {
		out["game_id"] = f.GameID
	}
	if f.Team != "" {
		out["team"] = f.Team
	}
	if f.Category != "" {
		out["category"] = f.Category
	}
	if f.IncidentType != "" {
		out["incident_type"] = f.IncidentType
	}
	if f.Severity != "" {
		out["severity"] = f.Severity
	}
	if f.Verification != "" {
		out["verification"] = f.Verification
	}
	if f.Status != "" {
		out["status"] = f.Status
	}
	if f.BreakingOnly {
		out["breaking_only"] = true
	}
	if f.DateFrom != "" {
		out["date_from"] = f.DateFrom
	}
	if f.DateTo != "" {
		out["date_to"] = f.DateTo
	}
	if f.Player != "" {
		out["player"] = f.Player
	}
	return out
}

type IncidentBrief struct {
	IncidentID         int64  `json:"incident_id"`
	GameID             string `json:"game_id"`
	Period             any    `json:"period"`
	Clock              string `json:"clock"`
	OccurredAt         string `json:"occurred_at,omitempty"`
	TeamAbbr           string `json:"team_abbr,omitempty"`
	PrimaryPlayer      string `json:"primary_player,omitempty"`
	CategoryCode       string `json:"category_code"`
	SubcategoryCode    string `json:"subcategory_code"`
	IncidentType       string `json:"incident_type"`
	IncidentTypeLabel  string `json:"incident_type_label"`
	Severity           string `json:"severity"`
	EventStatus        string `json:"event_status"`
	IsBreaking         bool   `json:"is_breaking"`
	VerificationStatus string `json:"verification_status"`
	Ruling             string `json:"ruling,omitempty"`
	Summary            string `json:"summary,omitempty"`
	Description        string `json:"description"`
	AbsorptionCount    int64  `json:"absorption_count"`
	EvidenceCount      int64  `json:"evidence_count"`
}

type CategoryCount struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

type TypeCount struct {
	Code     string `json:"code"`
	Label    string `json:"label"`
	Category string `json:"category"`
	Count    int    `json:"count"`
}

type GameSummary struct {
	GameID     string         `json:"game_id"`
	GameDate   string         `json:"game_date,omitempty"`
	Matchup    string         `json:"matchup"`
	Incidents  int            `json:"incidents"`
	Breaking   int            `json:"breaking"`
	Open       int            `json:"open"`
	Categories map[string]int `json:"categories"`
}

type Totals struct {
	Incidents  int `json:"incidents"`
	Breaking   int `json:"breaking"`
	Games      int `json:"games"`
	Evidence   int `json:"evidence"`
	Open       int `json:"open"`
	Monitoring int `json:"monitoring"`
	Resolved   int `json:"resolved"`
	Dismissed  int `json:"dismissed"`
}

type Summary struct {
	GeneratedAt       string           `json:"generated_at"`
	Filters           map[string]any   `json:"filters"`
	Totals            Totals           `json:"totals"`
	ByCategory        []CategoryCount  `json:"by_category"`
	BySubcategory     map[string]int   `json:"by_subcategory"`
	ByType            []TypeCount      `json:"by_type"`
	BySeverity        map[string]int   `json:"by_severity"`
	ByStatus          map[string]int   `json:"by_status"`
	ByVerification    map[string]int   `json:"by_verification"`
	ByTeam            map[string]int   `json:"by_team"`
	TopPlayers        []map[string]any `json:"top_players"`
	BreakingIncidents []IncidentBrief  `json:"breaking_incidents"`
	RecentIncidents   []IncidentBrief  `json:"recent_incidents"`
	Games             []GameSummary    `json:"games"`
	Text              string           `json:"text"`
}

func rowBrief(r map[string]any) IncidentBrief {
	b := IncidentBrief{
		IncidentID: sqlutil.Int(r, "incident_id"), GameID: sqlutil.Str(r, "game_id"),
		Clock: sqlutil.Str(r, "clock"), OccurredAt: sqlutil.Str(r, "occurred_at"),
		TeamAbbr: sqlutil.Str(r, "team_abbr"), PrimaryPlayer: sqlutil.Str(r, "primary_player"),
		CategoryCode: sqlutil.Str(r, "category_code"), SubcategoryCode: sqlutil.Str(r, "subcategory_code"),
		IncidentType:      sqlutil.Str(r, "incident_type"),
		IncidentTypeLabel: sqlutil.Str(r, "incident_type_label"),
		Severity:          sqlutil.Str(r, "severity"), EventStatus: sqlutil.Str(r, "event_status"),
		IsBreaking:         sqlutil.Bool(r, "is_breaking"),
		VerificationStatus: sqlutil.Str(r, "verification_status"),
		Ruling:             sqlutil.Str(r, "ruling"), Summary: sqlutil.Str(r, "summary"),
		Description:     sqlutil.Str(r, "description"),
		AbsorptionCount: sqlutil.Int(r, "absorption_count"),
		EvidenceCount:   sqlutil.Int(r, "evidence_count"),
	}
	if p := sqlutil.IntPtr(r, "period"); p != nil {
		b.Period = *p
	}
	return b
}

func BuildSummary(s *store.Store, f Filters, topN int) (*Summary, error) {
	where, params := f.Where()
	rows, err := sqlutil.QueryRows(s.DB,
		"SELECT * FROM v_unrecorded_events "+where+" ORDER BY updated_at DESC, incident_id DESC",
		params...)
	if err != nil {
		return nil, err
	}
	if topN <= 0 {
		topN = 10
	}
	sum := &Summary{
		GeneratedAt:   model.UTCNowISO(),
		Filters:       f.mapValue(),
		BySubcategory: map[string]int{}, BySeverity: map[string]int{},
		ByStatus: map[string]int{}, ByVerification: map[string]int{},
		ByTeam: map[string]int{},
	}
	catMap := map[string]*CategoryCount{}
	typeMap := map[string]*TypeCount{}
	teamMap := map[string]int{}
	playerMap := map[string]int{}
	gameMap := map[string]*GameSummary{}
	gameIDs := map[string]bool{}
	var breakingRows []map[string]any

	for _, r := range rows {
		sum.Totals.Incidents++
		if sqlutil.Bool(r, "is_breaking") {
			sum.Totals.Breaking++
			breakingRows = append(breakingRows, r)
		}
		gameID := sqlutil.Str(r, "game_id")
		gameIDs[gameID] = true
		status := sqlutil.Str(r, "event_status")
		switch status {
		case "open":
			sum.Totals.Open++
		case "monitoring":
			sum.Totals.Monitoring++
		case "resolved":
			sum.Totals.Resolved++
		case "dismissed":
			sum.Totals.Dismissed++
		}
		sum.Totals.Evidence += int(sqlutil.Int(r, "evidence_count"))

		catCode := sqlutil.Str(r, "category_code")
		if catMap[catCode] == nil {
			label := sqlutil.Str(r, "category_label")
			if label == "" {
				label = catCode
			}
			catMap[catCode] = &CategoryCount{Code: catCode, Label: label}
		}
		catMap[catCode].Count++
		sum.BySubcategory[sqlutil.Str(r, "subcategory_code")]++

		typeCode := sqlutil.Str(r, "incident_type")
		if typeMap[typeCode] == nil {
			label := sqlutil.Str(r, "incident_type_label")
			if label == "" {
				label = typeCode
			}
			typeMap[typeCode] = &TypeCount{Code: typeCode, Label: label, Category: catCode}
		}
		typeMap[typeCode].Count++

		severity := sqlutil.Str(r, "severity")
		sum.BySeverity[severity]++
		sum.ByStatus[status]++
		sum.ByVerification[sqlutil.Str(r, "verification_status")]++
		if team := sqlutil.Str(r, "team_abbr"); team != "" {
			teamMap[team]++
		}
		if player := sqlutil.Str(r, "primary_player"); player != "" {
			playerMap[player]++
		}

		g := gameMap[gameID]
		if g == nil {
			away := sqlutil.Str(r, "away_team")
			if away == "" {
				away = sqlutil.Str(r, "away_abbr")
			}
			home := sqlutil.Str(r, "home_team")
			if home == "" {
				home = sqlutil.Str(r, "home_abbr")
			}
			if away == "" {
				away = "?"
			}
			if home == "" {
				home = "?"
			}
			g = &GameSummary{
				GameID: gameID, GameDate: sqlutil.Str(r, "game_date"),
				Matchup: away + " @ " + home, Categories: map[string]int{},
			}
			gameMap[gameID] = g
		}
		g.Incidents++
		if sqlutil.Bool(r, "is_breaking") {
			g.Breaking++
		}
		if status == "open" {
			g.Open++
		}
		g.Categories[catCode]++
	}
	sum.Totals.Games = len(gameIDs)

	for _, c := range catMap {
		sum.ByCategory = append(sum.ByCategory, *c)
	}
	sort.Slice(sum.ByCategory, func(i, j int) bool {
		if sum.ByCategory[i].Count != sum.ByCategory[j].Count {
			return sum.ByCategory[i].Count > sum.ByCategory[j].Count
		}
		return sum.ByCategory[i].Code < sum.ByCategory[j].Code
	})
	for _, t := range typeMap {
		sum.ByType = append(sum.ByType, *t)
	}
	sort.Slice(sum.ByType, func(i, j int) bool {
		if sum.ByType[i].Count != sum.ByType[j].Count {
			return sum.ByType[i].Count > sum.ByType[j].Count
		}
		return sum.ByType[i].Code < sum.ByType[j].Code
	})

	for player, count := range playerMap {
		sum.TopPlayers = append(sum.TopPlayers, map[string]any{"player": player, "count": count})
	}
	sort.Slice(sum.TopPlayers, func(i, j int) bool {
		ci := sum.TopPlayers[i]["count"].(int)
		cj := sum.TopPlayers[j]["count"].(int)
		if ci != cj {
			return ci > cj
		}
		return sum.TopPlayers[i]["player"].(string) < sum.TopPlayers[j]["player"].(string)
	})
	if len(sum.TopPlayers) > topN {
		sum.TopPlayers = sum.TopPlayers[:topN]
	}

	sort.SliceStable(breakingRows, func(i, j int) bool {
		si := model.SeverityRank[sqlutil.Str(breakingRows[i], "severity")]
		sj := model.SeverityRank[sqlutil.Str(breakingRows[j], "severity")]
		if si != sj {
			return si > sj
		}
		return sqlutil.Int(breakingRows[i], "incident_id") > sqlutil.Int(breakingRows[j], "incident_id")
	})
	for i, r := range breakingRows {
		if i >= topN {
			break
		}
		sum.BreakingIncidents = append(sum.BreakingIncidents, rowBrief(r))
	}
	for i, r := range rows {
		if i >= topN {
			break
		}
		sum.RecentIncidents = append(sum.RecentIncidents, rowBrief(r))
	}
	for _, g := range gameMap {
		sum.Games = append(sum.Games, *g)
	}
	sort.Slice(sum.Games, func(i, j int) bool {
		if sum.Games[i].Breaking != sum.Games[j].Breaking {
			return sum.Games[i].Breaking > sum.Games[j].Breaking
		}
		if sum.Games[i].Incidents != sum.Games[j].Incidents {
			return sum.Games[i].Incidents > sum.Games[j].Incidents
		}
		return sum.Games[i].GameID > sum.Games[j].GameID
	})
	if len(sum.Games) > topN*5 {
		sum.Games = sum.Games[:topN*5]
	}
	sum.Text = RenderMarkdown(sum)
	return sum, nil
}

func RenderMarkdown(s *Summary) string {
	lines := []string{
		"# PBP-Unrecorded Events Summary", "",
		"Generated: " + s.GeneratedAt,
	}
	if len(s.Filters) > 0 {
		b, _ := json.Marshal(s.Filters)
		lines = append(lines, "Filters: `"+string(b)+"`")
	}
	t := s.Totals
	lines = append(lines,
		"", "## Totals",
		fmt.Sprintf("- Incidents: **%d** (breaking: **%d**, games: **%d**, evidence rows: **%d**)",
			t.Incidents, t.Breaking, t.Games, t.Evidence),
		fmt.Sprintf("- Status: open=%d, monitoring=%d, resolved=%d, dismissed=%d",
			t.Open, t.Monitoring, t.Resolved, t.Dismissed),
		"", "## Categories",
	)
	if len(s.ByCategory) > 0 {
		lines = append(lines, "| Category | Count |", "|---|---:|")
		for _, c := range s.ByCategory {
			lines = append(lines, fmt.Sprintf("| %s (`%s`) | %d |", c.Label, c.Code, c.Count))
		}
	} else {
		lines = append(lines, "_No incidents matched._")
	}
	if len(s.BySeverity) > 0 {
		keys := sortedKeys(s.BySeverity)
		parts := []string{}
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, s.BySeverity[k]))
		}
		lines = append(lines, "", "## Severity", strings.Join(parts, ", "))
	}
	if len(s.ByType) > 0 {
		lines = append(lines, "", "## Top Types")
		for i, ty := range s.ByType {
			if i >= 10 {
				break
			}
			lines = append(lines, fmt.Sprintf("- `%s` (%s): %d", ty.Code, ty.Label, ty.Count))
		}
	}
	if len(s.BreakingIncidents) > 0 {
		lines = append(lines, "", "## Breaking / High-Attention Incidents")
		for _, inc := range s.BreakingIncidents {
			when := fmt.Sprint(inc.Period)
			if inc.Period == nil {
				when = inc.OccurredAt
				if when == "" {
					when = "?"
				}
			} else if inc.Clock != "" {
				when = fmt.Sprintf("Q%v %s", inc.Period, inc.Clock)
			}
			lines = append(lines, fmt.Sprintf("- **#%d** [%s] %s — `%s` (%s, %s, %s): %s",
				inc.IncidentID, inc.GameID, when, inc.IncidentType, inc.Severity,
				inc.EventStatus, inc.VerificationStatus, firstNonEmpty(inc.Summary, inc.Description)))
		}
	}
	if len(s.TopPlayers) > 0 {
		lines = append(lines, "", "## Top Players")
		for _, p := range s.TopPlayers {
			lines = append(lines, fmt.Sprintf("- %v: %v", p["player"], p["count"]))
		}
	}
	if len(s.Games) > 0 {
		lines = append(lines, "", "## Games")
		for i, g := range s.Games {
			if i >= 10 {
				break
			}
			date := g.GameDate
			if date == "" {
				date = "n/a"
			}
			lines = append(lines, fmt.Sprintf("- %s %s (%s): %d incidents, %d breaking, %d open",
				g.GameID, g.Matchup, date, g.Incidents, g.Breaking, g.Open))
		}
	}
	return strings.Join(lines, "\n")
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if model.SeverityRank[keys[i]] != model.SeverityRank[keys[j]] {
			return model.SeverityRank[keys[i]] > model.SeverityRank[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func PersistSummary(s *store.Store, scope, scopeKey string, summary *Summary) (int64, error) {
	b, err := json.Marshal(summary)
	if err != nil {
		return 0, err
	}
	var key any
	if scopeKey != "" {
		key = scopeKey
	}
	res, err := s.DB.Exec(
		`INSERT INTO incident_summaries(scope, scope_key, incident_count, summary_text, summary_json)
		 VALUES (?, ?, ?, ?, ?)`,
		scope, key, summary.Totals.Incidents, summary.Text, string(b),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Ensure database/sql is linked (Scan helpers use it).
var _ = sql.ErrNoRows
