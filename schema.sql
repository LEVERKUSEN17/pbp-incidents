-- PBP-unrecorded events database (SQLite)
-- Focus: uncalled fouls/violations, player protests, L2M no-calls, video annotations.
-- Searchable play-by-play and box scores are intentionally NOT duplicated here.

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

INSERT OR IGNORE INTO meta(key, value) VALUES
  ('schema_version', '2'),
  ('focus', 'PBP-unrecorded events: no-calls, protests, L2M, video annotations');

CREATE TABLE IF NOT EXISTS incident_types (
  code TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  description TEXT
);

INSERT OR IGNORE INTO incident_types(code, label, description) VALUES
  ('incorrect_non_call', 'Incorrect Non-Call', 'Official L2M assessment (INC): a call should have been made'),
  ('uncalled_foul', 'Uncalled Foul', 'Contact/foul not whistled, including cases players protest'),
  ('uncalled_violation', 'Uncalled Violation', 'Travel, carry, lane violation, out-of-bounds, etc. not whistled'),
  ('player_protest', 'Player Protest', 'Visible player/coach protest or complaint without a whistle'),
  ('technical_not_called', 'Technical Not Called', 'Technical, flagrant, or delay-of-game not assessed'),
  ('delay_of_game', 'Delay of Game', 'Delay-of-game action not called'),
  ('other', 'Other', 'Any other PBP-unrecorded event');

-- Minimal game context only: no schedule/stat warehouse duplication.
CREATE TABLE IF NOT EXISTS games (
  game_id TEXT PRIMARY KEY,
  league TEXT,
  season TEXT,
  game_date TEXT,
  home_team TEXT,
  home_abbr TEXT,
  away_team TEXT,
  away_abbr TEXT,
  home_score INTEGER,
  away_score INTEGER,
  status TEXT,
  venue TEXT,
  source_url TEXT,
  notes TEXT,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- Core table: incidents that standard play-by-play does not capture.
CREATE TABLE IF NOT EXISTS unrecorded_events (
  incident_id INTEGER PRIMARY KEY AUTOINCREMENT,
  source_key TEXT UNIQUE,
  game_id TEXT NOT NULL,
  period INTEGER,
  clock TEXT,
  wallclock TEXT,
  team_abbr TEXT,
  primary_player TEXT,
  opponent TEXT,
  players_involved TEXT,
  official TEXT,
  incident_type TEXT NOT NULL,
  call_type TEXT,
  difficulty TEXT,
  whistle_called INTEGER NOT NULL DEFAULT 0,
  ruling TEXT,
  rule_reference TEXT,
  description TEXT NOT NULL,
  score_away INTEGER,
  score_home INTEGER,
  possession_team TEXT,
  source_type TEXT NOT NULL,
  source_url TEXT,
  source_published_at TEXT,
  confidence TEXT,
  verification_status TEXT NOT NULL DEFAULT 'unverified',
  video_url TEXT,
  video_start TEXT,
  video_end TEXT,
  notes TEXT,
  raw_json TEXT,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now')),
  FOREIGN KEY (game_id) REFERENCES games(game_id) ON DELETE CASCADE,
  FOREIGN KEY (incident_type) REFERENCES incident_types(code)
);

CREATE INDEX IF NOT EXISTS idx_unrecorded_game ON unrecorded_events(game_id, period, clock);
CREATE INDEX IF NOT EXISTS idx_unrecorded_type ON unrecorded_events(incident_type);
CREATE INDEX IF NOT EXISTS idx_unrecorded_player ON unrecorded_events(primary_player);
CREATE INDEX IF NOT EXISTS idx_unrecorded_verification ON unrecorded_events(verification_status);

-- Multiple sources / clips / quotes per incident.
CREATE TABLE IF NOT EXISTS incident_evidence (
  evidence_id INTEGER PRIMARY KEY AUTOINCREMENT,
  incident_id INTEGER NOT NULL,
  source_type TEXT NOT NULL,
  url TEXT,
  title TEXT,
  publisher TEXT,
  author TEXT,
  published_at TEXT,
  quote TEXT,
  video_url TEXT,
  video_start TEXT,
  video_end TEXT,
  retrieved_at TEXT NOT NULL DEFAULT (datetime('now')),
  notes TEXT,
  FOREIGN KEY (incident_id) REFERENCES unrecorded_events(incident_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_evidence_incident ON incident_evidence(incident_id);

-- Track official NBA Last Two Minute reports fetched/parsed per game.
CREATE TABLE IF NOT EXISTS l2m_reports (
  report_id INTEGER PRIMARY KEY AUTOINCREMENT,
  game_id TEXT NOT NULL,
  season TEXT,
  report_url TEXT NOT NULL,
  published_at TEXT,
  fetched_at TEXT NOT NULL DEFAULT (datetime('now')),
  parse_status TEXT NOT NULL DEFAULT 'pending',
  incident_count INTEGER NOT NULL DEFAULT 0,
  raw_content TEXT,
  notes TEXT,
  UNIQUE (game_id, report_url),
  FOREIGN KEY (game_id) REFERENCES games(game_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_l2m_game ON l2m_reports(game_id);

-- Convenient view joining incident with game context and evidence count.
CREATE VIEW IF NOT EXISTS v_unrecorded_events AS
SELECT
  e.*,
  g.league,
  g.season,
  g.game_date,
  g.home_team,
  g.away_team,
  g.home_score AS game_home_score,
  g.away_score AS game_away_score,
  (SELECT COUNT(*) FROM incident_evidence ev WHERE ev.incident_id = e.incident_id) AS evidence_count
FROM unrecorded_events e
JOIN games g ON g.game_id = e.game_id;
