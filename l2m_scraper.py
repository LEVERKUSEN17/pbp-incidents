#!/usr/bin/env python3
"""Fetch NBA Last Two Minute Reports (L2M) and import non-call events.

Only non-call rows (CNC = Correct Non-Call, INC = Incorrect Non-Call) are
imported into unrecorded_events. Called events (CC/IC) are already in
play-by-play and are skipped, but the full official JSON is kept in
l2m_reports.raw_content for audit/reprocessing.

Source:
  Season index: https://official.nba.com/<season>-nba-officiating-last-two-minute-reports
  Report page:  https://official.nba.com/l2m/L2MReport.html?gameId=<gameId>
  Report JSON:  https://official.nba.com/l2m/json/<gameId>.json
"""

from __future__ import annotations

import argparse
import html
import json
import re
import sqlite3
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

BASE_DIR = Path(__file__).resolve().parent
DEFAULT_DB = BASE_DIR / "pbp_incidents.db"
SCHEMA_PATH = BASE_DIR / "schema.sql"

INDEX_URL = "https://official.nba.com/{season}-nba-officiating-last-two-minute-reports"
REPORT_URL = "https://official.nba.com/l2m/L2MReport.html?gameId={game_id}"
REPORT_JSON_URL = "https://official.nba.com/l2m/json/{game_id}.json"
VIDEO_URL = "https://official.nba.com/last-two-minute-report/?gameNo={game_id}&eventNum={event_num}"
USER_AGENT = (
    "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/131.0 Safari/537.36"
)


def log(message: str) -> None:
    print(f"[l2m] {message}", flush=True)


