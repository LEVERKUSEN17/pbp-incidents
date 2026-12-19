"""Unified CLI: pbpctl (also used by incident_cli.py wrapper)."""

from __future__ import annotations

import argparse
import csv
import io
import json
import sqlite3
import sys
from pathlib import Path
from typing import Any

from .db import DEFAULT_DB, open_db
from .ingest import ValidationError, ingest_payload
from .l2m import sync_reports
from .summarize import _build_filters, build_summary, persist_summary
from .taxonomy import TaxonomyError, load_taxonomy
from .util import compute_evidence_hash


def _print_json(value: Any) -> None:
    print(json.dumps(value, ensure_ascii=False, indent=2))


def _add_filter_args(parser: argparse.ArgumentParser) -> None:
    parser.add_argument("--game-id")
    parser.add_argument("--team")
    parser.add_argument("--category")
    parser.add_argument("--type", dest="incident_type")
    parser.add_argument("--severity")
    parser.add_argument("--verification")
    parser.add_argument("--status")
    parser.add_argument("--breaking-only", action="store_true")
    parser.add_argument("--date-from")
    parser.add_argument("--date-to")
    parser.add_argument("--player")


def _filters(args) -> dict[str, Any]:
    incident_type = getattr(args, "incident_type", None)
    if incident_type:
        resolved = load_taxonomy().resolve_type(incident_type)
        if resolved:
            incident_type = resolved
    return {
        "game_id": getattr(args, "game_id", None),
        "team": getattr(args, "team", None),
        "category": getattr(args, "category", None),
        "incident_type": incident_type,
        "severity": getattr(args, "severity", None),
        "verification": getattr(args, "verification", None),
        "status": getattr(args, "status", None),
        "breaking_only": getattr(args, "breaking_only", False),
        "date_from": getattr(args, "date_from", None),
        "date_to": getattr(args, "date_to", None),
        "player": getattr(args, "player", None),
    }


def _query_incidents(conn: sqlite3.Connection, filters: dict[str, Any], limit: int | None = None):
    where, params = _build_filters(filters)
    sql = f"SELECT * FROM v_unrecorded_events {where} ORDER BY updated_at DESC, incident_id DESC"
    if limit is not None:
        sql += " LIMIT ?"
        params = [*params, limit]
    return conn.execute(sql, params).fetchall()


def _print_incident_line(r: sqlite3.Row | dict) -> None:
    d = dict(r)
    when = f"Q{d['period']} {d['clock']}" if d.get("period") is not None else (d.get("clock") or "?")
    flags = []
    if d.get("is_breaking"):
        flags.append("BREAKING")
    if d.get("ruling"):
        flags.append(f"ruling={d['ruling']}")
    flag_text = (" " + ",".join(flags)) if flags else ""
    print(
        f"#{d['incident_id']} [{d['game_id']}] {when} | {d.get('team_abbr') or '-'} | "
        f"{d.get('category_code')}/{d.get('subcategory_code')} | {d.get('incident_type')} | "
        f"sev={d.get('severity')} | {d.get('event_status')} | {d.get('verification_status')} | "
        f"evidence={d.get('evidence_count', 0)}{flag_text}"
    )
    print(f"   {d.get('summary') or d.get('description')}")


def cmd_init(args) -> int:
    conn = open_db(args.db)
    meta = {r["key"]: r["value"] for r in conn.execute("SELECT key, value FROM meta")}
    counts = {}
    for table in ("event_categories", "incident_types", "games", "unrecorded_events",
                  "incident_evidence", "incident_ingestions", "l2m_reports", "incident_summaries"):
        counts[table] = conn.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0]
    print(f"Database ready: {Path(args.db).resolve()}")
    print(json.dumps({"meta": meta, "counts": counts}, ensure_ascii=False, indent=2))
    conn.close()
    return 0


