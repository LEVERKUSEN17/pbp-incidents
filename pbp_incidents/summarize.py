"""Scoped summaries and digests for breaking-event absorption workflows."""

from __future__ import annotations

import json
import sqlite3
from typing import Any

from .util import utc_now_iso

SEVERITY_ORDER = {"critical": 4, "high": 3, "medium": 2, "low": 1, "info": 0}


def _build_filters(filters: dict[str, Any]) -> tuple[str, list[Any]]:
    clauses: list[str] = []
    params: list[Any] = []

    if filters.get("game_id"):
        clauses.append("game_id = ?")
        params.append(filters["game_id"])
    if filters.get("team"):
        team = filters["team"].upper()
        clauses.append("(team_abbr = ? OR home_abbr = ? OR away_abbr = ?)")
        params.extend([team, team, team])
    if filters.get("category"):
        clauses.append("category_code = ?")
        params.append(filters["category"])
    if filters.get("incident_type") or filters.get("type"):
        clauses.append("incident_type = ?")
        params.append(filters.get("incident_type") or filters.get("type"))
    if filters.get("severity"):
        clauses.append("severity = ?")
        params.append(filters["severity"])
    if filters.get("verification"):
        clauses.append("verification_status = ?")
        params.append(filters["verification"])
    if filters.get("status"):
        clauses.append("event_status = ?")
        params.append(filters["status"])
    if filters.get("breaking_only"):
        clauses.append("is_breaking = 1")
    if filters.get("date_from"):
        clauses.append("substr(COALESCE(occurred_at, game_date, ''), 1, 10) >= ?")
        params.append(filters["date_from"])
    if filters.get("date_to"):
        clauses.append("substr(COALESCE(occurred_at, game_date, ''), 1, 10) <= ?")
        params.append(filters["date_to"])
    if filters.get("player"):
        clauses.append("(primary_player LIKE ? OR opponent LIKE ? OR description LIKE ?)")
        like = f"%{filters['player']}%"
        params.extend([like, like, like])

    where = ("WHERE " + " AND ".join(clauses)) if clauses else ""
    return where, params


def build_summary(
    conn: sqlite3.Connection,
    *,
    game_id: str | None = None,
    team: str | None = None,
    category: str | None = None,
    incident_type: str | None = None,
    severity: str | None = None,
    verification: str | None = None,
    status: str | None = None,
    breaking_only: bool = False,
    date_from: str | None = None,
    date_to: str | None = None,
    player: str | None = None,
    top_n: int = 10,
) -> dict[str, Any]:
    filters = {
        "game_id": game_id,
        "team": team,
        "category": category,
        "incident_type": incident_type,
        "severity": severity,
        "verification": verification,
        "status": status,
        "breaking_only": breaking_only,
        "date_from": date_from,
        "date_to": date_to,
        "player": player,
    }
    where, params = _build_filters(filters)
    rows = conn.execute(
        f"SELECT * FROM v_unrecorded_events {where} ORDER BY updated_at DESC, incident_id DESC",
        params,
    ).fetchall()

    totals = {
        "incidents": len(rows),
        "breaking": 0,
        "games": 0,
        "evidence": 0,
        "open": 0,
        "monitoring": 0,
        "resolved": 0,
        "dismissed": 0,
    }
    by_category: dict[str, dict[str, Any]] = {}
    by_subcategory: dict[str, int] = {}
    by_type: dict[str, dict[str, Any]] = {}
    by_severity: dict[str, int] = {}
    by_status: dict[str, int] = {}
    by_verification: dict[str, int] = {}
    by_team: dict[str, int] = {}
    by_player: dict[str, int] = {}
    games: dict[str, dict[str, Any]] = {}
    game_ids: set[str] = set()

    for r in rows:
        d = dict(r)
        if d["is_breaking"]:
            totals["breaking"] += 1
        game_ids.add(d["game_id"])
        if d["event_status"] in totals:
            totals[d["event_status"]] += 1
        totals["evidence"] += int(d.get("evidence_count") or 0)
        by_category.setdefault(
            d["category_code"],
            {"code": d["category_code"], "label": d.get("category_label") or d["category_code"], "count": 0},
        )["count"] += 1
        by_subcategory[d["subcategory_code"]] = by_subcategory.get(d["subcategory_code"], 0) + 1
        by_type.setdefault(
            d["incident_type"],
            {
                "code": d["incident_type"],
                "label": d.get("incident_type_label") or d["incident_type"],
                "category": d["category_code"],
                "count": 0,
            },
        )["count"] += 1
        by_severity[d["severity"]] = by_severity.get(d["severity"], 0) + 1
        by_status[d["event_status"]] = by_status.get(d["event_status"], 0) + 1
        by_verification[d["verification_status"]] = by_verification.get(d["verification_status"], 0) + 1
        if d.get("team_abbr"):
            by_team[d["team_abbr"]] = by_team.get(d["team_abbr"], 0) + 1
        if d.get("primary_player"):
            by_player[d["primary_player"]] = by_player.get(d["primary_player"], 0) + 1

        g = games.setdefault(
            d["game_id"],
            {
                "game_id": d["game_id"],
                "game_date": d.get("game_date"),
                "matchup": f"{d.get('away_team') or d.get('away_abbr') or '?'} @ "
                           f"{d.get('home_team') or d.get('home_abbr') or '?'}",
                "incidents": 0,
                "breaking": 0,
                "open": 0,
                "categories": {},
            },
        )
        g["incidents"] += 1
        if d["is_breaking"]:
            g["breaking"] += 1
        if d["event_status"] == "open":
            g["open"] += 1
        g["categories"][d["category_code"]] = g["categories"].get(d["category_code"], 0) + 1

    totals["games"] = len(game_ids)

    def incident_brief(d: dict[str, Any]) -> dict[str, Any]:
        return {
            "incident_id": d["incident_id"],
            "game_id": d["game_id"],
            "period": d["period"],
            "clock": d["clock"],
            "occurred_at": d.get("occurred_at"),
            "team_abbr": d.get("team_abbr"),
            "primary_player": d.get("primary_player"),
            "category_code": d["category_code"],
            "subcategory_code": d["subcategory_code"],
            "incident_type": d["incident_type"],
            "incident_type_label": d.get("incident_type_label"),
            "severity": d["severity"],
            "event_status": d["event_status"],
            "is_breaking": bool(d["is_breaking"]),
            "verification_status": d["verification_status"],
            "ruling": d.get("ruling"),
            "summary": d.get("summary"),
            "description": d.get("description"),
            "absorption_count": d.get("absorption_count", 1),
            "evidence_count": d.get("evidence_count", 0),
        }

    breaking_rows = [dict(r) for r in rows if r["is_breaking"]]
    breaking_rows.sort(
        key=lambda d: (SEVERITY_ORDER.get(d["severity"], 0), d.get("updated_at") or "", d["incident_id"]),
        reverse=True,
    )
    game_list = sorted(
        games.values(),
        key=lambda g: (g["breaking"], g["incidents"], g["game_id"]),
        reverse=True,
    )

    summary: dict[str, Any] = {
        "generated_at": utc_now_iso(),
        "filters": {k: v for k, v in filters.items() if v not in (None, False, "")},
        "totals": totals,
        "by_category": sorted(by_category.values(), key=lambda x: (-x["count"], x["code"])),
        "by_subcategory": dict(sorted(by_subcategory.items(), key=lambda kv: (-kv[1], kv[0]))),
        "by_type": sorted(by_type.values(), key=lambda x: (-x["count"], x["code"])),
        "by_severity": dict(sorted(by_severity.items(), key=lambda kv: (-SEVERITY_ORDER.get(kv[0], 0), kv[0]))),
        "by_status": dict(sorted(by_status.items())),
        "by_verification": dict(sorted(by_verification.items())),
        "by_team": dict(sorted(by_team.items(), key=lambda kv: (-kv[1], kv[0]))),
        "top_players": [
            {"player": k, "count": v}
            for k, v in sorted(by_player.items(), key=lambda kv: (-kv[1], kv[0]))[:top_n]
        ],
        "breaking_incidents": [incident_brief(d) for d in breaking_rows[:top_n]],
        "recent_incidents": [incident_brief(dict(r)) for r in rows[:top_n]],
        "games": game_list[:top_n * 5],
    }
    summary["text"] = render_markdown(summary)
    return summary


