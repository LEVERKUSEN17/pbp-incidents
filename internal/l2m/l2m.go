// Package l2m fetches and imports NBA Last Two Minute Report non-call events.
package l2m

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LEVERKUSEN17/pbp-incidents/internal/model"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/taxonomy"
)

const (
	IndexURLFmt   = "https://official.nba.com/%s-nba-officiating-last-two-minute-reports"
	ReportURLFmt  = "https://official.nba.com/l2m/L2MReport.html?gameId=%s"
	ReportJSONFmt = "https://official.nba.com/l2m/json/%s.json"
	VideoURLFmt   = "https://official.nba.com/last-two-minute-report/?gameNo=%s&eventNum=%s"
	UserAgent     = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
)

type IndexEntry struct {
	GameID    string
	ReportURL string
	IndexDate string
	Matchup   string
}

type Options struct {
	Season   string
	IndexURL string
	GameIDs  []string
	Limit    int
	HasLimit bool
	Force    bool
	Delay    time.Duration
	Logf     func(string, ...any)
}

type Stats struct {
	Processed        int `json:"processed"`
	SkippedExisting  int `json:"skipped_existing"`
	Failed           int `json:"failed"`
	NonCallIncidents int `json:"non_call_incidents"`
	SkippedCalls     int `json:"skipped_calls"`
}

func httpGetText(url string, timeout time.Duration) (string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "text/html,application/json,*/*")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("network error for %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(string(b), "\ufeff"), nil
}

var (
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	spaceRe   = regexp.MustCompile(`\s+`)
	paraRe    = regexp.MustCompile(`(?is)<p[^>]*>(.*?)</p>`)
	strongRe  = regexp.MustCompile(`(?is)<strong[^>]*>(.*?)</strong>`)
	linkRe    = regexp.MustCompile(`(?is)<a[^>]+href=["']([^"']*L2MReport\.html\?gameId=(\d+))["'][^>]*>(.*?)</a>`)
	anyLinkRe = regexp.MustCompile(`(?i)href=["']([^"']*L2MReport\.html\?gameId=(\d+))["']`)
	qRe       = regexp.MustCompile(`^Q(\d+)$`)
	otRe      = regexp.MustCompile(`^OT(\d*)$`)
	numEndRe  = regexp.MustCompile(`(\d+)$`)
)

func stripTags(s string) string {
	return strings.TrimSpace(spaceRe.ReplaceAllString(tagRe.ReplaceAllString(s, ""), " "))
}

func ParseIndex(page string) []IndexEntry {
	var out []IndexEntry
	seen := map[string]bool{}
	for _, pm := range paraRe.FindAllStringSubmatch(page, -1) {
		block := pm[1]
		indexDate := ""
		if sm := strongRe.FindStringSubmatch(block); sm != nil {
			indexDate = strings.TrimSuffix(strings.TrimSpace(html.UnescapeString(stripTags(sm[1]))), ":")
			indexDate = strings.TrimSpace(indexDate)
		}
		for _, lm := range linkRe.FindAllStringSubmatch(block, -1) {
			href, gameID, label := lm[1], lm[2], lm[3]
			if seen[gameID] {
				continue
			}
			seen[gameID] = true
			if strings.HasPrefix(href, "/") {
				href = "https://official.nba.com" + href
			}
			out = append(out, IndexEntry{
				GameID: gameID, ReportURL: html.UnescapeString(href),
				IndexDate: indexDate, Matchup: html.UnescapeString(stripTags(label)),
			})
		}
	}
	if len(out) == 0 {
		for _, lm := range anyLinkRe.FindAllStringSubmatch(page, -1) {
			href, gameID := lm[1], lm[2]
			if seen[gameID] {
				continue
			}
			seen[gameID] = true
			if strings.HasPrefix(href, "/") {
				href = "https://official.nba.com" + href
			}
			out = append(out, IndexEntry{GameID: gameID, ReportURL: html.UnescapeString(href)})
		}
	}
	return out
}

