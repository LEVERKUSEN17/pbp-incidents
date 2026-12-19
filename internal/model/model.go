// Package model contains shared types and deterministic helpers for the Go CLI.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var SeverityRank = map[string]int{"info": 0, "low": 1, "medium": 2, "high": 3, "critical": 4}
var ConfidenceRank = map[string]int{"low": 1, "medium": 2, "high": 3}
var VerificationRank = map[string]int{"rejected": 0, "unverified": 1, "corroborated": 2, "official": 3}

func UTCNowISO() string {
	return time.Now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
}

func NormalizeClock(value string) string {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return ""
	}
	re := regexp.MustCompile(`^(\d{1,2}):(\d{2})(?:\.(\d+))?$`)
	m := re.FindStringSubmatch(raw)
	if m == nil {
		return raw
	}
	mins, _ := strconv.Atoi(m[1])
	out := fmt.Sprintf("%02d:%s", mins, m[2])
	if m[3] != "" {
		out += "." + m[3]
	}
	return out
}

var whitespaceRe = regexp.MustCompile(`\s+`)

func AutoSummary(typeLabel, description, teamAbbr, primaryPlayer string, period *int, clock string) string {
	desc := strings.TrimSpace(whitespaceRe.ReplaceAllString(description, " "))
	var prefixParts []string
	if period != nil && clock != "" {
		prefixParts = append(prefixParts, fmt.Sprintf("Q%d %s", *period, clock))
	} else if clock != "" {
		prefixParts = append(prefixParts, clock)
	}
	if teamAbbr != "" {
		prefixParts = append(prefixParts, teamAbbr)
	}
	if primaryPlayer != "" {
		prefixParts = append(prefixParts, primaryPlayer)
	}
	prefix := strings.Join(prefixParts, " ")
	core := desc
	if typeLabel != "" && !strings.Contains(desc, typeLabel) {
		core = typeLabel + ": " + desc
	}
	if prefix != "" {
		core = "[" + prefix + "] " + core
	}
	if len(core) > 280 {
		core = strings.TrimRight(core[:277], " ") + "..."
	}
	return core
}

