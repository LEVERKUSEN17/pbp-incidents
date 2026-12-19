"""NBA Last Two Minute Report fetcher/parser for schema v3."""

from __future__ import annotations

import argparse
import html
import json
import re
import sqlite3
import time
import urllib.error
import urllib.request
from pathlib import Path

from .db import DEFAULT_DB, open_db, upsert_game
from .taxonomy import Taxonomy, load_taxonomy
from .util import auto_summary, compute_fingerprint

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
            reports.append({
                "game_id": game_id, "report_url": report_url,
                "index_date": index_date, "matchup": html.unescape(strip_tags(label)),
            })
    if not reports:
        for match in re.finditer(r"href=[\"']([^\"']*L2MReport\.html\?gameId=(\d+))[\"']", page_html, re.I):
            game_id = match.group(2)
            if game_id in seen:
                continue
            seen.add(game_id)
            report_url = html.unescape(match.group(1))
            if report_url.startswith("/"):
                report_url = "https://official.nba.com" + report_url
            reports.append({"game_id": game_id, "report_url": report_url,
                            "index_date": None, "matchup": None})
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
        return 4 + int(match.group(1) or "1")
    match = re.search(r"(\d+)$", value)
    return int(match.group(1)) if match else None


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


def classify_l2m_call(taxonomy: Taxonomy, rating: str, call_type: str):
    lowered = (call_type or "").lower()
    if "foul" in lowered:
        code = "officiating.uncalled_foul"
    elif any(w in lowered for w in ("violation", "out-of-bounds", "stoppage", "travel", "carry", "lane", "inbound")):
        code = "officiating.uncalled_violation"
    elif "technical" in lowered or "flagrant" in lowered:
        code = "officiating.missed_technical"
    elif rating == "INC":
        code = "officiating.incorrect_non_call"
    elif rating == "CNC":
        code = "officiating.correct_non_call"
    else:
        code = "officiating.other"
    return taxonomy.types[code]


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
    taxonomy: Taxonomy | None = None,
) -> tuple[int, int, int, int]:
    tax = taxonomy or load_taxonomy()
    game_info = payload.get("game")
    if isinstance(game_info, list):
        game_info = game_info[0] if game_info else {}
    game_info = game_info or {}
    home_abbr = (game_info.get("Home_team_abbr") or "").upper() or None
    away_abbr = (game_info.get("Away_team_abbr") or "").upper() or None
    valid_abbrs = {a for a in (home_abbr, away_abbr) if a}
    home_id = game_info.get("HomeTeamId")
    away_id = game_info.get("AwayTeamId")

    upsert_game(conn, {
        "game_id": str(game_info.get("GameId") or game_id),
        "league": "NBA",
        "season": season,
        "game_date": game_info.get("GameDate"),
        "home_team": game_info.get("Home_team"),
        "home_abbr": home_abbr,
        "away_team": game_info.get("Away_team"),
        "away_abbr": away_abbr,
        "home_score": game_info.get("HomeTeamScore"),
        "away_score": game_info.get("VisitorTeamScore"),
        "status": "final",
        "source_url": report_url,
    })

    rows = payload.get("l2m") or []
    imported = skipped_calls = skipped_unknown = 0

    for row in rows:
        rating = str(row.get("CallRatingName") or "").strip().upper()
        if rating not in {"CNC", "INC"}:
            if rating in {"CC", "IC"}:
                skipped_calls += 1
            else:
                skipped_unknown += 1
            continue

        call_type = str(row.get("CallType") or "").strip()
        info = classify_l2m_call(tax, rating, call_type)
        comment_raw = str(row.get("Comment") or "")
        description = html.unescape(comment_raw).strip() or call_type or "L2M non-call"
        cp = row.get("CP")
        dp = row.get("DP")
        team_abbr = infer_team_abbr(comment_raw, str(cp) if cp else None, valid_abbrs)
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

        period = parse_period(row.get("PeriodName"))
        source_key = "l2m:" + ":".join(
            str(part) for part in (
                game_id, row.get("posId"), row.get("PCTime"), call_type, rating,
                cp, dp, video_link,
            )
        )
        fingerprint = compute_fingerprint(
            game_id=game_id, period=period, clock=row.get("PCTime"),
            incident_type=info.code, primary_player=str(cp) if cp else None,
            description=description,
        )
        players_involved = json.dumps({"called_player": cp, "opponent": dp}, ensure_ascii=False)
        severity = "medium" if rating == "INC" else "info"
        summary = auto_summary(
            f"L2M {rating} {info.label}", description,
            team_abbr=team_abbr, primary_player=str(cp) if cp else None,
            period=period, clock=row.get("PCTime"),
        )

        conn.execute(
            """
            INSERT INTO unrecorded_events (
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
              fingerprint = excluded.fingerprint,
              game_id = excluded.game_id,
              period = excluded.period,
              clock = excluded.clock,
              team_abbr = excluded.team_abbr,
              primary_player = excluded.primary_player,
              opponent = excluded.opponent,
              players_involved = excluded.players_involved,
              category_code = excluded.category_code,
              subcategory_code = excluded.subcategory_code,
              incident_type = excluded.incident_type,
              call_type = excluded.call_type,
              difficulty = excluded.difficulty,
              whistle_called = 0,
              ruling = excluded.ruling,
              rule_reference = excluded.rule_reference,
              description = excluded.description,
              summary = excluded.summary,
              severity = excluded.severity,
              event_status = 'resolved',
              is_breaking = 0,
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
                source_key, fingerprint, game_id, period, row.get("PCTime"), team_abbr,
                cp, dp, players_involved,
                info.category_code, info.subcategory_code, info.code, call_type,
                row.get("Difficulty"), rating, row.get("Qualifier"), description, summary,
                severity, possession_team, report_url, video_url,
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
          incident_count, called_skipped, unknown_rating, raw_content, notes
        ) VALUES (?, ?, ?, datetime('now'), 'parsed', ?, ?, ?, ?, ?)
        ON CONFLICT(game_id, report_url) DO UPDATE SET
          season = excluded.season,
          fetched_at = datetime('now'),
          parse_status = 'parsed',
          incident_count = excluded.incident_count,
          called_skipped = excluded.called_skipped,
          unknown_rating = excluded.unknown_rating,
          raw_content = excluded.raw_content,
          notes = excluded.notes
        """,
        (game_id, season, report_url, imported, skipped_calls, skipped_unknown,
         raw_text, "; ".join(notes_parts)),
    )
    return len(rows), imported, skipped_calls, skipped_unknown