func ParsePeriod(name string) *int {
	value := strings.ToUpper(strings.TrimSpace(name))
	if value == "" {
		return nil
	}
	if m := qRe.FindStringSubmatch(value); m != nil {
		n, _ := strconv.Atoi(m[1])
		return &n
	}
	if m := otRe.FindStringSubmatch(value); m != nil {
		n := 4 + 1
		if m[1] != "" {
			o, _ := strconv.Atoi(m[1])
			n = 4 + o
		}
		return &n
	}
	if m := numEndRe.FindStringSubmatch(value); m != nil {
		n, _ := strconv.Atoi(m[1])
		return &n
	}
	return nil
}

func InferTeamAbbr(comment, player string, valid map[string]bool) string {
	if comment == "" || player == "" || len(valid) == 0 {
		return ""
	}
	text := html.UnescapeString(comment)
	tokens := []string{strings.TrimSpace(player)}
	if parts := strings.Fields(player); len(parts) > 1 {
		tokens = append(tokens, parts[len(parts)-1])
	}
	for _, token := range tokens {
		re := regexp.MustCompile(regexp.QuoteMeta(token) + `(?:'s)?\s*\(([A-Za-z0-9]{2,4})\)`)
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			abbr := strings.ToUpper(m[1])
			if valid[abbr] {
				return abbr
			}
		}
	}
	return ""
}

func ClassifyL2MCall(tax *taxonomy.Taxonomy, rating, callType string) taxonomy.TypeInfo {
	lowered := strings.ToLower(callType)
	code := "officiating.other"
	switch {
	case strings.Contains(lowered, "foul"):
		code = "officiating.uncalled_foul"
	case strings.Contains(lowered, "violation") || strings.Contains(lowered, "out-of-bounds") ||
		strings.Contains(lowered, "stoppage") || strings.Contains(lowered, "travel") ||
		strings.Contains(lowered, "carry") || strings.Contains(lowered, "lane") ||
		strings.Contains(lowered, "inbound"):
		code = "officiating.uncalled_violation"
	case strings.Contains(lowered, "technical") || strings.Contains(lowered, "flagrant"):
		code = "officiating.missed_technical"
	case rating == "INC":
		code = "officiating.incorrect_non_call"
	case rating == "CNC":
		code = "officiating.correct_non_call"
	}
	return tax.Types[code]
}

type l2mGame struct {
	HomeTeam      string `json:"Home_team"`
	AwayTeam      string `json:"Away_team"`
	GameID        string `json:"GameId"`
	HomeTeamScore any    `json:"HomeTeamScore"`
	VisitorScore  any    `json:"VisitorTeamScore"`
	GameDate      string `json:"GameDate"`
	HomeTeamID    int64  `json:"HomeTeamId"`
	AwayTeamID    int64  `json:"AwayTeamId"`
	HomeTeamAbbr  string `json:"Home_team_abbr"`
	AwayTeamAbbr  string `json:"Away_team_abbr"`
	GameDateOut   string `json:"GameDateOut"`
}

type l2mRow struct {
	PeriodName     string `json:"PeriodName"`
	PCTime         string `json:"PCTime"`
	Comment        string `json:"Comment"`
	CallRatingName string `json:"CallRatingName"`
	CallType       string `json:"CallType"`
	CP             string `json:"CP"`
	DP             string `json:"DP"`
	Difficulty     string `json:"Difficulty"`
	VideoLink      any    `json:"VideolLink"`
	Qualifier      any    `json:"Qualifier"`
	PosID          any    `json:"posId"`
	PosTeamID      any    `json:"posTeamId"`
	PosStart       string `json:"posStart"`
	PosEnd         string `json:"posEnd"`
}

type l2mPayload struct {
	Game []l2mGame `json:"game"`
	L2M  []l2mRow  `json:"l2m"`
}

func anyToString(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

func anyToInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int:
		return int64(t)
	case int64:
		return t
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	}
	return 0
}

