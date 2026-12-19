# PBP Unrecorded Events Database

A SQLite database and tooling focused on NBA events that standard play-by-play
does not capture: notable non-calls (CNC/INC from the NBA Last Two Minute
Report), uncalled fouls/violations, player protests, and manual/video-review
annotations.

## Files

- `schema.sql` — SQLite schema for `unrecorded_events`, `incident_evidence`,
  `l2m_reports`, `games`, `incident_types`, and the `v_unrecorded_events` view.
- `l2m_scraper.py` — fetches the NBA Last Two Minute Report season index and
  per-game JSON (`https://official.nba.com/l2m/json/<gameId>.json`), imports
  non-call rows (`CNC` / `INC`) idempotently, and keeps the full raw JSON in
  `l2m_reports.raw_content`.
- `incident_cli.py` — add/list/show/update PBP-unrecorded incidents and attach
  evidence (video clips, articles, quotes, etc.).

The SQLite file itself (`*.db`) is intentionally ignored by git and can be
recreated by running the schema and scraper.

## Setup

```bash
sqlite3 pbp_incidents.db < schema.sql
python3 l2m_scraper.py sync --season 2026-27
```

## L2M scraper

```bash
# Current season (skips reports already parsed)
python3 l2m_scraper.py sync --season 2026-27

# Force refresh already parsed reports
python3 l2m_scraper.py sync --season 2026-27 --force

# One specific game
python3 l2m_scraper.py sync --game-id 0022600008
```

Only non-call rows (`CNC`, `INC`) go into `unrecorded_events`; called rows
(`CC`, `IC`) are in play-by-play already and are skipped, but retained inside
`l2m_reports.raw_content`.

## Incident annotation CLI

```bash
python3 incident_cli.py types
python3 incident_cli.py add \
  --game-id 0022600008 --type player_protest \
  --period 4 --clock 01:25.8 --team BOS \
  --player "Jayson Tatum" --opponent "Josh Hart" \
  --description "Player protests a no-call" \
  --video-url "https://example.com/clip" --video-start 00:12 --video-end 00:20 \
  --confidence medium
python3 incident_cli.py add-evidence \
  --incident-id 1 --source-type news --url "https://example.com/article" \
  --publisher "Example Sports" --quote "..."
python3 incident_cli.py list --game-id 0022600008
python3 incident_cli.py show --incident-id 1
python3 incident_cli.py update --incident-id 1 \
  --verification-status corroborated --confidence high
python3 incident_cli.py stats
```

Run `python3 incident_cli.py <command> --help` for all fields.