def cmd_types(args) -> int:
    tax = load_taxonomy()
    if args.json:
        data = {
            "version": tax.version,
            "severity_levels": list(tax.severity_levels),
            "verification_levels": list(tax.verification_levels),
            "confidence_levels": list(tax.confidence_levels),
            "status_levels": list(tax.status_levels),
            "source_types": list(tax.source_types),
            "legacy_aliases": tax.legacy_aliases,
            "categories": [
                {
                    "code": c.code, "label": c.label, "description": c.description,
                    "subcategories": [
                        {"code": sub, "label": tax.subcategories[(c.code, sub)]}
                        for sub in c.subcategories
                    ],
                }
                for c in tax.categories.values()
            ],
            "types": [
                {
                    "code": t.code, "category": t.category_code,
                    "subcategory": t.subcategory_code, "label": t.label,
                    "description": t.description, "default_severity": t.default_severity,
                    "breaking_default": t.breaking_default, "pbp_recorded": t.pbp_recorded,
                }
                for t in tax.types.values()
            ],
        }
        _print_json(data)
        return 0
    for cat in tax.categories.values():
        print(f"\n[{cat.code}] {cat.label}")
        for sub in cat.subcategories:
            print(f"  ({sub}) {tax.subcategories[(cat.code, sub)]}")
            for t in tax.types.values():
                if t.category_code == cat.code and t.subcategory_code == sub:
                    breaking = " breaking-default" if t.breaking_default else ""
                    print(f"    {t.code:<48} {t.label} [default={t.default_severity}{breaking}]")
    return 0


def cmd_ingest(args) -> int:
    if args.file == "-":
        raw_text = sys.stdin.read()
    else:
        raw_text = Path(args.file).read_text(encoding="utf-8")
    try:
        payload = json.loads(raw_text)
    except json.JSONDecodeError as exc:
        print(f"Invalid JSON: {exc}", file=sys.stderr)
        return 2
    conn = open_db(args.db)
    try:
        result = ingest_payload(conn, payload)
    except ValidationError as exc:
        print(f"Validation error: {exc}", file=sys.stderr)
        conn.close()
        return 2
    if args.persist_summary:
        conn.execute(
            """
            INSERT INTO incident_summaries(scope, scope_key, incident_count, summary_text, summary_json)
            VALUES ('ingest_batch', ?, ?, ?, ?)
            """,
            (
                result["generated_at"], result["totals"]["received"],
                result["digest"]["text"],
                json.dumps(result["digest"]["summary"], ensure_ascii=False),
            ),
        )
        conn.commit()
    conn.close()
    if args.format == "text":
        print(result["digest"]["text"])
    else:
        _print_json(result)
    rejected = result["totals"].get("rejected", 0)
    return 1 if rejected else 0


def cmd_summarize(args) -> int:
    conn = open_db(args.db)
    summary = build_summary(
        conn,
        game_id=args.game_id, team=args.team, category=args.category,
        incident_type=args.incident_type, severity=args.severity,
        verification=args.verification, status=args.status,
        breaking_only=args.breaking_only, date_from=args.date_from,
        date_to=args.date_to, player=args.player, top_n=args.top,
    )
    persisted_id = None
    if args.persist:
        if args.game_id:
            scope, scope_key = "game", args.game_id
        elif args.date_from or args.date_to:
            scope, scope_key = "date_range", f"{args.date_from or '*'}..{args.date_to or '*'}"
        else:
            scope, scope_key = "global", None
        persisted_id = persist_summary(conn, scope=scope, scope_key=scope_key, summary=summary)
    conn.close()
    if args.format == "markdown":
        print(summary["text"])
        if persisted_id is not None:
            print(f"\n[persisted summary_id={persisted_id}]", file=sys.stderr)
    else:
        if persisted_id is not None:
            summary["summary_id"] = persisted_id
        _print_json(summary)
    return 0


def cmd_list(args) -> int:
    conn = open_db(args.db)
    rows = _query_incidents(conn, _filters(args), limit=args.limit)
    if args.json:
        _print_json([dict(r) for r in rows])
    elif not rows:
        print("No incidents found.")
    else:
        for r in rows:
            _print_incident_line(r)
    conn.close()
    return 0


