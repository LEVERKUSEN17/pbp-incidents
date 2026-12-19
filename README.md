# PBP Unrecorded Events Database

A SQLite database and dual-language toolkit (Python + Go) focused on NBA events
that standard play-by-play does **not** capture: no-calls, player/coach
protests, injuries, crowd/security incidents, game operations, broadcast
failures, and **breaking-event intake/absorption/summarization**.

The goal is not to duplicate searchable box scores or play-by-play. It is a
curated, auditable record of PBP-external events with precise classification,
evidence provenance, breaking-event updates, and scoped digests.

## Repository layout

```text
schema.sql                      SQLite schema v3 (shared by Python & Go)
taxonomy.json                   Source of truth: categories / subcategories / types / enums / aliases
schemas/breaking_event.schema.json  JSON Schema contract for breaking-event payloads
examples/breaking_events.json   Example batch demonstrating precise classification + absorption
pbp_incidents/                  Python package (ingest, taxonomy, DB, L2M, summary, CLI)
pbpctl.py                       Python CLI entrypoint
incident_cli.py                 Backward-compatible wrapper -> pbp_incidents.cli
l2m_scraper.py                  Backward-compatible wrapper -> pbp_incidents.l2m
assets.go                       Go embed of schema.sql / taxonomy.json / JSON schema
cmd/pbpctl/                     Go CLI entrypoint (same DB + JSON contract)
internal/                       Go packages: taxonomy, store, ingest, summarize, l2m, model, sqlutil
tests/                          Python unittest suite
go.mod / go.sum                 Go module (pure-Go modernc.org/sqlite driver)
```

## Taxonomy (precise event classification)

`taxonomy.json` defines **9 categories / 48 canonical types**, all
`pbp_recorded: false`. `classification` in JSON always carries `category`,
`subcategory`, `type` and `pbp_recorded: false`. The type codes are canonical;
legacy v2 codes (`player_protest`, `uncalled_foul`, ...) are accepted as
aliases.

| Category | Subcategories | Example types |
|---|---|---|
| `officiating` | `foul_no_call`, `violation_no_call`, `technical_no_call`, `assessment`, `mechanics`, `other` | `officiating.uncalled_foul`, `officiating.uncalled_violation`, `officiating.missed_technical`, `officiating.incorrect_non_call`, `officiating.correct_non_call` |
| `player_conduct` | `protest`, `altercation`, `unsporting`, `other` | `player_conduct.player_protest`, `player_conduct.coach_protest`, `player_conduct.physical_altercation`, `player_conduct.flopping_embellishment` |
| `game_operations` | `delay`, `clock_scoring`, `equipment_facility`, `review`, `other` | `game_operations.delay_of_game`, `game_operations.shot_clock_malfunction`, `game_operations.court_condition` |
| `injury_medical` | `injury`, `protocol`, `stoppage`, `other` | `injury_medical.injury_event`, `injury_medical.concussion_protocol`, `injury_medical.medical_stoppage` |
| `crowd_environment` | `fan_interference`, `objects`, `venue`, `external`, `other` | `crowd_environment.fan_interference`, `crowd_environment.object_thrown`, `crowd_environment.arena_facility_issue` |
| `broadcast_technology` | `feed`, `display`, `system`, `other` | `broadcast_technology.broadcast_feed_issue`, `broadcast_technology.technology_failure` |
| `security_safety` | `incident`, `stoppage`, `emergency`, `other` | `security_safety.fan_incident`, `security_safety.security_stoppage`, `security_safety.evacuation_lockdown` |
| `league_administrative` | `rules`, `eligibility`, `protocol`, `statement`, `other` | `league_administrative.rule_interpretation_dispute`, `league_administrative.eligibility_roster_issue` |
| `other` | `misc` | `other.misc` |

Inspect the live taxonomy:

```bash
python3 pbpctl.py types
python3 pbpctl.py types --json
```

## Breaking-event JSON contract

See `schemas/breaking_event.schema.json` for the full JSON Schema and
`examples/breaking_events.json` for a runnable batch. Parameters are grouped
explicitly:

| Group | Purpose | Key fields |
|---|---|---|
| Identity | Game + idempotency | `game_id`, `game` (`league`, `season`, `game_date`, teams, scores, `espn_event_id`), `event_key`, `source_key` |
| Occurrence | When | `occurred.period`, `occurred.clock`, `occurred.wallclock`, `occurred.occurred_at`, `occurred.possession_team` |
| Participants | Who | `team_abbr`, `players.primary`, `players.opponent`, `players.involved`, `official` |
| Classification | Exact category | `classification.category`, `classification.subcategory`, `classification.type`, `classification.pbp_recorded: false` |
| Assessment | Judgment/severity | `assessment.whistle_called`, `assessment.ruling` (`CC/IC/CNC/INC`), `assessment.rule_reference`, `assessment.severity`, `assessment.impact`, `assessment.call_type`, `assessment.difficulty` |
| Source | Primary provenance | `source.source_type`, `source.url`, `source.published_at`, `source.confidence`, `source.verification_status`, `source.video_url` |
| Evidence | Additional corroboration | `evidence[]` with `source_type`, `url`, `title`, `publisher`, `quote`, `video_url`, `video_start`, `video_end`, `credibility`, `is_primary` |
| Context | Score/possession | `context.score_away`, `context.score_home`, `context.possession_team` |
| Status | Breaking workflow | `is_breaking`, `event_status` (`open/monitoring/resolved/dismissed`), `summary`, `notes`, `tags` |

Validation enforces:
- `type` must exist in `taxonomy.json`; `category`/`subcategory` must match exactly.
- Only PBP-unrecorded events are accepted (`pbp_recorded` must be `false`).
- enums for severity (`info/low/medium/high/critical`), verification
  (`unverified/corroborated/official/rejected`), confidence (`low/medium/high`),
  status, and source type.

## Breaking-event intake, absorption and summaries

`ingest` accepts a single event, an array, or `{"events": [...]}`:

```bash
python3 pbpctl.py --db pbp_incidents.db ingest --file examples/breaking_events.json
python3 pbpctl.py --db pbp_incidents.db ingest --file events.json --format text
```

Absorption rules:
1. Match existing incident by `source_key`/`event_key`, then by deterministic
   `fingerprint` (`game_id|period|clock|type|primary_player`, with description
   fallback when time is missing).
2. New record -> `created`, `absorption_count = 1`.
3. Matching record -> merge non-empty facts, keep the earliest primary source,
   append new evidence only (deduplicated by `content_hash`), union tags, raise
   severity/confidence/verification to the strongest observed value, promote
   `unverified -> corroborated` when new evidence is added, respect explicit
   `event_status` updates, increment `absorption_count`, and log the raw
   payload in `incident_ingestions`.
4. Exact repeats (`event_key` + same payload) -> `duplicate`, no state
   regression.
5. Invalid payloads -> `rejected` with error logged in `incident_ingestions`.
6. Every batch returns a `digest` (`totals`, `by_category`, `by_type`,
   `by_severity`, `text`) summarizing what was accepted/absorbed/duplicated/
   rejected and highlighting breaking incidents.

Scoped summaries:

```bash
# JSON summary + persisted copy (incident_summaries)
python3 pbpctl.py --db pbp_incidents.db summarize --game-id 0022600368 --persist

# Markdown digest for breaking events by date/category
python3 pbpctl.py --db pbp_incidents.db summarize \
  --breaking-only --date-from 2026-12-01 --format markdown
```

Summary output includes totals, category/type/severity/status/verification
breakdowns, top players, breaking incidents, and affected games.

## Database schema v3

Tables: `meta`, `event_categories`, `incident_types`, `games`,
`unrecorded_events` (core, with classification, severity, status, breaking
flag, summary, tags, fingerprint, absorption_count), `incident_evidence`
(credibility/primary/content_hash), `incident_ingestions` (audit of every
incoming payload and action), `l2m_reports` (raw report JSON + called/skipped
counts), `incident_summaries`, and view `v_unrecorded_events`.

### Upgrading a v2 database

