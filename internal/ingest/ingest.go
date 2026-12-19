// Package ingest implements breaking-event normalization, validation,
// absorption/merge and digest generation in Go.
package ingest

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/LEVERKUSEN17/pbp-incidents/internal/model"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/taxonomy"
)

type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

func verr(format string, args ...any) error {
	return ValidationError{Msg: fmt.Sprintf(format, args...)}
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func getMap(m map[string]any, key string) map[string]any {
	if v, ok := m[key]; ok && v != nil {
		if mm, ok := v.(map[string]any); ok {
			return mm
		}
	}
	return map[string]any{}
}

func fieldFirst(a, b map[string]any, key string) any {
	if v, ok := a[key]; ok {
		return v
	}
	if v, ok := b[key]; ok {
		return v
	}
	return nil
}

func toIntPtr(v any, field string) (*int, error) {
	if v == nil || v == "" {
		return nil, nil
	}
	switch t := v.(type) {
	case bool:
		return nil, verr("%s must be an integer, not boolean", field)
	case int:
		n := t
		return &n, nil
	case int64:
		n := int(t)
		return &n, nil
	case float64:
		if t != float64(int64(t)) {
			return nil, verr("%s must be an integer", field)
		}
		n := int(t)
		return &n, nil
	case json.Number:
		n64, err := t.Int64()
		if err != nil {
			return nil, verr("%s must be an integer", field)
		}
		n := int(n64)
		return &n, nil
	case string:
		var n int
		if _, err := fmt.Sscan(strings.TrimSpace(t), &n); err != nil {
			return nil, verr("%s must be an integer", field)
		}
		return &n, nil
	default:
		return nil, verr("%s must be an integer", field)
	}
}

func toBool(v any, def bool) (bool, error) {
	if v == nil {
		return def, nil
	}
	switch t := v.(type) {
	case bool:
		return t, nil
	case int:
		return t != 0, nil
	case int64:
		return t != 0, nil
	case float64:
		return t != 0, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "1", "true", "yes", "y", "on":
			return true, nil
		case "0", "false", "no", "n", "off":
			return false, nil
		}
	}
	return false, verr("invalid boolean value: %v", v)
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

func asJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func ExtractEvents(payload any) ([]map[string]any, error) {
	var events []any
	switch p := payload.(type) {
	case []any:
		events = p
	case map[string]any:
		if ev, ok := p["events"]; ok {
			arr, ok := ev.([]any)
			if !ok {
				return nil, verr("payload.events must be an array")
			}
			events = arr
		} else {
			events = []any{p}
		}
	default:
		return nil, verr("payload must be a JSON object, array, or {\"events\": [...]}")
	}
	if len(events) == 0 {
		return nil, verr("no events found in payload")
	}
	out := make([]map[string]any, 0, len(events))
	for i, ev := range events {
		m, ok := ev.(map[string]any)
		if !ok {
			return nil, verr("event at index %d is not an object", i)
		}
		out = append(out, m)
	}
	return out, nil
}

func NormalizeEvent(raw map[string]any, tax *taxonomy.Taxonomy) (*model.NormalizedEvent, error) {
	gameIn := getMap(raw, "game")
	gameID := firstString(raw, "game_id")
	if gameID == "" {
		gameID = firstString(gameIn, "game_id", "id")
	}
	if gameID == "" {
		return nil, verr("game_id is required (or game.game_id)")
	}

	var typeInfo taxonomy.TypeInfo
	if cls, ok := raw["classification"]; ok && cls != nil {
		ti, err := tax.ValidateClassification(cls)
		if err != nil {
			return nil, ValidationError{Msg: err.Error()}
		}
		typeInfo = ti
	} else {
		legacy := firstString(raw, "incident_type", "type")
		if legacy == "" {
			return nil, verr("classification is required (classification.type)")
		}
		cls := map[string]any{"type": legacy}
		if v := firstString(raw, "category"); v != "" {
			cls["category"] = v
		}
		if v := firstString(raw, "subcategory"); v != "" {
			cls["subcategory"] = v
		}
		ti, err := tax.ValidateClassification(cls)
		if err != nil {
			return nil, ValidationError{Msg: err.Error()}
		}
		typeInfo = ti
	}

	description := firstString(raw, "description", "text")
	if description == "" {
		return nil, verr("description is required")
	}

	occurred := getMap(raw, "occurred")
	period, err := toIntPtr(fieldFirst(occurred, raw, "period"), "period")
	if err != nil {
		return nil, err
	}
	clock := asString(fieldFirst(occurred, raw, "clock"))
	wallclock := asString(fieldFirst(occurred, raw, "wallclock"))
	occurredAt := asString(fieldFirst(occurred, raw, "occurred_at"))
	if occurredAt == "" {
		occurredAt = wallclock
	}
	teamAbbr := strings.ToUpper(asString(fieldFirst(occurred, raw, "team_abbr")))
	if teamAbbr == "" {
		teamAbbr = strings.ToUpper(firstString(raw, "team_abbr", "team"))
	}
	if teamAbbr == "" {
		teamAbbr = strings.ToUpper(asString(occurred["team_abbr"]))
	}

	players := getMap(raw, "players")
	primary := firstString(players, "primary")
	if primary == "" {
		primary = firstString(raw, "primary_player", "player")
	}
	opponent := firstString(players, "opponent")
	if opponent == "" {
		opponent = firstString(raw, "opponent")
	}
	var involvedRaw any
	if v, ok := players["involved"]; ok {
		involvedRaw = v
	} else if v, ok := raw["players_involved"]; ok {
		involvedRaw = v
	}
	playersInvolved := ""
	if involvedRaw != nil {
		switch t := involvedRaw.(type) {
		case []any, []string, map[string]any:
			playersInvolved = asJSONString(t)
		case string:
			playersInvolved = strings.TrimSpace(t)
		default:
			playersInvolved = fmt.Sprintf("%v", t)
		}
	}

	official := asString(raw["official"])

	assessment := getMap(raw, "assessment")
	whistleCalled, err := toBool(fieldFirst(assessment, raw, "whistle_called"), false)
	if err != nil {
		return nil, err
	}
	ruling := strings.ToUpper(asString(fieldFirst(assessment, raw, "ruling")))
	if ruling != "" {
		switch ruling {
		case "CC", "IC", "CNC", "INC":
		default:
			return nil, verr("assessment.ruling must be one of [CC CNC IC INC]")
		}
	}
	ruleRef := asString(fieldFirst(assessment, raw, "rule_reference"))
	severityRaw := asString(fieldFirst(assessment, raw, "severity"))
	severityExplicit := severityRaw != ""
	severity, err := tax.ValidateSeverity(severityRaw, typeInfo.DefaultSeverity)
	if err != nil {
		return nil, ValidationError{Msg: err.Error()}
	}
	impact := asString(fieldFirst(assessment, raw, "impact"))
	callType := firstString(raw, "call_type")
	if callType == "" {
		callType = asString(assessment["call_type"])
	}
	difficulty := firstString(raw, "difficulty")
	if difficulty == "" {
		difficulty = asString(assessment["difficulty"])
	}

	summary := asString(raw["summary"])
	if summary == "" {
		summary = model.AutoSummary(typeInfo.Label, description, teamAbbr, primary, period, clock)
	}
	notes := asString(raw["notes"])

	isBreaking := typeInfo.BreakingDefault
	isBreakingExplicit := false
	if v, ok := raw["is_breaking"]; ok && v != nil {
		b, err := toBool(v, typeInfo.BreakingDefault)
		if err != nil {
			return nil, err
		}
		isBreaking = b
		isBreakingExplicit = true
	}

	statusRaw := asString(fieldFirst(raw, raw, "event_status"))
	if statusRaw == "" {
		statusRaw = asString(raw["status"])
	}
	statusExplicit := statusRaw != ""
	eventStatus, err := tax.ValidateStatus(statusRaw)
	if err != nil {
		return nil, ValidationError{Msg: err.Error()}
	}

	sourceIn := getMap(raw, "source")
	sourceTypeRaw := firstString(sourceIn, "source_type")
	if sourceTypeRaw == "" {
		sourceTypeRaw = firstString(raw, "source_type")
	}
	if sourceTypeRaw == "" {
		sourceTypeRaw = "manual"
	}
	sourceType, err := tax.ValidateSourceType(sourceTypeRaw)
	if err != nil {
		return nil, ValidationError{Msg: err.Error()}
	}
	sourceURL := firstString(sourceIn, "url")
	if sourceURL == "" {
		sourceURL = firstString(raw, "source_url")
	}
	sourcePublishedAt := firstString(sourceIn, "published_at")
	if sourcePublishedAt == "" {
		sourcePublishedAt = firstString(raw, "source_published_at")
	}
	confidenceRaw := firstString(raw, "confidence")
	if confidenceRaw == "" {
		confidenceRaw = firstString(sourceIn, "confidence")
	}
	confidence, err := tax.ValidateConfidence(confidenceRaw)
	if err != nil {
		return nil, ValidationError{Msg: err.Error()}
	}
	confidenceExplicit := confidence != ""
	verificationRaw := firstString(raw, "verification_status")
	if verificationRaw == "" {
		verificationRaw = firstString(sourceIn, "verification_status")
	}
	verificationExplicit := verificationRaw != ""
	verification, err := tax.ValidateVerification(verificationRaw)
	if err != nil {
		return nil, ValidationError{Msg: err.Error()}
	}

	context := getMap(raw, "context")
	scoreAway, err := toIntPtr(fieldFirst(context, raw, "score_away"), "score_away")
	if err != nil {
		return nil, err
	}
	scoreHome, err := toIntPtr(fieldFirst(context, raw, "score_home"), "score_home")
	if err != nil {
		return nil, err
	}
	possession := strings.ToUpper(asString(fieldFirst(context, raw, "possession_team")))
	if possession == "" {
		possession = strings.ToUpper(asString(occurred["possession_team"]))
	}

	videoURL := firstString(raw, "video_url")
	if videoURL == "" {
		videoURL = firstString(sourceIn, "video_url")
	}
	videoStart := firstString(raw, "video_start")
	if videoStart == "" {
		videoStart = firstString(sourceIn, "video_start")
	}
	videoEnd := firstString(raw, "video_end")
	if videoEnd == "" {
		videoEnd = firstString(sourceIn, "video_end")
	}

	tags, err := parseTags(raw["tags"])
	if err != nil {
		return nil, err
	}

	eventKey := firstString(raw, "event_key")
	sourceKey := firstString(raw, "source_key")
	if sourceKey == "" {
		sourceKey = eventKey
	}

	var evidence []model.Evidence
	if rawEv, ok := raw["evidence"]; ok && rawEv != nil {
		arr, ok := rawEv.([]any)
		if !ok {
			return nil, verr("evidence must be an array")
		}
		for i, e := range arr {
			em, ok := e.(map[string]any)
			if !ok {
				return nil, verr("evidence[%d] must be an object", i)
			}
			evSourceRaw := firstString(em, "source_type")
			if evSourceRaw == "" {
				evSourceRaw = sourceType
			}
			evSource, err := tax.ValidateSourceType(evSourceRaw)
			if err != nil {
				return nil, verr("evidence[%d]: %v", i, err)
			}
			credRaw := firstString(em, "credibility")
			if credRaw == "" {
				credRaw = firstString(em, "confidence")
			}
			cred, err := tax.ValidateConfidence(credRaw)
			if err != nil {
				return nil, verr("evidence[%d]: %v", i, err)
			}
			ev := model.Evidence{
				SourceType: evSource, URL: asString(em["url"]), Title: asString(em["title"]),
				Publisher: asString(em["publisher"]), Author: asString(em["author"]),
				PublishedAt: asString(em["published_at"]), Quote: asString(em["quote"]),
				VideoURL: asString(em["video_url"]), VideoStart: asString(em["video_start"]),
				VideoEnd: asString(em["video_end"]), Credibility: cred, Notes: asString(em["notes"]),
			}
			if b, ok := em["is_primary"]; ok && b != nil {
				val, err := toBool(b, false)
				if err != nil {
					return nil, err
				}
				ev.IsPrimary = val
			}
			ev.ContentHash = model.ComputeEvidenceHash(
				ev.SourceType, ev.URL, ev.VideoURL, ev.VideoStart, ev.VideoEnd,
				ev.Quote, ev.Title, ev.Publisher,
			)
			evidence = append(evidence, ev)
		}
	}
	if len(evidence) == 0 && (sourceURL != "" || videoURL != "" || sourceType != "manual") {
		ev := model.Evidence{
			SourceType: sourceType, URL: sourceURL, PublishedAt: sourcePublishedAt,
			VideoURL: videoURL, VideoStart: videoStart, VideoEnd: videoEnd,
			Credibility: confidence, IsPrimary: true, Notes: "Auto-created from primary source fields",
		}
		ev.ContentHash = model.ComputeEvidenceHash(
			ev.SourceType, ev.URL, ev.VideoURL, ev.VideoStart, ev.VideoEnd, "", "", "",
		)
		evidence = append(evidence, ev)
	}

	gameData := map[string]any{}
	for k, v := range gameIn {
		gameData[k] = v
	}
	gameData["game_id"] = gameID
	for _, key := range []string{
		"league", "season", "game_date", "date", "home_team", "home_abbr",
		"away_team", "away_abbr", "home_score", "away_score", "status",
		"venue", "espn_event_id", "external_ids", "external_ids_json",
		"source_url", "notes",
	} {
		if v, ok := raw[key]; ok && v != nil {
			gameData[key] = v
		}
	}
	if firstString(gameData, "league") == "" {
		gameData["league"] = "NBA"
	}

	fingerprint := model.ComputeFingerprint(gameID, period, clock, typeInfo.Code, primary, description, wallclock)
	rawJSON := asJSONString(raw)
	tagsJSON := asJSONString(tags)

	return &model.NormalizedEvent{
		EventKey: eventKey, SourceKey: sourceKey, Fingerprint: fingerprint,
		GameID: gameID, Game: gameData, Period: period, Clock: clock,
		Wallclock: wallclock, OccurredAt: occurredAt, TeamAbbr: teamAbbr,
		PrimaryPlayer: primary, Opponent: opponent, PlayersInvolved: playersInvolved,
		Official: official, CategoryCode: typeInfo.CategoryCode,
		SubcategoryCode: typeInfo.SubcategoryCode, IncidentType: typeInfo.Code,
		IncidentTypeLabel: typeInfo.Label, CallType: callType, Difficulty: difficulty,
		WhistleCalled: whistleCalled, Ruling: ruling, RuleReference: ruleRef,
		Impact: impact, Description: description, Summary: summary, Notes: notes,
		Severity: severity, SeverityExplicit: severityExplicit,
		EventStatus: eventStatus, StatusExplicit: statusExplicit,
		IsBreaking: isBreaking, IsBreakingExplicit: isBreakingExplicit,
		ScoreAway: scoreAway, ScoreHome: scoreHome, PossessionTeam: possession,
		SourceType: sourceType, SourceURL: sourceURL, SourcePublishedAt: sourcePublishedAt,
		Confidence: confidence, ConfidenceExplicit: confidenceExplicit,
		VerificationStatus: verification, VerificationExplicit: verificationExplicit,
		VideoURL: videoURL, VideoStart: videoStart, VideoEnd: videoEnd,
		Tags: tags, TagsJSON: tagsJSON, Evidence: evidence, RawJSON: rawJSON,
	}, nil
}

func parseTags(v any) ([]string, error) {
	var rawList []string
	if v == nil {
		return []string{}, nil
	}
	switch t := v.(type) {
	case string:
		rawList = []string{t}
	case []any:
		for _, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, verr("tags must be an array of strings")
			}
			rawList = append(rawList, s)
		}
	case []string:
		rawList = t
	default:
		return nil, verr("tags must be an array of strings")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, s := range rawList {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

func nullStr(s string) any { return sqlutil.NullIfEmpty(s) }

func insertEvidence(tx *sql.Tx, incidentID int64, evidence []model.Evidence, defaultPrimary bool) (int, error) {
	existingHashes := map[string]bool{}
	rows, err := tx.Query("SELECT content_hash FROM incident_evidence WHERE incident_id = ? AND content_hash IS NOT NULL", incidentID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return 0, err
		}
		existingHashes[h] = true
	}
	rows.Close()
	var existingCount int
	if err := tx.QueryRow("SELECT COUNT(*) FROM incident_evidence WHERE incident_id = ?", incidentID).Scan(&existingCount); err != nil {
		return 0, err
	}
	added := 0
	for _, ev := range evidence {
		if existingHashes[ev.ContentHash] {
			continue
		}
		isPrimary := 0
		if ev.IsPrimary || (defaultPrimary && existingCount == 0) {
			isPrimary = 1
		}
		_, err := tx.Exec(
			`INSERT INTO incident_evidence(
			   incident_id, source_type, url, title, publisher, author,
			   published_at, quote, video_url, video_start, video_end,
			   credibility, is_primary, content_hash, notes
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			incidentID, ev.SourceType, nullStr(ev.URL), nullStr(ev.Title),
			nullStr(ev.Publisher), nullStr(ev.Author), nullStr(ev.PublishedAt),
			nullStr(ev.Quote), nullStr(ev.VideoURL), nullStr(ev.VideoStart),
			nullStr(ev.VideoEnd), nullStr(ev.Credibility), isPrimary,
			ev.ContentHash, nullStr(ev.Notes),
		)
		if err != nil {
			return added, err
		}
		existingHashes[ev.ContentHash] = true
		existingCount++
		added++
	}
	return added, nil
}

func logIngestion(ex sqlutil.Querier, incidentID any, eventKey, action string, raw map[string]any, result any, errStr string) error {
	payloadJSON := asJSONString(raw)
	resultJSON := asJSONString(result)
	_, err := ex.Exec(
		`INSERT INTO incident_ingestions(incident_id, event_key, action, payload_json, result_json, error)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		incidentID, nullStr(eventKey), action, payloadJSON, resultJSON, nullStr(errStr),
	)
	return err
}

func insertNewIncident(tx *sql.Tx, norm *model.NormalizedEvent) (int64, error) {
	if err := store.UpsertGame(tx, norm.Game); err != nil {
		return 0, err
	}
	res, err := tx.Exec(
		`INSERT INTO unrecorded_events(
		   source_key, fingerprint, game_id, period, clock, wallclock, occurred_at,
		   team_abbr, primary_player, opponent, players_involved, official,
		   category_code, subcategory_code, incident_type, call_type, difficulty,
		   whistle_called, ruling, rule_reference, impact, description, summary, notes,
		   severity, event_status, is_breaking, score_away, score_home, possession_team,
		   source_type, source_url, source_published_at, confidence, verification_status,
		   video_url, video_start, video_end, tags_json, raw_json, absorption_count
		 ) VALUES (
		   ?, ?, ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?,
		   ?, ?, ?, ?, ?, 1
		 )`,
		nullStr(norm.SourceKey), norm.Fingerprint, norm.GameID,
		sqlutil.NullIfNil(int64Ptr(norm.Period)), nullStr(norm.Clock), nullStr(norm.Wallclock),
		nullStr(norm.OccurredAt), nullStr(norm.TeamAbbr), nullStr(norm.PrimaryPlayer),
		nullStr(norm.Opponent), nullStr(norm.PlayersInvolved), nullStr(norm.Official),
		norm.CategoryCode, norm.SubcategoryCode, norm.IncidentType, nullStr(norm.CallType),
		nullStr(norm.Difficulty), boolInt(norm.WhistleCalled), nullStr(norm.Ruling),
		nullStr(norm.RuleReference), nullStr(norm.Impact), norm.Description, norm.Summary,
		nullStr(norm.Notes), norm.Severity, norm.EventStatus, boolInt(norm.IsBreaking),
		sqlutil.NullIfNil(int64Ptr(norm.ScoreAway)), sqlutil.NullIfNil(int64Ptr(norm.ScoreHome)),
		nullStr(norm.PossessionTeam), norm.SourceType, nullStr(norm.SourceURL),
		nullStr(norm.SourcePublishedAt), nullStr(norm.Confidence), norm.VerificationStatus,
		nullStr(norm.VideoURL), nullStr(norm.VideoStart), nullStr(norm.VideoEnd),
		norm.TagsJSON, norm.RawJSON,
	)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := insertEvidence(tx, id, norm.Evidence, true); err != nil {
		return 0, err
	}
	return id, nil
}

func int64Ptr(p *int) *int64 {
	if p == nil {
		return nil
	}
	n := int64(*p)
	return &n
}

func mergeTags(existing string, incoming []string) string {
	var current []string
	if existing != "" {
		_ = json.Unmarshal([]byte(existing), &current)
	}
	seen := map[string]bool{}
	out := []string{}
	for _, s := range append(current, incoming...) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return asJSONString(out)
}

func absorbIntoExisting(tx *sql.Tx, existing map[string]any, norm *model.NormalizedEvent) ([]string, int, error) {
	incidentID := sqlutil.Int(existing, "incident_id")
	updates := map[string]any{}

	// Core factual string fields.
	stringFields := map[string]string{
		"clock": norm.Clock, "wallclock": norm.Wallclock, "occurred_at": norm.OccurredAt,
		"team_abbr": norm.TeamAbbr, "primary_player": norm.PrimaryPlayer,
		"opponent": norm.Opponent, "players_involved": norm.PlayersInvolved,
		"official": norm.Official, "category_code": norm.CategoryCode,
		"subcategory_code": norm.SubcategoryCode, "incident_type": norm.IncidentType,
		"call_type": norm.CallType, "difficulty": norm.Difficulty, "ruling": norm.Ruling,
		"rule_reference": norm.RuleReference, "impact": norm.Impact,
		"description": norm.Description, "summary": norm.Summary, "notes": norm.Notes,
		"possession_team": norm.PossessionTeam, "video_url": norm.VideoURL,
		"video_start": norm.VideoStart, "video_end": norm.VideoEnd,
	}
	for field, val := range stringFields {
		if val != "" && sqlutil.Str(existing, field) != val {
			updates[field] = val
		}
	}
	if norm.Period != nil && int(sqlutil.Int(existing, "period")) != *norm.Period {
		updates["period"] = *norm.Period
	}
	if norm.ScoreAway != nil && int(sqlutil.Int(existing, "score_away")) != *norm.ScoreAway {
		updates["score_away"] = *norm.ScoreAway
	}
	if norm.ScoreHome != nil && int(sqlutil.Int(existing, "score_home")) != *norm.ScoreHome {
		updates["score_home"] = *norm.ScoreHome
	}
	for field, val := range map[string]string{
		"source_type": norm.SourceType, "source_url": norm.SourceURL,
		"source_published_at": norm.SourcePublishedAt,
	} {
		if sqlutil.Str(existing, field) == "" && val != "" {
			updates[field] = val
		}
	}

	curSeverity := sqlutil.Str(existing, "severity")
	if model.SeverityRank[norm.Severity] > model.SeverityRank[curSeverity] {
		updates["severity"] = norm.Severity
	}
	if norm.StatusExplicit && norm.EventStatus != sqlutil.Str(existing, "event_status") {
		updates["event_status"] = norm.EventStatus
	}
	if norm.IsBreaking && !sqlutil.Bool(existing, "is_breaking") {
		updates["is_breaking"] = 1
	}
	if norm.Confidence != "" {
		curConf := sqlutil.Str(existing, "confidence")
		if model.ConfidenceRank[norm.Confidence] > model.ConfidenceRank[curConf] {
			updates["confidence"] = norm.Confidence
		}
	}
	mergedTags := mergeTags(sqlutil.Str(existing, "tags_json"), norm.Tags)
	oldTags := sqlutil.Str(existing, "tags_json")
	if oldTags == "" {
		oldTags = "[]"
	}
	if mergedTags != oldTags {
		updates["tags_json"] = mergedTags
	}

	incomingEvidence := append([]model.Evidence(nil), norm.Evidence...)
	if norm.SourceURL != "" || norm.VideoURL != "" || norm.SourceType != "manual" {
		sourceHash := model.ComputeEvidenceHash(
			norm.SourceType, norm.SourceURL, norm.VideoURL, norm.VideoStart, norm.VideoEnd, "", "", "",
		)
		existingHashes := map[string]bool{}
		rows, err := tx.Query("SELECT content_hash FROM incident_evidence WHERE incident_id=? AND content_hash IS NOT NULL", incidentID)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return nil, 0, err
			}
			existingHashes[h] = true
		}
		rows.Close()
		sourceInIncoming := false
		for _, ev := range incomingEvidence {
			if ev.SourceType == norm.SourceType && ev.URL == norm.SourceURL && ev.VideoURL == norm.VideoURL {
				sourceInIncoming = true
				break
			}
		}
		hashInIncoming := false
		for _, ev := range incomingEvidence {
			if ev.ContentHash == sourceHash {
				hashInIncoming = true
				break
			}
		}
		if !existingHashes[sourceHash] && !sourceInIncoming && !hashInIncoming {
			incomingEvidence = append(incomingEvidence, model.Evidence{
				SourceType: norm.SourceType, URL: norm.SourceURL,
				PublishedAt: norm.SourcePublishedAt, VideoURL: norm.VideoURL,
				VideoStart: norm.VideoStart, VideoEnd: norm.VideoEnd,
				Credibility: norm.Confidence, IsPrimary: false,
				ContentHash: sourceHash, Notes: "Auto-created from absorbed primary source",
			})
		}
	}
	evidenceAdded, err := insertEvidence(tx, incidentID, incomingEvidence, false)
	if err != nil {
		return nil, 0, err
	}

	curVer := sqlutil.Str(existing, "verification_status")
	if curVer == "" {
		curVer = "unverified"
	}
	newVer := curVer
	if norm.VerificationExplicit && model.VerificationRank[norm.VerificationStatus] > model.VerificationRank[curVer] {
		newVer = norm.VerificationStatus
	}
	if evidenceAdded > 0 && curVer == "unverified" && newVer == "unverified" {
		newVer = "corroborated"
	}
	if newVer != curVer {
		updates["verification_status"] = newVer
	}

	updates["absorption_count"] = sqlutil.Int(existing, "absorption_count") + 1

	changed := []string{}
	for field, val := range updates {
		if !equalDBValue(existing[field], val) {
			changed = append(changed, field)
		}
	}
	if len(updates) == 0 {
		return changed, evidenceAdded, nil
	}
	keys := make([]string, 0, len(updates))
	for k := range updates {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	setParts := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys)+1)
	for _, k := range keys {
		setParts = append(setParts, fmt.Sprintf("%s = ?", k))
		args = append(args, updates[k])
	}
	args = append(args, incidentID)
	query := fmt.Sprintf("UPDATE unrecorded_events SET %s, updated_at = datetime('now') WHERE incident_id = ?", strings.Join(setParts, ", "))
	if _, err := tx.Exec(query, args...); err != nil {
		return nil, 0, err
	}
	sort.Strings(changed)
	return changed, evidenceAdded, nil
}

