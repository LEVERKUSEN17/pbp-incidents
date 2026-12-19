-- PBP-unrecorded events database (SQLite), schema v3
-- Focus: classification and longitudinal tracking of events NOT captured by
-- standard play-by-play: no-calls, protests, injuries, crowd/security,
-- operations, broadcast failures, breaking-event absorption and summaries.
--
-- Shared by the Python and Go implementations. Run migrations/ensure_schema
-- in pbp_incidents/db.py for upgrades from schema v2.

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

INSERT OR IGNORE INTO meta(key, value) VALUES
  ('schema_version', '3'),
  ('taxonomy_version', '1.0'),
  ('focus', 'PBP-unrecorded events: classification, breaking-event ingestion, evidence, summaries');

CREATE TABLE IF NOT EXISTS event_categories (
  code TEXT PRIMARY KEY,
  label TEXT NOT NULL,
  description TEXT
);

CREATE TABLE IF NOT EXISTS incident_types (
  code TEXT PRIMARY KEY,
  category_code TEXT NOT NULL,
  subcategory_code TEXT NOT NULL,
  label TEXT NOT NULL,
  description TEXT,
  default_severity TEXT NOT NULL DEFAULT 'medium',
  breaking_default INTEGER NOT NULL DEFAULT 0,
  pbp_recorded INTEGER NOT NULL DEFAULT 0,
  active INTEGER NOT NULL DEFAULT 1,
  FOREIGN KEY (category_code) REFERENCES event_categories(code)
);