func ImportReport(tx *sql.Tx, tax *taxonomy.Taxonomy, gameID, reportURL string, payload l2mPayload, rawText, season, indexDate, matchup string) (rows, imported, skippedCalls, skippedUnknown int, err error) {
	var gameInfo l2mGame
	if len(payload.Game) > 0 {
		gameInfo = payload.Game[0]
	}
	if gameInfo.GameID == "" {
		gameInfo.GameID = gameID
	}
	homeAbbr := strings.ToUpper(gameInfo.HomeTeamAbbr)
	awayAbbr := strings.ToUpper(gameInfo.AwayTeamAbbr)
	validAbbrs := map[string]bool{}
	if homeAbbr != "" {
		validAbbrs[homeAbbr] = true
	}
	if awayAbbr != "" {
		validAbbrs[awayAbbr] = true
	}
	gameData := map[string]any{
		"game_id": gameID, "league": "NBA", "season": season,
		"game_date": gameInfo.GameDate, "home_team": gameInfo.HomeTeam,
		"home_abbr": homeAbbr, "away_team": gameInfo.AwayTeam, "away_abbr": awayAbbr,
		"home_score": gameInfo.HomeTeamScore, "away_score": gameInfo.VisitorScore,
		"status": "final", "source_url": reportURL,
	}
	if err = store.UpsertGame(tx, gameData); err != nil {
		return
	}

	rows = len(payload.L2M)
	for _, row := range payload.L2M {
		rating := strings.ToUpper(strings.TrimSpace(row.CallRatingName))
		if rating != "CNC" && rating != "INC" {
			if rating == "CC" || rating == "IC" {
				skippedCalls++
			} else {
				skippedUnknown++
			}
			continue
		}
		callType := strings.TrimSpace(row.CallType)
		info := ClassifyL2MCall(tax, rating, callType)
		desc := strings.TrimSpace(html.UnescapeString(row.Comment))
		if desc == "" {
			desc = callType
		}
		if desc == "" {
			desc = "L2M non-call"
		}
		teamAbbr := InferTeamAbbr(row.Comment, row.CP, validAbbrs)
		possession := ""
		posTeamID := anyToInt64(row.PosTeamID)
		if posTeamID != 0 && posTeamID == gameInfo.HomeTeamID {
			possession = homeAbbr
		} else if posTeamID != 0 && posTeamID == gameInfo.AwayTeamID {
			possession = awayAbbr
		}
		videoLink := anyToString(row.VideoLink)
		videoURL := ""
		if videoLink != "" {
			videoURL = fmt.Sprintf(VideoURLFmt, gameID, videoLink)
		}
		period := ParsePeriod(row.PeriodName)
		sourceKey := "l2m:" + strings.Join([]string{
			gameID, anyToString(row.PosID), row.PCTime, callType, rating,
			row.CP, row.DP, videoLink,
		}, ":")
		fingerprint := model.ComputeFingerprint(gameID, period, row.PCTime, info.Code, row.CP, desc, "")
		playersInvolved, _ := json.Marshal(map[string]string{"called_player": row.CP, "opponent": row.DP})
		severity := "info"
		if rating == "INC" {
			severity = "medium"
		}
		summary := model.AutoSummary("L2M "+rating+" "+info.Label, desc, teamAbbr, row.CP, period, row.PCTime)
		rawJSON, _ := json.Marshal(row)

		_, err = tx.Exec(
			`INSERT INTO unrecorded_events(
			   source_key, fingerprint, game_id, period, clock, team_abbr,
			   primary_player, opponent, players_involved,
			   category_code, subcategory_code, incident_type, call_type, difficulty,
			   whistle_called, ruling, rule_reference, description, summary,
			   severity, event_status, is_breaking, possession_team,
			   source_type, source_url, confidence, verification_status,
			   video_url, raw_json, updated_at
			 ) VALUES (
			   ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
			   0, ?, ?, ?, ?, ?, 'resolved', 0, ?,
			   'l2m_report', ?, 'high', 'official',
			   ?, ?, datetime('now')
			 )
			 ON CONFLICT(source_key) DO UPDATE SET
			   fingerprint=excluded.fingerprint,
			   game_id=excluded.game_id,
			   period=excluded.period,
			   clock=excluded.clock,
			   team_abbr=excluded.team_abbr,
			   primary_player=excluded.primary_player,
			   opponent=excluded.opponent,
			   players_involved=excluded.players_involved,
			   category_code=excluded.category_code,
			   subcategory_code=excluded.subcategory_code,
			   incident_type=excluded.incident_type,
			   call_type=excluded.call_type,
			   difficulty=excluded.difficulty,
			   whistle_called=0,
			   ruling=excluded.ruling,
			   rule_reference=excluded.rule_reference,
			   description=excluded.description,
			   summary=excluded.summary,
			   severity=excluded.severity,
			   event_status='resolved',
			   is_breaking=0,
			   possession_team=excluded.possession_team,
			   source_type='l2m_report',
			   source_url=excluded.source_url,
			   confidence='high',
			   verification_status='official',
			   video_url=excluded.video_url,
			   raw_json=excluded.raw_json,
			   updated_at=datetime('now')`,
			sourceKey, fingerprint, gameID, sqlutil.NullIfNil(int64Ptr(period)),
			row.PCTime, sqlutil.NullIfEmpty(teamAbbr), sqlutil.NullIfEmpty(row.CP),
			sqlutil.NullIfEmpty(row.DP), string(playersInvolved), info.CategoryCode,
			info.SubcategoryCode, info.Code, sqlutil.NullIfEmpty(callType),
			sqlutil.NullIfEmpty(row.Difficulty), sqlutil.NullIfEmpty(rating),
			sqlutil.NullIfEmpty(anyToString(row.Qualifier)), desc, summary,
			severity, sqlutil.NullIfEmpty(possession), reportURL,
			sqlutil.NullIfEmpty(videoURL), string(rawJSON),
		)
		if err != nil {
			return
		}
		imported++
	}

	notesParts := []string{
		fmt.Sprintf("rows=%d", rows),
		fmt.Sprintf("non_calls_imported=%d", imported),
		fmt.Sprintf("called_skipped=%d", skippedCalls),
	}
	if skippedUnknown > 0 {
		notesParts = append(notesParts, fmt.Sprintf("unknown_rating=%d", skippedUnknown))
	}
	if indexDate != "" {
		notesParts = append(notesParts, "index_date="+indexDate)
	}
	if matchup != "" {
		notesParts = append(notesParts, "matchup="+matchup)
	}
	_, err = tx.Exec(
		`INSERT INTO l2m_reports(
		   game_id, season, report_url, fetched_at, parse_status,
		   incident_count, called_skipped, unknown_rating, raw_content, notes
		 ) VALUES (?, ?, ?, datetime('now'), 'parsed', ?, ?, ?, ?, ?)
		 ON CONFLICT(game_id, report_url) DO UPDATE SET
		   season=excluded.season,
		   fetched_at=datetime('now'),
		   parse_status='parsed',
		   incident_count=excluded.incident_count,
		   called_skipped=excluded.called_skipped,
		   unknown_rating=excluded.unknown_rating,
		   raw_content=excluded.raw_content,
		   notes=excluded.notes`,
		gameID, season, reportURL, imported, skippedCalls, skippedUnknown,
		rawText, strings.Join(notesParts, "; "),
	)
	return
}