def cmd_search(args) -> int:
    conn = open_db(args.db)
    filters = _filters(args)
    where, params = _build_filters(filters)
    like = f"%{args.query}%"
    search_clause = (
        "(description LIKE ? OR summary LIKE ? OR primary_player LIKE ? OR "
        "opponent LIKE ? OR notes LIKE ? OR incident_type LIKE ? OR "
        "category_code LIKE ? OR COALESCE(incident_type_label, '') LIKE ?)"
    )
    full_where = ("WHERE " + where[6:] + " AND " + search_clause) if where else "WHERE " + search_clause
    params = [*params, *([like] * 8), args.limit]
    rows = conn.execute(
        f"SELECT * FROM v_unrecorded_events {full_where} "
        "ORDER BY updated_at DESC, incident_id DESC LIMIT ?",
        params,
    ).fetchall()
    if args.json:
        _print_json([dict(r) for r in rows])
    elif not rows:
        print("No incidents found.")
    else:
        for r in rows:
            _print_incident_line(r)
    conn.close()
    return 0


def cmd_show(args) -> int:
    conn = open_db(args.db)
    incident = conn.execute(
        "SELECT * FROM v_unrecorded_events WHERE incident_id = ?", (args.incident_id,)
    ).fetchone()
    if not incident:
        conn.close()
        print(f"Incident not found: {args.incident_id}", file=sys.stderr)
        return 1
    evidence = conn.execute(
        "SELECT * FROM incident_evidence WHERE incident_id = ? ORDER BY evidence_id",
        (args.incident_id,),
    ).fetchall()
    ingestions = conn.execute(
        "SELECT ingest_id, received_at, event_key, action, error FROM incident_ingestions "
        "WHERE incident_id = ? ORDER BY ingest_id",
        (args.incident_id,),
    ).fetchall()
    conn.close()
    payload = {
        "incident": dict(incident),
        "evidence": [dict(e) for e in evidence],
        "ingestions": [dict(i) for i in ingestions],
    }
    if args.json:
        _print_json(payload)
    else:
        inc = payload["incident"]
        for key, value in inc.items():
            if key in ("raw_json",):
                continue
            print(f"{key}: {value}")
        print(f"\nevidence ({len(evidence)}):")
        for e in payload["evidence"]:
            print("  -", json.dumps({k: v for k, v in e.items() if k != "content_hash"}, ensure_ascii=False))
        print(f"\ningestions ({len(ingestions)}):")
        for i in payload["ingestions"]:
            print("  -", json.dumps(i, ensure_ascii=False))
    return 0


def cmd_export(args) -> int:
    conn = open_db(args.db)
    rows = _query_incidents(conn, _filters(args), limit=args.limit)
    incidents = []
    for r in rows:
        d = dict(r)
        ev = conn.execute(
            "SELECT * FROM incident_evidence WHERE incident_id = ? ORDER BY evidence_id",
            (d["incident_id"],),
        ).fetchall()
        d["evidence"] = [dict(e) for e in ev]
        incidents.append(d)
    conn.close()

    out_stream = sys.stdout
    close_out = False
    if args.output:
        out_stream = open(args.output, "w", encoding="utf-8", newline="")
        close_out = True
    try:
        if args.format == "json":
            json.dump(incidents, out_stream, ensure_ascii=False, indent=2)
            out_stream.write("\n")
        elif args.format == "csv":
            fields = [
                "incident_id", "game_id", "period", "clock", "occurred_at", "team_abbr",
                "category_code", "subcategory_code", "incident_type", "incident_type_label",
                "primary_player", "opponent", "severity", "event_status", "is_breaking",
                "ruling", "verification_status", "confidence", "source_type", "source_url",
                "video_url", "summary", "description", "absorption_count", "evidence_count",
            ]
            writer = csv.DictWriter(out_stream, fieldnames=fields, extrasaction="ignore")
            writer.writeheader()
            for inc in incidents:
                writer.writerow({f: inc.get(f) for f in fields})
        elif args.format == "markdown":
            for inc in incidents:
                when = f"Q{inc['period']} {inc['clock']}" if inc.get("period") is not None else "?"
                out_stream.write(
                    f"- **#{inc['incident_id']}** [{inc['game_id']}] {when} "
                    f"`{inc['category_code']}/{inc['subcategory_code']}` "
                    f"`{inc['incident_type']}` sev={inc['severity']} "
                    f"status={inc['event_status']} verification={inc['verification_status']} — "
                    f"{inc.get('summary') or inc.get('description')}\n"
                )
        else:
            print(f"Unsupported format: {args.format}", file=sys.stderr)
            return 2
    finally:
        if close_out:
            out_stream.close()
    if args.output:
        print(f"Exported {len(incidents)} incident(s) to {args.output}", file=sys.stderr)
    return 0