def record_failure(conn: sqlite3.Connection, game_id: str, report_url: str,
                   season: str | None, error: str) -> None:
    conn.execute(
        "INSERT OR IGNORE INTO games(game_id, league, season, status, source_url) "
        "VALUES (?, 'NBA', ?, 'final', ?)",
        (game_id, season, report_url),
    )
    conn.execute(
        """
        INSERT INTO l2m_reports(game_id, season, report_url, fetched_at, parse_status, incident_count, notes)
        VALUES (?, ?, ?, datetime('now'), 'failed', 0, ?)
        ON CONFLICT(game_id, report_url) DO UPDATE SET
          fetched_at = datetime('now'), parse_status = 'failed', notes = excluded.notes
        """,
        (game_id, season, report_url, f"error: {error}"[:1000]),
    )


def sync_reports(
    conn: sqlite3.Connection,
    *,
    season: str = "2026-27",
    index_url: str | None = None,
    game_ids: list[str] | None = None,
    limit: int | None = None,
    force: bool = False,
    delay: float = 0.1,
    taxonomy: Taxonomy | None = None,
    logger=log,
) -> dict:
    tax = taxonomy or load_taxonomy()
    if game_ids:
        targets = [{
            "game_id": gid, "report_url": REPORT_URL.format(game_id=gid),
            "index_date": None, "matchup": None,
        } for gid in game_ids]
    else:
        url = index_url or INDEX_URL.format(season=season)
        logger(f"Fetching index: {url}")
        index_html = http_get_text(url)
        targets = parse_index(index_html)
        logger(f"Found {len(targets)} L2M report link(s)")

    if limit is not None:
        targets = targets[:limit]

    processed = skipped = failed = 0
    total_incidents = 0
    total_called_skipped = 0
    for target in targets:
        game_id = target["game_id"]
        report_url = target["report_url"]
        existing = conn.execute(
            "SELECT parse_status FROM l2m_reports WHERE game_id = ? AND report_url = ?",
            (game_id, report_url),
        ).fetchone()
        if existing and existing["parse_status"] == "parsed" and not force:
            skipped += 1
            continue
        json_url = REPORT_JSON_URL.format(game_id=game_id)
        try:
            raw_text = http_get_text(json_url)
            payload = json.loads(raw_text)
            rows, imported, skipped_calls, skipped_unknown = import_report(
                conn, game_id, report_url, payload, raw_text,
                season=season, index_date=target.get("index_date"),
                matchup=target.get("matchup"), taxonomy=tax,
            )
            conn.commit()
            processed += 1
            total_incidents += imported
            total_called_skipped += skipped_calls
            logger(
                f"{game_id}: rows={rows} imported_non_calls={imported} "
                f"skipped_calls={skipped_calls} ({target.get('matchup') or ''})"
            )
        except Exception as exc:  # noqa: BLE001
            conn.rollback()
            failed += 1
            logger(f"ERROR {game_id}: {exc}")
            try:
                record_failure(conn, game_id, report_url, season, str(exc))
                conn.commit()
            except Exception as db_exc:  # noqa: BLE001
                logger(f"ERROR recording failure for {game_id}: {db_exc}")
                conn.rollback()
        if delay > 0:
            time.sleep(delay)
    logger(
        f"Done: processed={processed} skipped_existing={skipped} failed={failed} "
        f"non_call_incidents={total_incidents} skipped_calls={total_called_skipped}"
    )
    return {
        "processed": processed, "skipped_existing": skipped, "failed": failed,
        "non_call_incidents": total_incidents, "skipped_calls": total_called_skipped,
    }


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="NBA L2M non-call scraper into SQLite")
    parser.add_argument("--db", type=Path, default=DEFAULT_DB)
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("sync", help="Fetch and import L2M reports")
    p.add_argument("--season", default="2026-27")
    p.add_argument("--index-url", default=None)
    p.add_argument("--game-id", action="append")
    p.add_argument("--limit", type=int, default=None)
    p.add_argument("--force", action="store_true")
    p.add_argument("--delay", type=float, default=0.1)
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.command == "sync":
        conn = open_db(args.db)
        result = sync_reports(
            conn, season=args.season, index_url=args.index_url,
            game_ids=args.game_id, limit=args.limit, force=args.force,
            delay=args.delay,
        )
        conn.close()
        return 1 if result["failed"] else 0
    return 2


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        log("Interrupted")
        raise SystemExit(130)
    except RuntimeError as exc:
        log(f"ERROR: {exc}")
        raise SystemExit(1)
