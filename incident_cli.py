#!/usr/bin/env python3
"""CLI to record PBP-unrecorded incidents (protests, no-calls, video notes).

Examples:
  python3 incident_cli.py types
  python3 incident_cli.py add --game-id 0022600008 --type player_protest \
      --period 4 --clock 01:25.8 --team BOS --player "Jayson Tatum" \
      --description "Player protests no-call on jump shot" \
      --video-url https://example.com/clip --video-start 00:12 --video-end 00:20 \
      --confidence medium --game-date 2026-10-23T19:00:00 \
      --home-team Celtics --home-abbr BOS --away-team Knicks --away-abbr NYK
  python3 incident_cli.py add-evidence --incident-id 1 --source-type news \
      --url https://example.com/article --publisher "Example Sports" --quote "..."
  python3 incident_cli.py list --game-id 0022600008
  python3 incident_cli.py show --incident-id 1
"""

from __future__ import annotations

import argparse
import json
import sqlite3
from pathlib import Path

BASE_DIR = Path(__file__).resolve().parent
DEFAULT_DB = BASE_DIR / "pbp_incidents.db"
SCHEMA_PATH = BASE_DIR / "schema.sql"

VERIFICATION = ("unverified", "corroborated", "official")
CONFIDENCE = ("low", "medium", "high")


def open_db(path: Path) -> sqlite3.Connection:
    path = Path(path)
    if not path.exists():
        raise SystemExit(f"Database not found: {path}")
    conn = sqlite3.connect(path)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA foreign_keys = ON")
    conn.execute("PRAGMA busy_timeout = 5000")
    return conn


def row_to_dict(row: sqlite3.Row | None) -> dict | None:
    return dict(row) if row is not None else None


def cmd_types(args) -> int:
    conn = open_db(args.db)
    for row in conn.execute("SELECT code, label, description FROM incident_types ORDER BY code"):
        print(f"{row['code']:<22} {row['label']:<24} {row['description'] or ''}")
    conn.close()
    return 0


def cmd_add(args) -> int:
    conn = open_db(args.db)
    valid = {
        row["code"]
        for row in conn.execute("SELECT code FROM incident_types")
    }
    if args.incident_type not in valid:
        conn.close()
        raise SystemExit(
            f"Unknown incident type: {args.incident_type}\n"
            f"Valid types: {', '.join(sorted(valid))}"
        )

    # Ensure minimal game context exists (rich data is optional).
    conn.execute(
        """
        INSERT INTO games (
          game_id, league, season, game_date,
          home_team, home_abbr, away_team, away_abbr,
          home_score, away_score, status, venue, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now'))
        ON CONFLICT(game_id) DO UPDATE SET
          league = COALESCE(excluded.league, games.league),
          season = COALESCE(excluded.season, games.season),
          game_date = COALESCE(excluded.game_date, games.game_date),
          home_team = COALESCE(excluded.home_team, games.home_team),
          home_abbr = COALESCE(excluded.home_abbr, games.home_abbr),
          away_team = COALESCE(excluded.away_team, games.away_team),
          away_abbr = COALESCE(excluded.away_abbr, games.away_abbr),
          home_score = COALESCE(excluded.home_score, games.home_score),
          away_score = COALESCE(excluded.away_score, games.away_score),
          status = COALESCE(excluded.status, games.status),
          venue = COALESCE(excluded.venue, games.venue),
          updated_at = datetime('now')
        """,
        (
            args.game_id, args.league, args.season, args.game_date,
            args.home_team, args.home_abbr, args.away_team, args.away_abbr,
            args.home_score, args.away_score, args.game_status, args.venue,
        ),
    )

    cur = conn.execute(
        """
        INSERT INTO unrecorded_events (
          source_key, game_id, period, clock, wallclock, team_abbr,
          primary_player, opponent, players_involved, official,
          incident_type, call_type, difficulty, whistle_called, ruling,
          rule_reference, description, score_away, score_home, possession_team,
          source_type, source_url, source_published_at, confidence,
          verification_status, video_url, video_start, video_end, notes,
          updated_at
        ) VALUES (
          ?, ?, ?, ?, ?, ?,
          ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          datetime('now')
        )
        ON CONFLICT(source_key) DO UPDATE SET
          game_id = excluded.game_id,
          period = excluded.period,
          clock = excluded.clock,
          wallclock = excluded.wallclock,
          team_abbr = excluded.team_abbr,
          primary_player = excluded.primary_player,
          opponent = excluded.opponent,
          players_involved = excluded.players_involved,
          official = excluded.official,
          incident_type = excluded.incident_type,
          call_type = excluded.call_type,
          difficulty = excluded.difficulty,
          whistle_called = excluded.whistle_called,
          ruling = excluded.ruling,
          rule_reference = excluded.rule_reference,
          description = excluded.description,
          score_away = excluded.score_away,
          score_home = excluded.score_home,
          possession_team = excluded.possession_team,
          source_type = excluded.source_type,
          source_url = excluded.source_url,
          source_published_at = excluded.source_published_at,
          confidence = excluded.confidence,
          verification_status = excluded.verification_status,
          video_url = excluded.video_url,
          video_start = excluded.video_start,
          video_end = excluded.video_end,
          notes = excluded.notes,
          updated_at = datetime('now')
        """,
        (
            args.source_key, args.game_id, args.period, args.clock, args.wallclock,
            args.team, args.player, args.opponent, args.players_involved, args.official,
            args.incident_type, args.call_type, args.difficulty,
            int(args.whistle_called), args.ruling, args.rule_reference,
            args.description, args.score_away, args.score_home, args.possession_team,
            args.source_type, args.source_url, args.source_published_at,
            args.confidence, args.verification_status,
            args.video_url, args.video_start, args.video_end, args.notes,
        ),
    )
    if args.source_key:
        row = conn.execute(
            "SELECT incident_id FROM unrecorded_events WHERE source_key = ?",
            (args.source_key,),
        ).fetchone()
        incident_id = row["incident_id"]
    else:
        incident_id = cur.lastrowid
    conn.commit()
    print(f"Saved incident_id={incident_id}")
    conn.close()
    return 0