Python automatically migrates v2 -> v3 on open: adds new columns/tables,
remaps legacy incident types into the dotted taxonomy, backfills primary
evidence rows, and preserves all existing incidents. Back up first if needed:

```bash
cp pbp_incidents.db pbp_incidents.db.bak
python3 pbpctl.py --db pbp_incidents.db init
```

The Go CLI expects schema v3; run the Python `init` once to migrate a legacy
database, then both CLIs can share the same file.

## NBA Last Two Minute Report (L2M) scraper

Source: `https://official.nba.com/<season>-nba-officiating-last-two-minute-reports`
and per-game JSON `https://official.nba.com/l2m/json/<gameId>.json`.

- Only non-call rows (`CNC` correct non-call, `INC` incorrect non-call) are
  imported; called rows (`CC`/`IC`) are skipped but preserved in
  `l2m_reports.raw_content`.
- L2M call types map into `officiating.*` canonical types, with `ruling`
  storing `CNC/INC` and `severity` storing `info` (CNC) / `medium` (INC).
- `l2m_reports` tracks `called_skipped` and `unknown_rating` separately.

```bash
python3 pbpctl.py --db pbp_incidents.db l2m sync --season 2026-27
python3 pbpctl.py --db pbp_incidents.db l2m sync --game-id 0022600008 --force
# legacy wrapper
python3 l2m_scraper.py --db pbp_incidents.db sync --season 2026-27
```

## Python CLI

```bash
python3 pbpctl.py --db pbp_incidents.db init
python3 pbpctl.py --db pbp_incidents.db list [--game-id ID] [--category C] [--type T] [--breaking-only] [--json]
python3 pbpctl.py --db pbp_incidents.db search --query "protest"
python3 pbpctl.py --db pbp_incidents.db show --incident-id 1 [--json]
python3 pbpctl.py --db pbp_incidents.db export --format csv --output incidents.csv
python3 pbpctl.py --db pbp_incidents.db stats [--json]
python3 pbpctl.py --db pbp_incidents.db summarize --game-id ID --format markdown
python3 pbpctl.py --db pbp_incidents.db add --game-id G1 --type player_protest --description "..."
python3 pbpctl.py --db pbp_incidents.db add-evidence --incident-id 1 --source-type news --url ...
python3 pbpctl.py --db pbp_incidents.db update --incident-id 1 --event-status resolved
```

`incident_cli.py` is a backward-compatible wrapper with the same commands.

## Go CLI

Pure-Go build (no cgo) using `modernc.org/sqlite`; schema, taxonomy and JSON
Schema are embedded via `assets.go`, so the binary is self-contained.

```bash
go build -o bin/pbpctl ./cmd/pbpctl

./bin/pbpctl --db pbp_incidents.db init
./bin/pbpctl --db pbp_incidents.db ingest --file examples/breaking_events.json
./bin/pbpctl --db pbp_incidents.db summarize --game-id EXAMPLE-20261219-BOS --format markdown
./bin/pbpctl --db pbp_incidents.db list --breaking-only
./bin/pbpctl --db pbp_incidents.db search --query protest
./bin/pbpctl --db pbp_incidents.db show --incident-id 1 --json
./bin/pbpctl --db pbp_incidents.db export --format csv --output incidents.csv
./bin/pbpctl --db pbp_incidents.db stats
./bin/pbpctl --db pbp_incidents.db add --game-id G1 --type player_conduct.player_protest --description "..."
./bin/pbpctl --db pbp_incidents.db add-evidence --incident-id 1 --source-type news --url ...
./bin/pbpctl --db pbp_incidents.db update --incident-id 1 --event-status monitoring
./bin/pbpctl --db pbp_incidents.db l2m sync --season 2026-27
```

Both implementations use the same SQLite file, taxonomy, classification
validation, breaking-event JSON contract, absorption semantics and summary
outputs; they are cross-compatible.

## Tests

```bash
python3 -m unittest discover -s tests -v
go test ./...
go vet ./...
```

CI runs both suites on push/PR via `.github/workflows/ci.yml`.