def cmd_stats(args) -> int:
    conn = open_db(args.db)
    result: dict[str, Any] = {
        "incidents": conn.execute("SELECT COUNT(*) FROM unrecorded_events").fetchone()[0],
        "breaking": conn.execute("SELECT COUNT(*) FROM unrecorded_events WHERE is_breaking = 1").fetchone()[0],
        "games": conn.execute("SELECT COUNT(*) FROM games").fetchone()[0],
        "evidence": conn.execute("SELECT COUNT(*) FROM incident_evidence").fetchone()[0],
        "ingestions": conn.execute("SELECT COUNT(*) FROM incident_ingestions").fetchone()[0],
        "l2m_reports": conn.execute("SELECT COUNT(*) FROM l2m_reports").fetchone()[0],
        "l2m_parsed": conn.execute("SELECT COUNT(*) FROM l2m_reports WHERE parse_status='parsed'").fetchone()[0],
        "by_category": {},
        "by_type": {},
        "by_severity": {},
        "by_status": {},
        "by_verification": {},
    }
    for key, sql in (
        ("by_category", "SELECT category_code AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC"),
        ("by_type", "SELECT incident_type AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC"),
        ("by_severity", "SELECT severity AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC"),
        ("by_status", "SELECT event_status AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC"),
        ("by_verification", "SELECT verification_status AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC"),
    ):
        result[key] = {r["k"]: r["n"] for r in conn.execute(sql)}
    conn.close()
    if args.json:
        _print_json(result)
    else:
        for key in ("incidents", "breaking", "games", "evidence", "ingestions", "l2m_reports", "l2m_parsed"):
            print(f"{key}: {result[key]}")
        for group in ("by_category", "by_type", "by_severity", "by_status", "by_verification"):
            print(f"{group}:")
            for k, n in result[group].items():
                print(f"  {k:<45} {n}")
    return 0