-- Taxonomy seed generated from taxonomy.json
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('officiating', 'Officiating & No-Call Assessments', 'Referee decisions, notable non-calls, missed violations and mechanics issues outside recorded play-by-play.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('player_conduct', 'Player & Coach Conduct', 'Visible protests, altercations, gestures and unsportsmanlike behavior not recorded as a whistle.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('game_operations', 'Game Operations, Delays & Equipment', 'Operational interruptions, clock/scoring errors, equipment and replay delays.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('injury_medical', 'Injury & Medical', 'In-game injuries, medical stoppages and protocol events.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('crowd_environment', 'Crowd, Venue & Environment', 'Fan interference, thrown objects, arena issues and external conditions.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('broadcast_technology', 'Broadcast & Technology', 'Broadcast feed, video board, replay system and technology failures.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('security_safety', 'Security & Safety', 'Fan incidents, security stoppages, evacuations and threats/emergencies.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('league_administrative', 'League & Administrative', 'Rule interpretation disputes, eligibility/roster issues, protocol violations and postgame statements.');
INSERT OR IGNORE INTO event_categories(code, label, description) VALUES ('other', 'Other', 'Catch-all category for uncategorized PBP-external events.');
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.uncalled_foul', 'officiating', 'foul_no_call', 'Uncalled Foul', 'Foul/contact not whistled, including notable non-calls and player protest situations.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.uncalled_violation', 'officiating', 'violation_no_call', 'Uncalled Violation', 'Travel, carry, lane violation, out-of-bounds, inbound or other violation not whistled.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.missed_technical', 'officiating', 'technical_no_call', 'Missed Technical / Flagrant', 'Technical, flagrant, delay-of-game or unsportsmanlike act not assessed.', 'high', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.incorrect_non_call', 'officiating', 'assessment', 'Incorrect Non-Call (INC)', 'Official review says a non-call was incorrect, where the foul/violation subtype is not separately classified.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.correct_non_call', 'officiating', 'assessment', 'Correct Non-Call (CNC)', 'Official review says a notable non-call was correct, where the foul/violation subtype is not separately classified.', 'info', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.official_positioning_issue', 'officiating', 'mechanics', 'Official Positioning / Mechanics Issue', 'Referee positioning, rotation or communication issue not captured as a call.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('officiating.other', 'officiating', 'other', 'Other Officiating Event', 'Other referee-related event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.player_protest', 'player_conduct', 'protest', 'Player Protest', 'Player visibly protests, complains or gestures about a non-call or officiating decision.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.coach_protest', 'player_conduct', 'protest', 'Coach Protest', 'Coach visibly protests or complains about a non-call or officiating decision.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.verbal_altercation', 'player_conduct', 'altercation', 'Verbal Altercation', 'Verbal confrontation or trash talk not whistled.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.physical_altercation', 'player_conduct', 'altercation', 'Physical Altercation', 'Physical confrontation, shove, scuffle or escalation not whistled.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.flopping_embellishment', 'player_conduct', 'unsporting', 'Flopping / Embellishment', 'Simulation or embellishment not penalized.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.taunting_gesture', 'player_conduct', 'unsporting', 'Taunting Gesture', 'Taunt, gesture or unsporting display not penalized.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.unsportsmanlike_not_called', 'player_conduct', 'unsporting', 'Unsportsmanlike Act Not Called', 'Unsportsmanlike act or bench interaction not assessed.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('player_conduct.other', 'player_conduct', 'other', 'Other Conduct Event', 'Other player/coach conduct event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.delay_of_game', 'game_operations', 'delay', 'Delay of Game', 'Delay-of-game action not called or operational delay.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.shot_clock_malfunction', 'game_operations', 'clock_scoring', 'Shot Clock Malfunction', 'Shot clock malfunction or reset issue causing stoppage.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.game_clock_scorer_error', 'game_operations', 'clock_scoring', 'Game Clock / Scorer Error', 'Game clock, scorebook or scorer''s table error.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.equipment_issue', 'game_operations', 'equipment_facility', 'Equipment Issue', 'Rim, net, ball, backboard or equipment problem.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.court_condition', 'game_operations', 'equipment_facility', 'Court Condition Issue', 'Wet floor, court surface or environmental safety issue.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.replay_review_delay', 'game_operations', 'review', 'Replay / Review Delay', 'Extended replay review delay or review process issue outside normal play-by-play.', 'info', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('game_operations.other', 'game_operations', 'other', 'Other Game Operations Event', 'Other game operations issue outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('injury_medical.injury_event', 'injury_medical', 'injury', 'Injury Event', 'In-game injury or physical issue.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('injury_medical.concussion_protocol', 'injury_medical', 'protocol', 'Concussion Protocol', 'Concussion evaluation or return-to-play protocol event.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('injury_medical.blood_rule', 'injury_medical', 'protocol', 'Blood Rule Stoppage', 'Blood-rule cleanup or uniform change stoppage.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('injury_medical.medical_stoppage', 'injury_medical', 'stoppage', 'Medical Stoppage', 'Medical staff or emergency personnel stoppage.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('injury_medical.other', 'injury_medical', 'other', 'Other Injury / Medical Event', 'Other injury or medical event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.fan_interference', 'crowd_environment', 'fan_interference', 'Fan Interference', 'Fan reaches onto court/field, interferes with play or enters restricted area.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.chant_or_distraction', 'crowd_environment', 'fan_interference', 'Chant / Distraction', 'Crowd chant, laser, noise or distraction affecting play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.object_thrown', 'crowd_environment', 'objects', 'Object Thrown on Court', 'Object or projectile thrown onto court/field from stands.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.arena_facility_issue', 'crowd_environment', 'venue', 'Arena Facility Issue', 'Arena facility failure affecting play or safety (lighting, roof, seating, etc.).', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.weather_external', 'crowd_environment', 'external', 'Weather / External Condition', 'Weather, power outage or external condition affecting the event.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('crowd_environment.other', 'crowd_environment', 'other', 'Other Crowd / Environment Event', 'Other crowd or environment event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('broadcast_technology.broadcast_feed_issue', 'broadcast_technology', 'feed', 'Broadcast Feed Issue', 'Broadcast signal, audio or feed interruption.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('broadcast_technology.scoreboard_video_issue', 'broadcast_technology', 'display', 'Scoreboard / Video Board Issue', 'In-arena scoreboard or video board malfunction.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('broadcast_technology.technology_failure', 'broadcast_technology', 'system', 'Technology Failure', 'Replay system, timing system or other arena technology failure.', 'medium', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('broadcast_technology.other', 'broadcast_technology', 'other', 'Other Broadcast / Technology Event', 'Other broadcast or technology event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('security_safety.fan_incident', 'security_safety', 'incident', 'Fan / Security Incident', 'Fan altercation, ejection, trespass or security incident not captured in play-by-play.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('security_safety.security_stoppage', 'security_safety', 'stoppage', 'Security Stoppage', 'Game stopped or delayed due to security concern.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('security_safety.evacuation_lockdown', 'security_safety', 'emergency', 'Evacuation / Lockdown', 'Arena evacuation, lockdown or shelter-in-place event.', 'critical', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('security_safety.threat_or_emergency', 'security_safety', 'emergency', 'Threat / Emergency', 'Bomb threat, fire alarm, security threat or other emergency.', 'critical', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('security_safety.other', 'security_safety', 'other', 'Other Security / Safety Event', 'Other security or safety event outside play-by-play.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('league_administrative.rule_interpretation_dispute', 'league_administrative', 'rules', 'Rule Interpretation Dispute', 'Dispute or confusion over rule application not resolved on court.', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('league_administrative.eligibility_roster_issue', 'league_administrative', 'eligibility', 'Eligibility / Roster Issue', 'Roster, eligibility or lineup card issue.', 'high', 1, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('league_administrative.protocol_violation', 'league_administrative', 'protocol', 'Protocol Violation', 'League protocol violation (bench, replay, reporting, etc.).', 'medium', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('league_administrative.postgame_statement', 'league_administrative', 'statement', 'Postgame Statement / Clarification', 'Official postgame statement, clarification or correction.', 'info', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('league_administrative.other', 'league_administrative', 'other', 'Other League / Administrative Event', 'Other league or administrative event outside play-by-play.', 'low', 0, 0, 1);
INSERT OR IGNORE INTO incident_types(code, category_code, subcategory_code, label, description, default_severity, breaking_default, pbp_recorded, active) VALUES ('other.misc', 'other', 'misc', 'Miscellaneous Event', 'Other PBP-unrecorded event that does not fit a more specific category.', 'low', 0, 0, 1);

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
  espn_event_id TEXT,
  external_ids_json TEXT,
  source_url TEXT,
  notes TEXT,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- Core table: incidents that standard play-by-play does not capture.
CREATE TABLE IF NOT EXISTS unrecorded_events (
  incident_id INTEGER PRIMARY KEY AUTOINCREMENT,
  source_key TEXT UNIQUE,
  fingerprint TEXT,
  game_id TEXT NOT NULL,
  period INTEGER,
  clock TEXT,
  wallclock TEXT,
  occurred_at TEXT,
  team_abbr TEXT,
  primary_player TEXT,
  opponent TEXT,
  players_involved TEXT,
  official TEXT,
  category_code TEXT NOT NULL DEFAULT 'other',
  subcategory_code TEXT NOT NULL DEFAULT 'misc',
  incident_type TEXT NOT NULL,
  call_type TEXT,
  difficulty TEXT,
  whistle_called INTEGER NOT NULL DEFAULT 0,
  ruling TEXT,
  rule_reference TEXT,
  impact TEXT,
  description TEXT NOT NULL,
  summary TEXT,
  severity TEXT NOT NULL DEFAULT 'medium',
  event_status TEXT NOT NULL DEFAULT 'open',
  is_breaking INTEGER NOT NULL DEFAULT 0,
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
  tags_json TEXT,
  raw_json TEXT,
  absorption_count INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL DEFAULT (datetime('now')),
  updated_at TEXT NOT NULL DEFAULT (datetime('now')),
  FOREIGN KEY (game_id) REFERENCES games(game_id) ON DELETE CASCADE,
  FOREIGN KEY (incident_type) REFERENCES incident_types(code),
  FOREIGN KEY (category_code) REFERENCES event_categories(code)
);

CREATE INDEX IF NOT EXISTS idx_unrecorded_game ON unrecorded_events(game_id, period, clock);
CREATE INDEX IF NOT EXISTS idx_unrecorded_type ON unrecorded_events(incident_type);
CREATE INDEX IF NOT EXISTS idx_unrecorded_category ON unrecorded_events(category_code, subcategory_code);
CREATE INDEX IF NOT EXISTS idx_unrecorded_player ON unrecorded_events(primary_player);
CREATE INDEX IF NOT EXISTS idx_unrecorded_verification ON unrecorded_events(verification_status);
CREATE INDEX IF NOT EXISTS idx_unrecorded_severity ON unrecorded_events(severity);
CREATE INDEX IF NOT EXISTS idx_unrecorded_breaking ON unrecorded_events(is_breaking, event_status);
CREATE INDEX IF NOT EXISTS idx_unrecorded_fingerprint ON unrecorded_events(fingerprint);
CREATE INDEX IF NOT EXISTS idx_unrecorded_occurred ON unrecorded_events(occurred_at);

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
  credibility TEXT,
  is_primary INTEGER NOT NULL DEFAULT 0,
  content_hash TEXT,
  retrieved_at TEXT NOT NULL DEFAULT (datetime('now')),
  notes TEXT,
  FOREIGN KEY (incident_id) REFERENCES unrecorded_events(incident_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_evidence_incident ON incident_evidence(incident_id);
CREATE INDEX IF NOT EXISTS idx_evidence_hash ON incident_evidence(content_hash);

-- Incoming payloads accepted/absorbed by the breaking-event ingestion pipeline.
CREATE TABLE IF NOT EXISTS incident_ingestions (
  ingest_id INTEGER PRIMARY KEY AUTOINCREMENT,
  incident_id INTEGER,
  received_at TEXT NOT NULL DEFAULT (datetime('now')),
  event_key TEXT,
  action TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  result_json TEXT,
  error TEXT,
  FOREIGN KEY (incident_id) REFERENCES unrecorded_events(incident_id) ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS idx_ingestions_incident ON incident_ingestions(incident_id);
CREATE INDEX IF NOT EXISTS idx_ingestions_action ON incident_ingestions(action);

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
  called_skipped INTEGER NOT NULL DEFAULT 0,
  unknown_rating INTEGER NOT NULL DEFAULT 0,
  raw_content TEXT,
  notes TEXT,
  UNIQUE (game_id, report_url),
  FOREIGN KEY (game_id) REFERENCES games(game_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_l2m_game ON l2m_reports(game_id);

-- Persisted summaries for breaking-event / scoped digest workflows.
CREATE TABLE IF NOT EXISTS incident_summaries (
  summary_id INTEGER PRIMARY KEY AUTOINCREMENT,
  scope TEXT NOT NULL,
  scope_key TEXT,
  generated_at TEXT NOT NULL DEFAULT (datetime('now')),
  incident_count INTEGER NOT NULL,
  summary_text TEXT NOT NULL,
  summary_json TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_summaries_scope ON incident_summaries(scope, scope_key, generated_at);

DROP VIEW IF EXISTS v_unrecorded_events;
CREATE VIEW v_unrecorded_events AS
SELECT
  e.*,
  t.label AS incident_type_label,
  t.default_severity AS type_default_severity,
  c.label AS category_label,
  g.league,
  g.season,
  g.game_date,
  g.home_team,
  g.home_abbr,
  g.away_team,
  g.away_abbr,
  g.home_score AS game_home_score,
  g.away_score AS game_away_score,
  (SELECT COUNT(*) FROM incident_evidence ev WHERE ev.incident_id = e.incident_id) AS evidence_count,
  (SELECT COUNT(*) FROM incident_ingestions ii WHERE ii.incident_id = e.incident_id) AS ingestion_count
FROM unrecorded_events e
JOIN games g ON g.game_id = e.game_id
LEFT JOIN incident_types t ON t.code = e.incident_type
LEFT JOIN event_categories c ON c.code = e.category_code;

PRAGMA user_version = 3;
