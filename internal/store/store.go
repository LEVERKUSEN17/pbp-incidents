// Package store handles SQLite schema management and shared DB operations.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	pbpincidents "github.com/LEVERKUSEN17/pbp-incidents"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/taxonomy"
	_ "modernc.org/sqlite"
)

type Store struct {
	DB  *sql.DB
	Tax *taxonomy.Taxonomy
}

func DefaultDBPath() string {
	if v := os.Getenv("PBP_DB"); v != "" {
		return v
	}
	return "pbp_incidents.db"
}

func LoadTaxonomy() (*taxonomy.Taxonomy, error) {
	return taxonomy.Load(pbpincidents.TaxonomyJSON)
}

func Open(dbPath string) (*Store, error) {
	if dbPath == "" {
		dbPath = DefaultDBPath()
	}
	if dir := filepath.Dir(dbPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection keeps PRAGMA foreign_keys and write transactions deterministic.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set pragmas: %w", err)
	}
	tax, err := LoadTaxonomy()
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{DB: db, Tax: tax}
	if err := s.EnsureSchema(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.DB != nil {
		return s.DB.Close()
	}
	return nil
}

func (s *Store) tableExists(table string) (bool, error) {
	var name string
	err := s.DB.QueryRow(
		"SELECT name FROM sqlite_master WHERE type='table' AND name=?", table,
	).Scan(&name)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) tableColumns(table string) (map[string]bool, error) {
	rows, err := s.DB.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func (s *Store) EnsureSchema() error {
	exists, err := s.tableExists("unrecorded_events")
	if err != nil {
		return err
	}
	if exists {
		cols, err := s.tableColumns("unrecorded_events")
		if err != nil {
			return err
		}
		if !cols["category_code"] {
			return fmt.Errorf(
				"database has legacy schema v2 (missing category_code); upgrade it first with: " +
					"python3 pbpctl.py --db <path> init",
			)
		}
	}
	if _, err := s.DB.Exec(pbpincidents.SchemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return s.SyncTaxonomy()
}

func (s *Store) SyncTaxonomy() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, code := range s.Tax.CategoryOrder {
		cat := s.Tax.Categories[code]
		if _, err := tx.Exec(
			`INSERT INTO event_categories(code, label, description) VALUES (?, ?, ?)
			 ON CONFLICT(code) DO UPDATE SET label=excluded.label, description=excluded.description`,
			cat.Code, cat.Label, nullable(cat.Description),
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE incident_types SET active = 0"); err != nil {
		return err
	}
	for _, code := range s.Tax.TypeOrder {
		ti := s.Tax.Types[code]
		if _, err := tx.Exec(
			`INSERT INTO incident_types(
			   code, category_code, subcategory_code, label, description,
			   default_severity, breaking_default, pbp_recorded, active
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)
			 ON CONFLICT(code) DO UPDATE SET
			   category_code=excluded.category_code,
			   subcategory_code=excluded.subcategory_code,
			   label=excluded.label,
			   description=excluded.description,
			   default_severity=excluded.default_severity,
			   breaking_default=excluded.breaking_default,
			   pbp_recorded=excluded.pbp_recorded,
			   active=1`,
			ti.Code, ti.CategoryCode, ti.SubcategoryCode, ti.Label,
			nullable(ti.Description), ti.DefaultSeverity,
			boolInt(ti.BreakingDefault), boolInt(ti.PBPRecorded),
		); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO meta(key, value) VALUES('schema_version', '3')
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO meta(key, value) VALUES('taxonomy_version', ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, s.Tax.Version,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO meta(key, value) VALUES('focus', 'PBP-unrecorded events: classification, breaking-event ingestion, evidence, summaries')
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullable(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// UpsertGame inserts/updates minimal game context. Works inside a *sql.Tx or *sql.DB via Execer.
type Execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func UpsertGame(ex Execer, data map[string]any) error {
	gameID := strVal(data, "game_id", "gameId", "id")
	if gameID == "" {
		return nil
	}
	league := strVal(data, "league")
	if league == "" {
		league = "NBA"
	}
	externalIDs := strVal(data, "external_ids_json")
	if externalIDs == "" {
		if v, ok := data["external_ids"]; ok && v != nil {
			if b, err := json.Marshal(v); err == nil {
				externalIDs = string(b)
			}
		}
	}
	_, err := ex.Exec(
		`INSERT INTO games(
		   game_id, league, season, game_date, home_team, home_abbr,
		   away_team, away_abbr, home_score, away_score, status, venue,
		   espn_event_id, external_ids_json, source_url, notes, updated_at
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now'))
		 ON CONFLICT(game_id) DO UPDATE SET
		   league=COALESCE(excluded.league, games.league),
		   season=COALESCE(excluded.season, games.season),
		   game_date=COALESCE(excluded.game_date, games.game_date),
		   home_team=COALESCE(excluded.home_team, games.home_team),
		   home_abbr=COALESCE(excluded.home_abbr, games.home_abbr),
		   away_team=COALESCE(excluded.away_team, games.away_team),
		   away_abbr=COALESCE(excluded.away_abbr, games.away_abbr),
		   home_score=COALESCE(excluded.home_score, games.home_score),
		   away_score=COALESCE(excluded.away_score, games.away_score),
		   status=COALESCE(excluded.status, games.status),
		   venue=COALESCE(excluded.venue, games.venue),
		   espn_event_id=COALESCE(excluded.espn_event_id, games.espn_event_id),
		   external_ids_json=COALESCE(excluded.external_ids_json, games.external_ids_json),
		   source_url=COALESCE(excluded.source_url, games.source_url),
		   notes=COALESCE(excluded.notes, games.notes),
		   updated_at=datetime('now')`,
		gameID, league, optStr(data, "season"), optStr(data, "game_date", "date"),
		optStr(data, "home_team"), optStr(data, "home_abbr"),
		optStr(data, "away_team"), optStr(data, "away_abbr"),
		optInt(data, "home_score"), optInt(data, "away_score"),
		optStr(data, "status"), optStr(data, "venue"),
		optStr(data, "espn_event_id"), nullable(externalIDs),
		optStr(data, "source_url"), optStr(data, "notes"),
	)
	return err
}

func strVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch t := v.(type) {
			case string:
				if strings.TrimSpace(t) != "" {
					return strings.TrimSpace(t)
				}
			case fmt.Stringer:
				return t.String()
			default:
				return fmt.Sprintf("%v", t)
			}
		}
	}
	return ""
}

func optStr(m map[string]any, keys ...string) any {
	s := strVal(m, keys...)
	if s == "" {
		return nil
	}
	return s
}

func optInt(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch t := v.(type) {
			case int:
				return t
			case int64:
				return t
			case float64:
				return int64(t)
			case string:
				if t == "" {
					continue
				}
				var n int64
				if _, err := fmt.Sscan(t, &n); err == nil {
					return n
				}
			}
		}
	}
	return nil
}