def cmd_add_evidence(args) -> int:
    conn = open_db(args.db)
    exists = conn.execute(
        "SELECT 1 FROM unrecorded_events WHERE incident_id = ?", (args.incident_id,)
    ).fetchone()
    if not exists:
        conn.close()
        raise SystemExit(f"Incident not found: {args.incident_id}")
    cur = conn.execute(
        """
        INSERT INTO incident_evidence (
          incident_id, source_type, url, title, publisher, author,
          published_at, quote, video_url, video_start, video_end, notes
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            args.incident_id, args.source_type, args.url, args.title,
            args.publisher, args.author, args.published_at, args.quote,
            args.video_url, args.video_start, args.video_end, args.notes,
        ),
    )
    conn.commit()
    print(f"Saved evidence_id={cur.lastrowid} for incident_id={args.incident_id}")
    conn.close()
    return 0


def cmd_list(args) -> int:
    conn = open_db(args.db)
    clauses = []
    params: list = []
    if args.game_id:
        clauses.append("e.game_id = ?")
        params.append(args.game_id)
    if args.type:
        clauses.append("e.incident_type = ?")
        params.append(args.type)
    if args.verification:
        clauses.append("e.verification_status = ?")
        params.append(args.verification)
    if args.player:
        clauses.append("e.primary_player LIKE ?")
        params.append(f"%{args.player}%")
    where = ("WHERE " + " AND ".join(clauses)) if clauses else ""
    params.append(args.limit)
    sql = f"""
        SELECT e.*, g.league, g.season, g.home_team, g.away_team,
               (SELECT COUNT(*) FROM incident_evidence ev
                WHERE ev.incident_id = e.incident_id) AS evidence_count
        FROM unrecorded_events e
        JOIN games g ON g.game_id = e.game_id
        {where}
        ORDER BY e.game_id DESC, e.period DESC, e.clock DESC, e.incident_id DESC
        LIMIT ?
    """
    rows = conn.execute(sql, params).fetchall()
    if args.json:
        print(json.dumps([dict(r) for r in rows], ensure_ascii=False, indent=2))
    else:
        if not rows:
            print("No incidents found.")
        for r in rows:
            when = f"Q{r['period']} {r['clock']}" if r["period"] is not None else (r["clock"] or "?")
            print(
                f"#{r['incident_id']} [{r['game_id']}] {when} | "
                f"{r['team_abbr'] or '-'} | {r['incident_type']} | "
                f"ruling={r['ruling'] or '-'} | {r['verification_status']} | "
                f"evidence={r['evidence_count']}"
            )
            print(f"   player={r['primary_player'] or '-'} | {r['description']}")
    conn.close()
    return 0


def cmd_show(args) -> int:
    conn = open_db(args.db)
    incident = conn.execute(
        """
        SELECT e.*, g.league, g.season, g.game_date, g.home_team, g.home_abbr,
               g.away_team, g.away_abbr, g.home_score AS game_home_score,
               g.away_score AS game_away_score, g.status AS game_status
        FROM unrecorded_events e
        JOIN games g ON g.game_id = e.game_id
        WHERE e.incident_id = ?
        """,
        (args.incident_id,),
    ).fetchone()
    if not incident:
        conn.close()
        raise SystemExit(f"Incident not found: {args.incident_id}")
    evidence = conn.execute(
        "SELECT * FROM incident_evidence WHERE incident_id = ? ORDER BY evidence_id",
        (args.incident_id,),
    ).fetchall()
    if args.json:
        print(json.dumps({
            "incident": dict(incident),
            "evidence": [dict(e) for e in evidence],
        }, ensure_ascii=False, indent=2))
    else:
        for key in incident.keys():
            if key in ("raw_json",):
                continue
            print(f"{key}: {incident[key]}")
        print(f"evidence ({len(evidence)}):")
        for e in evidence:
            print("  -", json.dumps(dict(e), ensure_ascii=False))
    conn.close()
    return 0


def cmd_update(args) -> int:
    updates = []
    params: list = []
    for field, value in (
        ("verification_status", args.verification_status),
        ("confidence", args.confidence),
        ("ruling", args.ruling),
        ("notes", args.notes),
        ("description", args.description),
        ("incident_type", args.incident_type),
    ):
        if value is not None:
            updates.append(f"{field} = ?")
            params.append(value)
    if not updates:
        raise SystemExit("Nothing to update; provide at least one field flag")
    if args.incident_type is not None:
        conn = open_db(args.db)
        valid = {r["code"] for r in conn.execute("SELECT code FROM incident_types")}
        if args.incident_type not in valid:
            conn.close()
            raise SystemExit(f"Unknown incident type: {args.incident_type}")
    else:
        conn = open_db(args.db)
    updates.append("updated_at = datetime('now')")
    params.append(args.incident_id)
    cur = conn.execute(
        f"UPDATE unrecorded_events SET {', '.join(updates)} WHERE incident_id = ?",
        params,
    )
    conn.commit()
    if cur.rowcount == 0:
        conn.close()
        raise SystemExit(f"Incident not found: {args.incident_id}")
    print(f"Updated incident_id={args.incident_id}")
    conn.close()
    return 0


def cmd_stats(args) -> int:
    conn = open_db(args.db)
    print("Incidents by type:")
    for row in conn.execute(
        "SELECT incident_type, COUNT(*) AS n FROM unrecorded_events "
        "GROUP BY incident_type ORDER BY n DESC"
    ):
        print(f"  {row['incident_type']:<22} {row['n']}")
    print("Incidents by verification:")
    for row in conn.execute(
        "SELECT verification_status, COUNT(*) AS n FROM unrecorded_events "
        "GROUP BY verification_status ORDER BY n DESC"
    ):
        print(f"  {row['verification_status']:<22} {row['n']}")
    total = conn.execute("SELECT COUNT(*) FROM unrecorded_events").fetchone()[0]
    games = conn.execute("SELECT COUNT(*) FROM games").fetchone()[0]
    reports = conn.execute("SELECT COUNT(*) FROM l2m_reports").fetchone()[0]
    print(f"Total incidents={total} games={games} l2m_reports={reports}")
    conn.close()
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Record and inspect PBP-unrecorded incidents",
    )
    parser.add_argument("--db", type=Path, default=DEFAULT_DB, help="SQLite database path")
    sub = parser.add_subparsers(dest="command", required=True)

    sub.add_parser("types", help="List incident types").set_defaults(func=cmd_types)

    p_add = sub.add_parser("add", help="Add a PBP-unrecorded incident")
    p_add.add_argument("--game-id", required=True)
    p_add.add_argument("--type", dest="incident_type", required=True)
    p_add.add_argument("--description", required=True)
    p_add.add_argument("--period", type=int)
    p_add.add_argument("--clock")
    p_add.add_argument("--wallclock")
    p_add.add_argument("--team")
    p_add.add_argument("--player", help="Primary player involved")
    p_add.add_argument("--opponent")
    p_add.add_argument("--players-involved")
    p_add.add_argument("--official")
    p_add.add_argument("--call-type")
    p_add.add_argument("--difficulty")
    p_add.add_argument("--whistle-called", action="store_true")
    p_add.add_argument("--ruling")
    p_add.add_argument("--rule-reference")
    p_add.add_argument("--score-away", type=int)
    p_add.add_argument("--score-home", type=int)
    p_add.add_argument("--possession-team")
    p_add.add_argument("--source-type", default="manual")
    p_add.add_argument("--source-url")
    p_add.add_argument("--source-published-at")
    p_add.add_argument("--confidence", choices=CONFIDENCE)
    p_add.add_argument("--verification-status", choices=VERIFICATION, default="unverified")
    p_add.add_argument("--video-url")
    p_add.add_argument("--video-start")
    p_add.add_argument("--video-end")
    p_add.add_argument("--notes")
    p_add.add_argument("--source-key", help="Optional unique key for idempotent imports")
    p_add.add_argument("--league", default="NBA")
    p_add.add_argument("--season")
    p_add.add_argument("--game-date")
    p_add.add_argument("--home-team")
    p_add.add_argument("--home-abbr")
    p_add.add_argument("--away-team")
    p_add.add_argument("--away-abbr")
    p_add.add_argument("--home-score", type=int)
    p_add.add_argument("--away-score", type=int)
    p_add.add_argument("--game-status")
    p_add.add_argument("--venue")
    p_add.set_defaults(func=cmd_add)

    p_ev = sub.add_parser("add-evidence", help="Attach a source/video/quote to an incident")
    p_ev.add_argument("--incident-id", type=int, required=True)
    p_ev.add_argument("--source-type", default="manual")
    p_ev.add_argument("--url")
    p_ev.add_argument("--title")
    p_ev.add_argument("--publisher")
    p_ev.add_argument("--author")
    p_ev.add_argument("--published-at")
    p_ev.add_argument("--quote")
    p_ev.add_argument("--video-url")
    p_ev.add_argument("--video-start")
    p_ev.add_argument("--video-end")
    p_ev.add_argument("--notes")
    p_ev.set_defaults(func=cmd_add_evidence)

    p_list = sub.add_parser("list", help="List incidents")
    p_list.add_argument("--game-id")
    p_list.add_argument("--type", dest="type")
    p_list.add_argument("--verification", choices=VERIFICATION)
    p_list.add_argument("--player")
    p_list.add_argument("--limit", type=int, default=20)
    p_list.add_argument("--json", action="store_true")
    p_list.set_defaults(func=cmd_list)

    p_show = sub.add_parser("show", help="Show an incident and its evidence")
    p_show.add_argument("--incident-id", type=int, required=True)
    p_show.add_argument("--json", action="store_true")
    p_show.set_defaults(func=cmd_show)

    p_update = sub.add_parser("update", help="Update incident status/notes")
    p_update.add_argument("--incident-id", type=int, required=True)
    p_update.add_argument("--verification-status", choices=VERIFICATION)
    p_update.add_argument("--confidence", choices=CONFIDENCE)
    p_update.add_argument("--ruling")
    p_update.add_argument("--notes")
    p_update.add_argument("--description")
    p_update.add_argument("--incident-type")
    p_update.set_defaults(func=cmd_update)

    sub.add_parser("stats", help="Show incident counts").set_defaults(func=cmd_stats)

    return parser


def main() -> int:
    parser = build_parser()
    args = parser.parse_args()
    return args.func(args)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        raise SystemExit(130)