def cmd_add(args) -> int:
    payload: dict[str, Any] = {
        "game_id": args.game_id,
        "description": args.description,
        "classification": {
            "type": args.incident_type,
            **({"category": args.category} if args.category else {}),
            **({"subcategory": args.subcategory} if args.subcategory else {}),
        },
    }
    occurred = {}
    if args.period is not None:
        occurred["period"] = args.period
    if args.clock:
        occurred["clock"] = args.clock
    if args.wallclock:
        occurred["wallclock"] = args.wallclock
    if args.occurred_at:
        occurred["occurred_at"] = args.occurred_at
    if occurred:
        payload["occurred"] = occurred
    if args.team:
        payload["team_abbr"] = args.team
    players = {}
    if args.player:
        players["primary"] = args.player
    if args.opponent:
        players["opponent"] = args.opponent
    if args.players_involved:
        if args.players_involved.strip().startswith("["):
            try:
                players["involved"] = json.loads(args.players_involved)
            except json.JSONDecodeError:
                players["involved"] = args.players_involved
        else:
            players["involved"] = [x.strip() for x in args.players_involved.split(",") if x.strip()]
    if players:
        payload["players"] = players
    if args.official:
        payload["official"] = args.official
    if args.call_type:
        payload["call_type"] = args.call_type
    if args.difficulty:
        payload["difficulty"] = args.difficulty
    assessment = {}
    if args.whistle_called:
        assessment["whistle_called"] = True
    if args.ruling:
        assessment["ruling"] = args.ruling
    if args.rule_reference:
        assessment["rule_reference"] = args.rule_reference
    if args.severity:
        assessment["severity"] = args.severity
    if args.impact:
        assessment["impact"] = args.impact
    if assessment:
        payload["assessment"] = assessment
    if args.summary:
        payload["summary"] = args.summary
    if args.notes:
        payload["notes"] = args.notes
    if args.breaking:
        payload["is_breaking"] = True
    if args.event_status:
        payload["event_status"] = args.event_status
    if args.tags:
        payload["tags"] = [x.strip() for x in args.tags.split(",") if x.strip()]
    source = {}
    if args.source_type:
        source["source_type"] = args.source_type
    if args.source_url:
        source["url"] = args.source_url
    if args.source_published_at:
        source["published_at"] = args.source_published_at
    if args.confidence:
        source["confidence"] = args.confidence
    if args.verification_status:
        source["verification_status"] = args.verification_status
    if args.video_url:
        source["video_url"] = args.video_url
    if args.video_start:
        source["video_start"] = args.video_start
    if args.video_end:
        source["video_end"] = args.video_end
    if source:
        payload["source"] = source
    context = {}
    if args.score_away is not None:
        context["score_away"] = args.score_away
    if args.score_home is not None:
        context["score_home"] = args.score_home
    if args.possession_team:
        context["possession_team"] = args.possession_team
    if context:
        payload["context"] = context
    game = {}
    for key in ("league", "season", "game_date", "home_team", "home_abbr", "away_team",
                "away_abbr", "home_score", "away_score", "game_status", "venue", "espn_event_id"):
        val = getattr(args, key, None)
        if val is not None:
            payload_key = "status" if key == "game_status" else key
            game[payload_key] = val
    if game:
        payload["game"] = game
    if args.source_key:
        payload["source_key"] = args.source_key

    conn = open_db(args.db)
    result = ingest_payload(conn, payload)
    conn.close()
    first = result["results"][0]
    if args.json:
        _print_json(result)
    else:
        if first["action"] == "rejected":
            print(f"Rejected: {first.get('error')}", file=sys.stderr)
            return 1
        print(
            f"{first['action'].capitalize()} incident_id={first['incident_id']} "
            f"type={first['type']} severity={first['severity']} "
            f"verification={first['verification_status']}"
        )
    return 0 if first["action"] != "rejected" else 1


def cmd_add_evidence(args) -> int:
    conn = open_db(args.db)
    tax = load_taxonomy()
    exists = conn.execute(
        "SELECT 1 FROM unrecorded_events WHERE incident_id = ?", (args.incident_id,)
    ).fetchone()
    if not exists:
        conn.close()
        print(f"Incident not found: {args.incident_id}", file=sys.stderr)
        return 1
    try:
        source_type = tax.validate_source_type(args.source_type, default="manual")
        credibility = tax.validate_confidence(args.credibility)
    except TaxonomyError as exc:
        conn.close()
        print(f"Validation error: {exc}", file=sys.stderr)
        return 2
    content_hash = compute_evidence_hash(
        source_type=source_type, url=args.url, video_url=args.video_url,
        video_start=args.video_start, video_end=args.video_end,
        quote=args.quote, title=args.title, publisher=args.publisher,
    )
    existing = conn.execute(
        "SELECT evidence_id FROM incident_evidence WHERE incident_id = ? AND content_hash = ?",
        (args.incident_id, content_hash),
    ).fetchone()
    if existing:
        print(f"Evidence already exists evidence_id={existing['evidence_id']} for incident_id={args.incident_id}")
        conn.close()
        return 0
    cur = conn.execute(
        """
        INSERT INTO incident_evidence(
          incident_id, source_type, url, title, publisher, author,
          published_at, quote, video_url, video_start, video_end,
          credibility, is_primary, content_hash, notes
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        """,
        (
            args.incident_id, source_type, args.url, args.title, args.publisher,
            args.author, args.published_at, args.quote, args.video_url,
            args.video_start, args.video_end, credibility,
            1 if args.primary else 0, content_hash, args.notes,
        ),
    )
    conn.commit()
    print(f"Saved evidence_id={cur.lastrowid} for incident_id={args.incident_id}")
    conn.close()
    return 0