def http_get_text(url: str, timeout: int = 30) -> str:
    request = urllib.request.Request(
        url,
        headers={"User-Agent": USER_AGENT, "Accept": "text/html,application/json,*/*"},
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return response.read().decode("utf-8-sig", "replace")
    except urllib.error.HTTPError as exc:
        raise RuntimeError(f"HTTP {exc.code} for {url}") from exc
    except urllib.error.URLError as exc:
        raise RuntimeError(f"Network error for {url}: {exc}") from exc


def strip_tags(fragment: str) -> str:
    return re.sub(r"\s+", " ", re.sub(r"<[^>]+>", "", fragment)).strip()


def parse_index(page_html: str) -> list[dict]:
    """Parse season index HTML into [{game_id, report_url, index_date, matchup}]."""
    reports: list[dict] = []
    seen: set[str] = set()
    for p_match in re.finditer(r"<p[^>]*>(.*?)</p>", page_html, re.S | re.I):
        block = p_match.group(1)
        date_match = re.search(r"<strong[^>]*>(.*?)</strong>", block, re.S | re.I)
        index_date = None
        if date_match:
            index_date = html.unescape(strip_tags(date_match.group(1))).strip().rstrip(":").strip()
        for match in re.finditer(
            r"<a[^>]+href=[\"']([^\"']*L2MReport\.html\?gameId=(\d+))[\"'][^>]*>(.*?)</a>",
            block,
            re.S | re.I,
        ):
            href, game_id, label = match.group(1), match.group(2), match.group(3)
            report_url = html.unescape(href)
            if report_url.startswith("/"):
                report_url = "https://official.nba.com" + report_url
            if game_id in seen:
                continue
            seen.add(game_id)
            reports.append(
                {
                    "game_id": game_id,
                    "report_url": report_url,
                    "index_date": index_date,
                    "matchup": html.unescape(strip_tags(label)),
                }
            )
    if not reports:
        # Fallback: collect links even if the page structure changes.
        for match in re.finditer(
            r"href=[\"']([^\"']*L2MReport\.html\?gameId=(\d+))[\"']",
            page_html,
            re.I,
        ):
            game_id = match.group(2)
            if game_id in seen:
                continue
            seen.add(game_id)
            report_url = html.unescape(match.group(1))
            if report_url.startswith("/"):
                report_url = "https://official.nba.com" + report_url
            reports.append(
                {"game_id": game_id, "report_url": report_url, "index_date": None, "matchup": None}
            )
    return reports


def parse_period(period_name: str | None) -> int | None:
    if not period_name:
        return None
    value = period_name.strip().upper()
    match = re.match(r"^Q(\d+)$", value)
    if match:
        return int(match.group(1))
    match = re.match(r"^OT(\d*)$", value)
    if match:
        overtime = int(match.group(1) or "1")
        return 4 + overtime
    match = re.search(r"(\d+)$", value)
    if match:
        return int(match.group(1))
    return None


def infer_team_abbr(comment: str | None, player: str | None, valid_abbrs: set[str]) -> str | None:
    if not comment or not player or not valid_abbrs:
        return None
    text = html.unescape(comment)
    tokens = [player.strip()]
    if " " in player.strip():
        tokens.append(player.strip().split()[-1])
    for token in tokens:
        pattern = re.escape(token) + r"(?:'s)?\s*\(([A-Za-z0-9]{2,4})\)"
        for match in re.finditer(pattern, text):
            abbr = match.group(1).upper()
            if abbr in valid_abbrs:
                return abbr
    return None


def incident_type_for_l2m(rating: str, call_type: str) -> str:
    if rating == "INC":
        return "incorrect_non_call"
    lowered = call_type.lower()
    if "foul" in lowered:
        return "uncalled_foul"
    if any(word in lowered for word in ("violation", "out-of-bounds", "stoppage", "travel", "carry", "lane")):
        return "uncalled_violation"
    return "other"


def open_db(path: Path) -> sqlite3.Connection:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(path)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA foreign_keys = ON")
    conn.execute("PRAGMA busy_timeout = 5000")
    conn.executescript(SCHEMA_PATH.read_text())
    conn.commit()
    return conn


def ensure_minimal_game(
    conn: sqlite3.Connection,
    game_id: str,
    season: str | None,
    report_url: str,
) -> None:
    conn.execute(
        "INSERT OR IGNORE INTO games(game_id, league, season, status, source_url) "
        "VALUES (?, 'NBA', ?, 'final', ?)",
        (game_id, season, report_url),
    )


def upsert_game_from_payload(
    conn: sqlite3.Connection,
    payload: dict,
    game_id: str,
    season: str | None,
    report_url: str,
) -> dict:
    game_info = payload.get("game")
    if isinstance(game_info, list):
        game_info = game_info[0] if game_info else {}
    game_info = game_info or {}
    home_abbr = game_info.get("Home_team_abbr")
    away_abbr = game_info.get("Away_team_abbr")
    conn.execute(
        """
        INSERT INTO games (
          game_id, league, season, game_date, home_team, home_abbr,
          away_team, away_abbr, home_score, away_score, status, source_url, updated_at
        ) VALUES (?, 'NBA', ?, ?, ?, ?, ?, ?, ?, ?, 'final', ?, datetime('now'))
        ON CONFLICT(game_id) DO UPDATE SET
          league = 'NBA',
          season = COALESCE(excluded.season, games.season),
          game_date = COALESCE(excluded.game_date, games.game_date),
          home_team = COALESCE(excluded.home_team, games.home_team),
          home_abbr = COALESCE(excluded.home_abbr, games.home_abbr),
          away_team = COALESCE(excluded.away_team, games.away_team),
          away_abbr = COALESCE(excluded.away_abbr, games.away_abbr),
          home_score = COALESCE(excluded.home_score, games.home_score),
          away_score = COALESCE(excluded.away_score, games.away_score),
          status = 'final',
          source_url = excluded.source_url,
          updated_at = datetime('now')
        """,
        (
            str(game_info.get("GameId") or game_id),
            season,
            game_info.get("GameDate"),
            game_info.get("Home_team"),
            home_abbr,
            game_info.get("Away_team"),
            away_abbr,
            game_info.get("HomeTeamScore"),
            game_info.get("VisitorTeamScore"),
            report_url,
        ),
    )
    return game_info


def import_report(
    conn: sqlite3.Connection,
    game_id: str,
    report_url: str,
    payload: dict,
    raw_text: str,
    *,
    season: str | None,
    index_date: str | None,
    matchup: str | None,
) -> tuple[int, int, int]:
    game_info = upsert_game_from_payload(conn, payload, game_id, season, report_url)
    home_abbr = (game_info.get("Home_team_abbr") or "").upper() or None
    away_abbr = (game_info.get("Away_team_abbr") or "").upper() or None
    valid_abbrs = {a for a in (home_abbr, away_abbr) if a}
    home_id = game_info.get("HomeTeamId")
    away_id = game_info.get("AwayTeamId")

    rows = payload.get("l2m") or []
    imported = 0
    skipped_calls = 0
    skipped_unknown = 0

    for row in rows:
        rating = str(row.get("CallRatingName") or "").strip().upper()
        if rating not in {"CNC", "INC"}:
            if rating in {"CC", "IC"}:
                skipped_calls += 1
            else:
                skipped_unknown += 1
            continue

        call_type = str(row.get("CallType") or "").strip()
        incident_type = incident_type_for_l2m(rating, call_type)
        comment_raw = row.get("Comment") or ""
        description = html.unescape(str(comment_raw)).strip() or call_type or "L2M non-call"
        cp = row.get("CP")
        dp = row.get("DP")
        team_abbr = infer_team_abbr(str(comment_raw), str(cp) if cp else None, valid_abbrs)

        possession_team = None
        pos_team_id = row.get("posTeamId")
        try:
            if pos_team_id is not None and home_id is not None and int(pos_team_id) == int(home_id):
                possession_team = home_abbr
            elif pos_team_id is not None and away_id is not None and int(pos_team_id) == int(away_id):
                possession_team = away_abbr
        except (TypeError, ValueError):
            pass

        video_link = row.get("VideolLink")
        video_url = None
        if video_link not in (None, ""):
            video_url = VIDEO_URL.format(game_id=game_id, event_num=video_link)

        source_key = "l2m:" + ":".join(
            str(part)
            for part in (
                game_id,
                row.get("posId"),
                row.get("PCTime"),
                call_type,
                rating,
                cp,
                dp,
                video_link,
            )
        )
        players_involved = json.dumps(
            {"called_player": cp, "opponent": dp}, ensure_ascii=False
        )

        conn.execute(
            """
            INSERT INTO unrecorded_events (
              source_key, game_id, period, clock, team_abbr, primary_player,
              opponent, players_involved, incident_type, call_type, difficulty,
              whistle_called, ruling, rule_reference, description, possession_team,
              source_type, source_url, confidence, verification_status,
              video_url, raw_json, updated_at
            ) VALUES (
              ?, ?, ?, ?, ?, ?,
              ?, ?, ?, ?, ?,
              0, ?, ?, ?, ?,
              'l2m_report', ?, 'high', 'official',
              ?, ?, datetime('now')
            )
            ON CONFLICT(source_key) DO UPDATE SET
              game_id = excluded.game_id,
              period = excluded.period,
              clock = excluded.clock,
              team_abbr = excluded.team_abbr,
              primary_player = excluded.primary_player,
              opponent = excluded.opponent,
              players_involved = excluded.players_involved,
              incident_type = excluded.incident_type,
              call_type = excluded.call_type,
              difficulty = excluded.difficulty,
              whistle_called = 0,
              ruling = excluded.ruling,
              rule_reference = excluded.rule_reference,
              description = excluded.description,
              possession_team = excluded.possession_team,
              source_type = 'l2m_report',
              source_url = excluded.source_url,
              confidence = 'high',
              verification_status = 'official',
              video_url = excluded.video_url,
              raw_json = excluded.raw_json,
              updated_at = datetime('now')
            """,
            (
                source_key,
                game_id,
                parse_period(row.get("PeriodName")),
                row.get("PCTime"),
                team_abbr,
                cp,
                dp,
                players_involved,
                incident_type,
                call_type,
                row.get("Difficulty"),
                rating,
                row.get("Qualifier"),
                description,
                possession_team,
                report_url,
                video_url,
                json.dumps(row, ensure_ascii=False),
            ),
        )
        imported += 1

    notes_parts = [f"rows={len(rows)}", f"non_calls_imported={imported}", f"called_skipped={skipped_calls}"]
    if skipped_unknown:
        notes_parts.append(f"unknown_rating={skipped_unknown}")
    if index_date:
        notes_parts.append(f"index_date={index_date}")
    if matchup:
        notes_parts.append(f"matchup={matchup}")

    conn.execute(
        """
        INSERT INTO l2m_reports (
          game_id, season, report_url, fetched_at, parse_status,
          incident_count, raw_content, notes
        ) VALUES (?, ?, ?, datetime('now'), 'parsed', ?, ?, ?)
        ON CONFLICT(game_id, report_url) DO UPDATE SET
          season = excluded.season,
          fetched_at = datetime('now'),
          parse_status = 'parsed',
          incident_count = excluded.incident_count,
          raw_content = excluded.raw_content,
          notes = excluded.notes
        """,
        (game_id, season, report_url, imported, raw_text, "; ".join(notes_parts)),
    )
    return len(rows), imported, skipped_calls


def record_failure(
    conn: sqlite3.Connection,
    game_id: str,
    report_url: str,
    season: str | None,
    error: str,
) -> None:
    ensure_minimal_game(conn, game_id, season, report_url)
    conn.execute(
        """
        INSERT INTO l2m_reports (
          game_id, season, report_url, fetched_at, parse_status, incident_count, notes
        ) VALUES (?, ?, ?, datetime('now'), 'failed', 0, ?)
        ON CONFLICT(game_id, report_url) DO UPDATE SET
          fetched_at = datetime('now'),
          parse_status = 'failed',
          notes = excluded.notes
        """,
        (game_id, season, report_url, f"error: {error}"[:1000]),
    )


def cmd_sync(args) -> int:
    conn = open_db(args.db)
    season = args.season

    if args.game_id:
        targets = [
            {
                "game_id": gid,
                "report_url": REPORT_URL.format(game_id=gid),
                "index_date": None,
                "matchup": None,
            }
            for gid in args.game_id
        ]
    else:
        index_url = args.index_url or INDEX_URL.format(season=season)
        log(f"Fetching index: {index_url}")
        try:
            index_html = http_get_text(index_url)
        except RuntimeError as exc:
            log(f"ERROR index: {exc}")
            conn.close()
            return 1
        targets = parse_index(index_html)
        log(f"Found {len(targets)} L2M report link(s)")

    if args.limit is not None:
        targets = targets[: args.limit]

    processed = skipped = failed = 0
    total_incidents = 0
    for target in targets:
        game_id = target["game_id"]
        report_url = target["report_url"]
        existing = conn.execute(
            "SELECT parse_status FROM l2m_reports WHERE game_id = ? AND report_url = ?",
            (game_id, report_url),
        ).fetchone()
        if existing and existing["parse_status"] == "parsed" and not args.force:
            skipped += 1
            continue

        json_url = REPORT_JSON_URL.format(game_id=game_id)
        try:
            raw_text = http_get_text(json_url)
            payload = json.loads(raw_text)
            rows, imported, skipped_calls = import_report(
                conn,
                game_id,
                report_url,
                payload,
                raw_text,
                season=season,
                index_date=target.get("index_date"),
                matchup=target.get("matchup"),
            )
            conn.commit()
            processed += 1
            total_incidents += imported
            log(
                f"{game_id}: rows={rows} imported_non_calls={imported} "
                f"skipped_calls={skipped_calls} ({target.get('matchup') or ''})"
            )
        except Exception as exc:  # noqa: BLE001
            conn.rollback()
            failed += 1
            log(f"ERROR {game_id}: {exc}")
            try:
                record_failure(conn, game_id, report_url, season, str(exc))
                conn.commit()
            except Exception as db_exc:  # noqa: BLE001
                log(f"ERROR recording failure for {game_id}: {db_exc}")
                conn.rollback()
        if args.delay > 0:
            time.sleep(args.delay)

    log(
        f"Done: processed={processed} skipped_existing={skipped} failed={failed} "
        f"non_call_incidents={total_incidents}"
    )
    conn.close()
    return 1 if failed else 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="NBA L2M non-call scraper into SQLite")
    parser.add_argument("--db", type=Path, default=DEFAULT_DB, help="SQLite database path")
    sub = parser.add_subparsers(dest="command", required=True)

    p_sync = sub.add_parser("sync", help="Fetch and import L2M reports")
    p_sync.add_argument("--season", default="2026-27", help="NBA season, e.g. 2026-27")
    p_sync.add_argument("--index-url", default=None, help="Override season index URL")
    p_sync.add_argument("--game-id", action="append", help="Specific NBA game ID (repeatable)")
    p_sync.add_argument("--limit", type=int, default=None, help="Process at most N reports")
    p_sync.add_argument("--force", action="store_true", help="Re-fetch already parsed reports")
    p_sync.add_argument("--delay", type=float, default=0.1, help="Delay between requests in seconds")
    p_sync.set_defaults(func=cmd_sync)
    return parser


def main() -> int:
    parser = build_parser()
    args = parser.parse_args()
    return args.func(args)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        log("Interrupted")
        raise SystemExit(130)
    except RuntimeError as exc:
        log(f"ERROR: {exc}")
        raise SystemExit(1)