def render_markdown(summary: dict[str, Any]) -> str:
    t = summary["totals"]
    lines = [
        "# PBP-Unrecorded Events Summary",
        "",
        f"Generated: {summary['generated_at']}",
    ]
    if summary.get("filters"):
        lines.append("Filters: `" + json.dumps(summary["filters"], ensure_ascii=False) + "`")
    lines.extend([
        "",
        "## Totals",
        f"- Incidents: **{t['incidents']}** (breaking: **{t['breaking']}**, games: **{t['games']}**, evidence rows: **{t['evidence']}**)",
        f"- Status: open={t.get('open', 0)}, monitoring={t.get('monitoring', 0)}, "
        f"resolved={t.get('resolved', 0)}, dismissed={t.get('dismissed', 0)}",
        "",
        "## Categories",
    ])
    if summary["by_category"]:
        lines.append("| Category | Count |")
        lines.append("|---|---:|")
        for c in summary["by_category"]:
            lines.append(f"| {c['label']} (`{c['code']}`) | {c['count']} |")
    else:
        lines.append("_No incidents matched._")
    if summary["by_severity"]:
        lines.extend(["", "## Severity", ", ".join(f"{k}={v}" for k, v in summary["by_severity"].items())])
    if summary["by_type"]:
        lines.extend(["", "## Top Types"])
        for ty in summary["by_type"][:10]:
            lines.append(f"- `{ty['code']}` ({ty['label']}): {ty['count']}")

    if summary["breaking_incidents"]:
        lines.extend(["", "## Breaking / High-Attention Incidents"])
        for inc in summary["breaking_incidents"]:
            when = f"Q{inc['period']} {inc['clock']}" if inc.get("period") is not None else (inc.get("occurred_at") or "?")
            lines.append(
                f"- **#{inc['incident_id']}** [{inc['game_id']}] {when} — "
                f"`{inc['incident_type']}` ({inc['severity']}, {inc['event_status']}, "
                f"{inc['verification_status']}): {inc.get('summary') or inc.get('description')}"
            )
    if summary["top_players"]:
        lines.extend(["", "## Top Players"])
        for p in summary["top_players"]:
            lines.append(f"- {p['player']}: {p['count']}")
    if summary["games"]:
        lines.extend(["", "## Games"])
        for g in summary["games"][:10]:
            lines.append(
                f"- {g['game_id']} {g['matchup']} ({g.get('game_date') or 'n/a'}): "
                f"{g['incidents']} incidents, {g['breaking']} breaking, {g['open']} open"
            )
    return "\n".join(lines)


def persist_summary(conn: sqlite3.Connection, *, scope: str, scope_key: str | None,
                    summary: dict[str, Any]) -> int:
    cur = conn.execute(
        """
        INSERT INTO incident_summaries(scope, scope_key, incident_count, summary_text, summary_json)
        VALUES (?, ?, ?, ?, ?)
        """,
        (
            scope, scope_key, summary["totals"]["incidents"],
            summary["text"], json.dumps(summary, ensure_ascii=False),
        ),
    )
    conn.commit()
    return int(cur.lastrowid)