func int64Ptr(p *int) *int64 {
	if p == nil {
		return nil
	}
	n := int64(*p)
	return &n
}

func recordFailure(db *sql.DB, gameID, reportURL, season, errMsg string) {
	_, _ = db.Exec(
		"INSERT OR IGNORE INTO games(game_id, league, season, status, source_url) VALUES (?, 'NBA', ?, 'final', ?)",
		gameID, season, reportURL,
	)
	if len(errMsg) > 1000 {
		errMsg = errMsg[:1000]
	}
	_, _ = db.Exec(
		`INSERT INTO l2m_reports(game_id, season, report_url, fetched_at, parse_status, incident_count, notes)
		 VALUES (?, ?, ?, datetime('now'), 'failed', 0, ?)
		 ON CONFLICT(game_id, report_url) DO UPDATE SET
		   fetched_at=datetime('now'), parse_status='failed', notes=excluded.notes`,
		gameID, season, reportURL, "error: "+errMsg,
	)
}

func SyncReports(s *store.Store, opts Options) (Stats, error) {
	if opts.Season == "" {
		opts.Season = "2026-27"
	}
	if opts.Delay == 0 {
		opts.Delay = 100 * time.Millisecond
	}
	if opts.Logf == nil {
		opts.Logf = func(format string, args ...any) {
			fmt.Printf("[l2m] "+format+"\n", args...)
		}
	}
	var targets []IndexEntry
	if len(opts.GameIDs) > 0 {
		for _, gid := range opts.GameIDs {
			targets = append(targets, IndexEntry{
				GameID: gid, ReportURL: fmt.Sprintf(ReportURLFmt, gid),
			})
		}
	} else {
		url := opts.IndexURL
		if url == "" {
			url = fmt.Sprintf(IndexURLFmt, opts.Season)
		}
		opts.Logf("Fetching index: %s", url)
		page, err := httpGetText(url, 30*time.Second)
		if err != nil {
			return Stats{}, err
		}
		targets = ParseIndex(page)
		opts.Logf("Found %d L2M report link(s)", len(targets))
	}
	if opts.HasLimit && opts.Limit >= 0 && opts.Limit < len(targets) {
		targets = targets[:opts.Limit]
	}
	var stats Stats
	for _, target := range targets {
		existing, err := sqlutil.QueryRowMap(s.DB,
			"SELECT parse_status FROM l2m_reports WHERE game_id = ? AND report_url = ?",
			target.GameID, target.ReportURL)
		if err != nil {
			return stats, err
		}
		if existing != nil && sqlutil.Str(existing, "parse_status") == "parsed" && !opts.Force {
			stats.SkippedExisting++
			continue
		}
		jsonURL := fmt.Sprintf(ReportJSONFmt, target.GameID)
		rawText, err := httpGetText(jsonURL, 30*time.Second)
		if err != nil {
			stats.Failed++
			opts.Logf("ERROR %s: %v", target.GameID, err)
			recordFailure(s.DB, target.GameID, target.ReportURL, opts.Season, err.Error())
			continue
		}
		var payload l2mPayload
		if err := json.Unmarshal([]byte(rawText), &payload); err != nil {
			stats.Failed++
			opts.Logf("ERROR %s: %v", target.GameID, err)
			recordFailure(s.DB, target.GameID, target.ReportURL, opts.Season, err.Error())
			continue
		}
		tx, err := s.DB.Begin()
		if err != nil {
			return stats, err
		}
		rows, imported, skippedCalls, _, err := ImportReport(
			tx, s.Tax, target.GameID, target.ReportURL, payload, rawText,
			opts.Season, target.IndexDate, target.Matchup,
		)
		if err != nil {
			tx.Rollback()
			stats.Failed++
			opts.Logf("ERROR %s: %v", target.GameID, err)
			recordFailure(s.DB, target.GameID, target.ReportURL, opts.Season, err.Error())
			continue
		}
		if err := tx.Commit(); err != nil {
			return stats, err
		}
		stats.Processed++
		stats.NonCallIncidents += imported
		stats.SkippedCalls += skippedCalls
		opts.Logf("%s: rows=%d imported_non_calls=%d skipped_calls=%d (%s)",
			target.GameID, rows, imported, skippedCalls, target.Matchup)
		if opts.Delay > 0 {
			time.Sleep(opts.Delay)
		}
	}
	opts.Logf("Done: processed=%d skipped_existing=%d failed=%d non_call_incidents=%d skipped_calls=%d",
		stats.Processed, stats.SkippedExisting, stats.Failed, stats.NonCallIncidents, stats.SkippedCalls)
	return stats, nil
}