func ComputeFingerprint(gameID string, period *int, clock, incidentType, primaryPlayer, description, wallclock string) string {
	periodPart := ""
	if period != nil {
		periodPart = strconv.Itoa(*period)
	}
	parts := []string{
		strings.ToLower(strings.TrimSpace(gameID)),
		periodPart,
		NormalizeClock(clock),
		strings.ToLower(strings.TrimSpace(incidentType)),
		strings.ToLower(strings.TrimSpace(primaryPlayer)),
	}
	if strings.TrimSpace(gameID) == "" || period == nil || clock == "" || incidentType == "" {
		parts = append(parts,
			strings.TrimSpace(whitespaceRe.ReplaceAllString(strings.ToLower(description), " ")),
			strings.TrimSpace(wallclock),
		)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

type evidenceHashPayload struct {
	SourceType string `json:"source_type"`
	URL        string `json:"url"`
	VideoURL   string `json:"video_url"`
	VideoStart string `json:"video_start"`
	VideoEnd   string `json:"video_end"`
	Quote      string `json:"quote"`
	Title      string `json:"title"`
	Publisher  string `json:"publisher"`
}

func ComputeEvidenceHash(sourceType, url, videoURL, videoStart, videoEnd, quote, title, publisher string) string {
	payload := []string{
		strings.ToLower(strings.TrimSpace(sourceType)),
		strings.TrimSpace(url),
		strings.TrimSpace(videoURL),
		strings.TrimSpace(videoStart),
		strings.TrimSpace(videoEnd),
		strings.TrimSpace(quote),
		strings.TrimSpace(title),
		strings.TrimSpace(publisher),
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type Evidence struct {
	SourceType  string `json:"source_type"`
	URL         string `json:"url,omitempty"`
	Title       string `json:"title,omitempty"`
	Publisher   string `json:"publisher,omitempty"`
	Author      string `json:"author,omitempty"`
	PublishedAt string `json:"published_at,omitempty"`
	Quote       string `json:"quote,omitempty"`
	VideoURL    string `json:"video_url,omitempty"`
	VideoStart  string `json:"video_start,omitempty"`
	VideoEnd    string `json:"video_end,omitempty"`
	Credibility string `json:"credibility,omitempty"`
	IsPrimary   bool   `json:"is_primary"`
	Notes       string `json:"notes,omitempty"`
	ContentHash string `json:"content_hash,omitempty"`
}

type NormalizedEvent struct {
	EventKey             string
	SourceKey            string
	Fingerprint          string
	GameID               string
	Game                 map[string]any
	Period               *int
	Clock                string
	Wallclock            string
	OccurredAt           string
	TeamAbbr             string
	PrimaryPlayer        string
	Opponent             string
	PlayersInvolved      string
	Official             string
	CategoryCode         string
	SubcategoryCode      string
	IncidentType         string
	IncidentTypeLabel    string
	CallType             string
	Difficulty           string
	WhistleCalled        bool
	Ruling               string
	RuleReference        string
	Impact               string
	Description          string
	Summary              string
	Notes                string
	Severity             string
	SeverityExplicit     bool
	EventStatus          string
	StatusExplicit       bool
	IsBreaking           bool
	IsBreakingExplicit   bool
	ScoreAway            *int
	ScoreHome            *int
	PossessionTeam       string
	SourceType           string
	SourceURL            string
	SourcePublishedAt    string
	Confidence           string
	ConfidenceExplicit   bool
	VerificationStatus   string
	VerificationExplicit bool
	VideoURL             string
	VideoStart           string
	VideoEnd             string
	Tags                 []string
	TagsJSON             string
	Evidence             []Evidence
	RawJSON              string
}

type IngestResultItem struct {
	Index              int      `json:"index"`
	Action             string   `json:"action"`
	IncidentID         *int64   `json:"incident_id"`
	GameID             string   `json:"game_id,omitempty"`
	EventKey           string   `json:"event_key,omitempty"`
	Fingerprint        string   `json:"fingerprint,omitempty"`
	Category           string   `json:"category,omitempty"`
	Subcategory        string   `json:"subcategory,omitempty"`
	Type               string   `json:"type,omitempty"`
	Severity           string   `json:"severity,omitempty"`
	IsBreaking         bool     `json:"is_breaking,omitempty"`
	EventStatus        string   `json:"event_status,omitempty"`
	VerificationStatus string   `json:"verification_status,omitempty"`
	Summary            string   `json:"summary,omitempty"`
	ChangedFields      []string `json:"changed_fields,omitempty"`
	EvidenceAdded      int      `json:"evidence_added,omitempty"`
	AbsorptionCount    *int64   `json:"absorption_count,omitempty"`
	Error              string   `json:"error,omitempty"`
}

type IngestTotals struct {
	Received          int `json:"received"`
	Created           int `json:"created"`
	Absorbed          int `json:"absorbed"`
	Duplicate         int `json:"duplicate"`
	Rejected          int `json:"rejected"`
	Breaking          int `json:"breaking"`
	AffectedIncidents int `json:"affected_incidents"`
}

type IngestDigestSummary struct {
	Totals      IngestTotals   `json:"totals"`
	ByCategory  map[string]int `json:"by_category"`
	ByType      map[string]int `json:"by_type"`
	BySeverity  map[string]int `json:"by_severity"`
	IncidentIDs []int64        `json:"incident_ids"`
}

type IngestDigest struct {
	Text    string              `json:"text"`
	Summary IngestDigestSummary `json:"summary"`
}

type IngestResult struct {
	SchemaVersion string             `json:"schema_version"`
	GeneratedAt   string             `json:"generated_at"`
	Totals        IngestTotals       `json:"totals"`
	ByCategory    map[string]int     `json:"by_category"`
	ByType        map[string]int     `json:"by_type"`
	BySeverity    map[string]int     `json:"by_severity"`
	Results       []IngestResultItem `json:"results"`
	Digest        IngestDigest       `json:"digest"`
}