def cmd_update(args) -> int:
    conn = open_db(args.db)
    tax = load_taxonomy()
    updates: dict[str, Any] = {}
    try:
        if args.verification_status is not None:
            updates["verification_status"] = tax.validate_verification(args.verification_status)
        if args.confidence is not None:
            updates["confidence"] = tax.validate_confidence(args.confidence)
        if args.severity is not None:
            updates["severity"] = tax.validate_severity(args.severity)
        if args.event_status is not None:
            updates["event_status"] = tax.validate_status(args.event_status)
        if args.incident_type is not None:
            info = tax.type_info(args.incident_type)
            updates["incident_type"] = info.code
            updates["category_code"] = info.category_code
            updates["subcategory_code"] = info.subcategory_code
    except TaxonomyError as exc:
        conn.close()
        print(f"Validation error: {exc}", file=sys.stderr)
        return 2
    for field, value in (
        ("ruling", args.ruling), ("notes", args.notes), ("description", args.description),
        ("summary", args.summary),
    ):
        if value is not None:
            updates[field] = value
    if args.is_breaking is not None:
        updates["is_breaking"] = int(args.is_breaking)
    if not updates:
        conn.close()
        print("Nothing to update; provide at least one field flag", file=sys.stderr)
        return 2
    set_clause = ", ".join(f"{field} = ?" for field in updates)
    params = list(updates.values()) + [args.incident_id]
    cur = conn.execute(
        f"UPDATE unrecorded_events SET {set_clause}, updated_at = datetime('now') WHERE incident_id = ?",
        params,
    )
    conn.commit()
    conn.close()
    if cur.rowcount == 0:
        print(f"Incident not found: {args.incident_id}", file=sys.stderr)
        return 1
    print(f"Updated incident_id={args.incident_id}")
    return 0