func equalDBValue(existing any, incoming any) bool {
	if existing == nil && incoming == nil {
		return true
	}
	es := sqlutil.Str(map[string]any{"v": existing}, "v")
	is := sqlutil.Str(map[string]any{"v": incoming}, "v")
	return es == is
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func buildItemFromRow(idx int, action string, incidentID int64, norm *model.NormalizedEvent,
	row map[string]any, changed []string, evidenceAdded int) model.IngestResultItem {
	id := incidentID
	item := model.IngestResultItem{
		Index: idx, Action: action, IncidentID: &id,
		GameID: sqlutil.Str(row, "game_id"), EventKey: norm.EventKey,
		Fingerprint: norm.Fingerprint,
		Category:    sqlutil.Str(row, "category_code"), Subcategory: sqlutil.Str(row, "subcategory_code"),
		Type: sqlutil.Str(row, "incident_type"), Severity: sqlutil.Str(row, "severity"),
		IsBreaking: sqlutil.Bool(row, "is_breaking"), EventStatus: sqlutil.Str(row, "event_status"),
		VerificationStatus: sqlutil.Str(row, "verification_status"), Summary: sqlutil.Str(row, "summary"),
		ChangedFields: changed, EvidenceAdded: evidenceAdded,
	}
	if n := sqlutil.IntPtr(row, "absorption_count"); n != nil {
		item.AbsorptionCount = n
	}
	if action == "created" {
		item.GameID = norm.GameID
		item.Category = norm.CategoryCode
		item.Subcategory = norm.SubcategoryCode
		item.Type = norm.IncidentType
		item.Severity = norm.Severity
		item.IsBreaking = norm.IsBreaking
		item.EventStatus = norm.EventStatus
		item.VerificationStatus = norm.VerificationStatus
		item.Summary = norm.Summary
		item.EvidenceAdded = len(norm.Evidence)
	}
	return item
}

func IngestPayload(s *store.Store, payload any) (*model.IngestResult, error) {
	events, err := ExtractEvents(payload)
	if err != nil {
		return nil, err
	}
	tax := s.Tax
	results := make([]model.IngestResultItem, 0, len(events))

	for idx, raw := range events {
		norm, err := NormalizeEvent(raw, tax)
		if err != nil {
			item := model.IngestResultItem{
				Index: idx, Action: "rejected", EventKey: asString(raw["event_key"]), Error: err.Error(),
			}
			_ = logIngestion(s.DB, nil, item.EventKey, "rejected", raw, item, err.Error())
			results = append(results, item)
			continue
		}
		tx, err := s.DB.Begin()
		if err != nil {
			return nil, err
		}
		existing, err := findExisting(tx, norm)
		if err != nil {
			tx.Rollback()
			return nil, err
		}
		if existing == nil {
			id, err := insertNewIncident(tx, norm)
			if err != nil {
				tx.Rollback()
				item := model.IngestResultItem{Index: idx, Action: "rejected", EventKey: norm.EventKey, Error: "database error: " + err.Error()}
				_ = logIngestion(s.DB, nil, norm.EventKey, "rejected", raw, item, item.Error)
				results = append(results, item)
				continue
			}
			row, err := sqlutil.QueryRowMap(tx, "SELECT * FROM unrecorded_events WHERE incident_id = ?", id)
			if err != nil {
				tx.Rollback()
				return nil, err
			}
			item := buildItemFromRow(idx, "created", id, norm, row, nil, 0)
			if err := logIngestion(tx, id, norm.EventKey, "created", raw, item, ""); err != nil {
				tx.Rollback()
				return nil, err
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			results = append(results, item)
		} else {
			incidentID := sqlutil.Int(existing, "incident_id")
			action := ""
			changed := []string{}
			evidenceAdded := 0
			key := norm.EventKey
			if key == "" {
				key = norm.SourceKey
			}
			duplicate := false
			if key != "" {
				dup, err := sqlutil.QueryRowMap(tx,
					"SELECT ingest_id FROM incident_ingestions WHERE incident_id = ? AND event_key = ? AND payload_json = ?",
					incidentID, key, norm.RawJSON)
				if err != nil {
					tx.Rollback()
					return nil, err
				}
				if dup != nil {
					duplicate = true
				}
			}
			if !duplicate && norm.SourceKey != "" &&
				sqlutil.Str(existing, "source_key") == norm.SourceKey &&
				sqlutil.Str(existing, "raw_json") == norm.RawJSON {
				duplicate = true
			}
			if duplicate {
				action = "duplicate"
			} else {
				changed, evidenceAdded, err = absorbIntoExisting(tx, existing, norm)
				if err != nil {
					tx.Rollback()
					item := model.IngestResultItem{Index: idx, Action: "rejected", EventKey: norm.EventKey, Error: "database error: " + err.Error()}
					_ = logIngestion(s.DB, nil, norm.EventKey, "rejected", raw, item, item.Error)
					results = append(results, item)
					continue
				}
				if len(changed) > 0 || evidenceAdded > 0 {
					action = "absorbed"
				} else {
					action = "duplicate"
				}
			}
			row, err := sqlutil.QueryRowMap(tx, "SELECT * FROM unrecorded_events WHERE incident_id = ?", incidentID)
			if err != nil {
				tx.Rollback()
				return nil, err
			}
			item := buildItemFromRow(idx, action, incidentID, norm, row, changed, evidenceAdded)
			if err := logIngestion(tx, incidentID, norm.EventKey, action, raw, item, ""); err != nil {
				tx.Rollback()
				return nil, err
			}
			if err := tx.Commit(); err != nil {
				return nil, err
			}
			results = append(results, item)
		}
	}

	digest := BuildDigest(results, len(events))
	return &model.IngestResult{
		SchemaVersion: "1.0", GeneratedAt: model.UTCNowISO(),
		Totals: digest.Summary.Totals, ByCategory: digest.Summary.ByCategory,
		ByType: digest.Summary.ByType, BySeverity: digest.Summary.BySeverity,
		Results: results, Digest: digest,
	}, nil
}

func findExisting(tx *sql.Tx, norm *model.NormalizedEvent) (map[string]any, error) {
	var existing map[string]any
	var err error
	if norm.SourceKey != "" {
		existing, err = sqlutil.QueryRowMap(tx, "SELECT * FROM unrecorded_events WHERE source_key = ?", norm.SourceKey)
		if err != nil {
			return nil, err
		}
	}
	if existing == nil && norm.Fingerprint != "" {
		existing, err = sqlutil.QueryRowMap(tx,
			"SELECT * FROM unrecorded_events WHERE fingerprint = ? ORDER BY incident_id LIMIT 1", norm.Fingerprint)
		if err != nil {
			return nil, err
		}
	}
	return existing, nil
}

func BuildDigest(results []model.IngestResultItem, received int) model.IngestDigest {
	totals := model.IngestTotals{Received: received}
	byCategory := map[string]int{}
	byType := map[string]int{}
	bySeverity := map[string]int{}
	latest := map[int64]model.IngestResultItem{}
	idSet := map[int64]bool{}

	for _, r := range results {
		switch r.Action {
		case "created":
			totals.Created++
		case "absorbed":
			totals.Absorbed++
		case "duplicate":
			totals.Duplicate++
		case "rejected":
			totals.Rejected++
		}
		if r.IncidentID != nil {
			latest[*r.IncidentID] = r
			idSet[*r.IncidentID] = true
		}
	}
	for _, r := range latest {
		if r.IsBreaking {
			totals.Breaking++
		}
		if r.Category != "" {
			byCategory[r.Category]++
		}
		if r.Type != "" {
			byType[r.Type]++
		}
		if r.Severity != "" {
			bySeverity[r.Severity]++
		}
	}
	totals.AffectedIncidents = len(idSet)
	ids := make([]int64, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	lines := []string{
		fmt.Sprintf("Breaking-event intake: received=%d, created=%d, absorbed=%d, duplicate=%d, rejected=%d, affected_incidents=%d, breaking=%d",
			received, totals.Created, totals.Absorbed, totals.Duplicate, totals.Rejected, totals.AffectedIncidents, totals.Breaking),
	}
	if len(byCategory) > 0 {
		lines = append(lines, "By category (unique affected incidents): "+formatCounts(byCategory))
	}
	if len(bySeverity) > 0 {
		lines = append(lines, "By severity (unique affected incidents): "+formatCounts(bySeverity))
	}
	var breakingItems []model.IngestResultItem
	for _, r := range latest {
		if r.IsBreaking && r.Action != "rejected" {
			breakingItems = append(breakingItems, r)
		}
	}
	sort.Slice(breakingItems, func(i, j int) bool {
		si := model.SeverityRank[breakingItems[i].Severity]
		sj := model.SeverityRank[breakingItems[j].Severity]
		if si != sj {
			return si > sj
		}
		ii, jj := int64(0), int64(0)
		if breakingItems[i].IncidentID != nil {
			ii = *breakingItems[i].IncidentID
		}
		if breakingItems[j].IncidentID != nil {
			jj = *breakingItems[j].IncidentID
		}
		return ii < jj
	})
	if len(breakingItems) > 0 {
		lines = append(lines, "Breaking items:")
		for i, r := range breakingItems {
			if i >= 10 {
				lines = append(lines, fmt.Sprintf("  ... and %d more", len(breakingItems)-10))
				break
			}
			id := int64(0)
			if r.IncidentID != nil {
				id = *r.IncidentID
			}
			lines = append(lines, fmt.Sprintf("  - #%d [%s] %s (%s) — %s", id, r.GameID, r.Type, r.Severity, r.Summary))
		}
	}
	var rejected []model.IngestResultItem
	for _, r := range results {
		if r.Action == "rejected" {
			rejected = append(rejected, r)
		}
	}
	if len(rejected) > 0 {
		lines = append(lines, "Rejected items:")
		for i, r := range rejected {
			if i >= 10 {
				lines = append(lines, fmt.Sprintf("  ... and %d more", len(rejected)-10))
				break
			}
			lines = append(lines, fmt.Sprintf("  - index %d: %s", r.Index, r.Error))
		}
	}
	return model.IngestDigest{
		Text: strings.Join(lines, "\n"),
		Summary: model.IngestDigestSummary{
			Totals: totals, ByCategory: byCategory, ByType: byType,
			BySeverity: bySeverity, IncidentIDs: ids,
		},
	}
}

func formatCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}