def cmd_l2m(args) -> int:
    conn = open_db(args.db)
    result = sync_reports(
        conn, season=args.season, index_url=args.index_url,
        game_ids=args.game_id, limit=args.limit, force=args.force, delay=args.delay,
    )
    conn.close()
    return 1 if result["failed"] else 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="pbpctl", description="PBP-unrecorded events database CLI")
    parser.add_argument("--db", type=Path, default=DEFAULT_DB, help="SQLite database path")
    sub = parser.add_subparsers(dest="command", required=True)

    sub.add_parser("init", help="Create/migrate schema and seed taxonomy").set_defaults(func=cmd_init)
    p_types = sub.add_parser("types", help="List taxonomy categories and types")
    p_types.add_argument("--json", action="store_true")
    p_types.set_defaults(func=cmd_types)

    p_ingest = sub.add_parser("ingest", help="Accept/absorb breaking-event JSON payload(s)")
    p_ingest.add_argument("--file", required=True, help="JSON file path or - for stdin")
    p_ingest.add_argument("--format", choices=["json", "text"], default="json")
    p_ingest.add_argument("--persist-summary", action="store_true")
    p_ingest.set_defaults(func=cmd_ingest)

    p_sum = sub.add_parser("summarize", help="Generate scoped digest/summary")
    _add_filter_args(p_sum)
    p_sum.add_argument("--top", type=int, default=10)
    p_sum.add_argument("--format", choices=["json", "markdown"], default="json")
    p_sum.add_argument("--persist", action="store_true")
    p_sum.set_defaults(func=cmd_summarize)

    p_list = sub.add_parser("list", help="List incidents")
    _add_filter_args(p_list)
    p_list.add_argument("--limit", type=int, default=20)
    p_list.add_argument("--json", action="store_true")
    p_list.set_defaults(func=cmd_list)

    p_search = sub.add_parser("search", help="Full text-like search over descriptions/players/notes")
    p_search.add_argument("--query", required=True)
    _add_filter_args(p_search)
    p_search.add_argument("--limit", type=int, default=20)
    p_search.add_argument("--json", action="store_true")
    p_search.set_defaults(func=cmd_search)

    p_show = sub.add_parser("show", help="Show incident with evidence and ingestion history")
    p_show.add_argument("--incident-id", type=int, required=True)
    p_show.add_argument("--json", action="store_true")
    p_show.set_defaults(func=cmd_show)

    p_export = sub.add_parser("export", help="Export incidents")
    _add_filter_args(p_export)
    p_export.add_argument("--format", choices=["json", "csv", "markdown"], default="json")
    p_export.add_argument("--output", default=None)
    p_export.add_argument("--limit", type=int, default=None)
    p_export.set_defaults(func=cmd_export)

    p_stats = sub.add_parser("stats", help="Aggregate counts")
    p_stats.add_argument("--json", action="store_true")
    p_stats.set_defaults(func=cmd_stats)

    p_add = sub.add_parser("add", help="Manually add/absorb a single incident")
    p_add.add_argument("--game-id", required=True)
    p_add.add_argument("--type", dest="incident_type", required=True)
    p_add.add_argument("--description", required=True)
    p_add.add_argument("--category")
    p_add.add_argument("--subcategory")
    p_add.add_argument("--period", type=int)
    p_add.add_argument("--clock")
    p_add.add_argument("--wallclock")
    p_add.add_argument("--occurred-at")
    p_add.add_argument("--team")
    p_add.add_argument("--player")
    p_add.add_argument("--opponent")
    p_add.add_argument("--players-involved")
    p_add.add_argument("--official")
    p_add.add_argument("--call-type")
    p_add.add_argument("--difficulty")
    p_add.add_argument("--whistle-called", action="store_true")
    p_add.add_argument("--ruling")
    p_add.add_argument("--rule-reference")
    p_add.add_argument("--severity")
    p_add.add_argument("--impact")
    p_add.add_argument("--summary")
    p_add.add_argument("--notes")
    p_add.add_argument("--breaking", action="store_true")
    p_add.add_argument("--event-status")
    p_add.add_argument("--score-away", type=int)
    p_add.add_argument("--score-home", type=int)
    p_add.add_argument("--possession-team")
    p_add.add_argument("--source-type")
    p_add.add_argument("--source-url")
    p_add.add_argument("--source-published-at")
    p_add.add_argument("--confidence")
    p_add.add_argument("--verification-status")
    p_add.add_argument("--video-url")
    p_add.add_argument("--video-start")
    p_add.add_argument("--video-end")
    p_add.add_argument("--tags")
    p_add.add_argument("--source-key")
    p_add.add_argument("--league")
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
    p_add.add_argument("--espn-event-id")
    p_add.add_argument("--json", action="store_true")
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
    p_ev.add_argument("--credibility", choices=["low", "medium", "high"])
    p_ev.add_argument("--primary", action="store_true")
    p_ev.add_argument("--notes")
    p_ev.set_defaults(func=cmd_add_evidence)

    p_update = sub.add_parser("update", help="Update incident status/classification/notes")
    p_update.add_argument("--incident-id", type=int, required=True)
    p_update.add_argument("--verification-status")
    p_update.add_argument("--confidence", choices=["low", "medium", "high"])
    p_update.add_argument("--severity")
    p_update.add_argument("--event-status")
    p_update.add_argument("--incident-type")
    p_update.add_argument("--ruling")
    p_update.add_argument("--notes")
    p_update.add_argument("--description")
    p_update.add_argument("--summary")
    p_update.add_argument("--is-breaking", type=int, choices=[0, 1])
    p_update.set_defaults(func=cmd_update)

    p_l2m = sub.add_parser("l2m", help="Fetch/import official NBA L2M non-call reports")
    p_l2m.add_argument("--season", default="2026-27")
    p_l2m.add_argument("--index-url", default=None)
    p_l2m.add_argument("--game-id", action="append")
    p_l2m.add_argument("--limit", type=int, default=None)
    p_l2m.add_argument("--force", action="store_true")
    p_l2m.add_argument("--delay", type=float, default=0.1)
    p_l2m.set_defaults(func=cmd_l2m)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return args.func(args)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        raise SystemExit(130)
