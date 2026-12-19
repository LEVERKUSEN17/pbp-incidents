"""Breaking-event intake, classification, absorption/merge and digest summary.

Input JSON contract is documented in schemas/breaking_event.schema.json and
README.md. The top-level payload may be:
  - a single event object
  - an array of event objects
  - {"events": [...]} (optionally with batch metadata)

Classification is validated against taxonomy.json. Duplicate or corroborating
reports are absorbed (merged) into an existing incident using source_key or a
stable fingerprint, evidence is deduplicated, verification/severity are combined,
and every incoming payload is audited in incident_ingestions.
"""

from __future__ import annotations

import json
import sqlite3
from typing import Any

from .db import open_db, upsert_game
from .taxonomy import Taxonomy, TaxonomyError, load_taxonomy
from .util import (
    auto_summary,
    compute_evidence_hash,
    compute_fingerprint,
    dumps_json,
    utc_now_iso,
)

SEVERITY_RANK = {"info": 0, "low": 1, "medium": 2, "high": 3, "critical": 4}
CONFIDENCE_RANK = {"low": 1, "medium": 2, "high": 3}
VERIFICATION_RANK = {"rejected": 0, "unverified": 1, "corroborated": 2, "official": 3}
RULINGS = {"CC", "IC", "CNC", "INC"}


class ValidationError(ValueError):
    pass


def _as_int(value: Any, field: str) -> int | None:
    if value is None or value == "":
        return None
    if isinstance(value, bool):
        raise ValidationError(f"{field} must be an integer, not boolean")
    try:
        return int(value)
    except (TypeError, ValueError) as exc:
        raise ValidationError(f"{field} must be an integer") from exc


def _as_bool(value: Any, default: bool = False) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return value != 0
    text = str(value).strip().lower()
    if text in {"1", "true", "yes", "y", "on"}:
        return True
    if text in {"0", "false", "no", "n", "off"}:
        return False
    raise ValidationError(f"Invalid boolean value: {value!r}")


def extract_events(payload: Any) -> list[dict[str, Any]]:
    if isinstance(payload, list):
        events = payload
    elif isinstance(payload, dict) and isinstance(payload.get("events"), list):
        events = payload["events"]
    elif isinstance(payload, dict):
        events = [payload]
    else:
        raise ValidationError("Payload must be a JSON object, array, or {\"events\": [...]}")
    if not events:
        raise ValidationError("No events found in payload")
    for idx, item in enumerate(events):
        if not isinstance(item, dict):
            raise ValidationError(f"Event at index {idx} is not an object")
    return events


def _classify(taxonomy: Taxonomy, raw: dict[str, Any]):
    cls = raw.get("classification")
    if cls is None:
        legacy_type = raw.get("incident_type") or raw.get("type")
        if not legacy_type:
            raise ValidationError("classification is required (classification.type)")
        cls = {
            "type": legacy_type,
            "category": raw.get("category"),
            "subcategory": raw.get("subcategory"),
        }
    try:
        return taxonomy.validate_classification(cls)
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc


def normalize_event(raw: dict[str, Any], taxonomy: Taxonomy) -> dict[str, Any]:
    if not isinstance(raw, dict):
        raise ValidationError("Event must be an object")

    game_in = raw.get("game") if isinstance(raw.get("game"), dict) else {}
    game_id = raw.get("game_id") or game_in.get("game_id") or game_in.get("id")
    if not game_id:
        raise ValidationError("game_id is required (or game.game_id)")
    game_id = str(game_id)

    type_info = _classify(taxonomy, raw)

    description = raw.get("description") or raw.get("text")
    if not description or not str(description).strip():
        raise ValidationError("description is required")
    description = str(description).strip()

    occurred = raw.get("occurred") if isinstance(raw.get("occurred"), dict) else {}
    period_raw = occurred.get("period") if "period" in occurred else raw.get("period")
    period = _as_int(period_raw, "period")
    clock = occurred.get("clock") if "clock" in occurred else raw.get("clock")
    clock = str(clock).strip() if clock not in (None, "") else None
    wallclock = occurred.get("wallclock") if "wallclock" in occurred else raw.get("wallclock")
    wallclock = str(wallclock).strip() if wallclock not in (None, "") else None
    occurred_at = (
        occurred.get("occurred_at")
        or raw.get("occurred_at")
        or wallclock
    )
    occurred_at = str(occurred_at).strip() if occurred_at not in (None, "") else None

    team_abbr = raw.get("team_abbr") or raw.get("team") or occurred.get("team_abbr")
    team_abbr = str(team_abbr).strip().upper() if team_abbr not in (None, "") else None

    players = raw.get("players") if isinstance(raw.get("players"), dict) else {}
    primary_player = players.get("primary") or raw.get("primary_player") or raw.get("player")
    opponent = players.get("opponent") or raw.get("opponent")
    primary_player = str(primary_player).strip() if primary_player not in (None, "") else None
    opponent = str(opponent).strip() if opponent not in (None, "") else None
    involved = players.get("involved") if "involved" in players else raw.get("players_involved")
    if involved is None:
        players_involved = None
    elif isinstance(involved, list):
        players_involved = json.dumps(involved, ensure_ascii=False)
    else:
        players_involved = str(involved)

    official = raw.get("official")
    official = str(official).strip() if official not in (None, "") else None

    assessment = raw.get("assessment") if isinstance(raw.get("assessment"), dict) else {}
    whistle_called = _as_bool(
        assessment.get("whistle_called", raw.get("whistle_called")), default=False
    )
    ruling = assessment.get("ruling") if "ruling" in assessment else raw.get("ruling")
    if ruling not in (None, ""):
        ruling = str(ruling).strip().upper()
        if ruling not in RULINGS:
            raise ValidationError(f"assessment.ruling must be one of {sorted(RULINGS)}")
    else:
        ruling = None
    rule_reference = (
        assessment.get("rule_reference")
        if "rule_reference" in assessment
        else raw.get("rule_reference")
    )
    rule_reference = str(rule_reference).strip() if rule_reference not in (None, "") else None

    severity_raw = assessment.get("severity") if "severity" in assessment else raw.get("severity")
    severity_explicit = severity_raw not in (None, "")
    try:
        severity = taxonomy.validate_severity(severity_raw, default=type_info.default_severity)
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc

    impact = assessment.get("impact") if "impact" in assessment else raw.get("impact")
    impact = str(impact).strip() if impact not in (None, "") else None
    call_type = raw.get("call_type") or assessment.get("call_type")
    call_type = str(call_type).strip() if call_type not in (None, "") else None
    difficulty = raw.get("difficulty") or assessment.get("difficulty")
    difficulty = str(difficulty).strip() if difficulty not in (None, "") else None

    summary = raw.get("summary")
    if summary in (None, ""):
        summary = auto_summary(
            type_info.label, description, team_abbr=team_abbr,
            primary_player=primary_player, period=period, clock=clock,
        )
    else:
        summary = str(summary).strip()

    notes = raw.get("notes")
    notes = str(notes).strip() if notes not in (None, "") else None

    if "is_breaking" in raw and raw.get("is_breaking") is not None:
        is_breaking = _as_bool(raw.get("is_breaking"), default=type_info.breaking_default)
        is_breaking_explicit = True
    else:
        is_breaking = type_info.breaking_default
        is_breaking_explicit = False

    status_raw = raw.get("event_status") if "event_status" in raw else raw.get("status")
    status_explicit = status_raw not in (None, "")
    try:
        event_status = taxonomy.validate_status(status_raw, default="open")
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc

    source_in = raw.get("source") if isinstance(raw.get("source"), dict) else {}
    source_type_raw = source_in.get("source_type") or raw.get("source_type") or "manual"
    try:
        source_type = taxonomy.validate_source_type(source_type_raw, default="manual")
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc
    source_url = source_in.get("url") or raw.get("source_url")
    source_url = str(source_url).strip() if source_url not in (None, "") else None
    source_published_at = source_in.get("published_at") or raw.get("source_published_at")
    source_published_at = (
        str(source_published_at).strip() if source_published_at not in (None, "") else None
    )

    confidence_raw = raw.get("confidence") if "confidence" in raw else source_in.get("confidence")
    confidence_explicit = confidence_raw not in (None, "")
    try:
        confidence = taxonomy.validate_confidence(confidence_raw)
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc

    verification_raw = (
        raw.get("verification_status")
        if "verification_status" in raw
        else source_in.get("verification_status")
    )
    verification_explicit = verification_raw not in (None, "")
    try:
        verification_status = taxonomy.validate_verification(verification_raw, default="unverified")
    except TaxonomyError as exc:
        raise ValidationError(str(exc)) from exc

    context = raw.get("context") if isinstance(raw.get("context"), dict) else {}
    score_away = _as_int(context.get("score_away", raw.get("score_away")), "score_away")
    score_home = _as_int(context.get("score_home", raw.get("score_home")), "score_home")
    possession_team = (
        context.get("possession_team")
        or raw.get("possession_team")
        or occurred.get("possession_team")
    )
    possession_team = (
        str(possession_team).strip().upper() if possession_team not in (None, "") else None
    )

    video_url = raw.get("video_url") or source_in.get("video_url")
    video_url = str(video_url).strip() if video_url not in (None, "") else None
    video_start = raw.get("video_start") or source_in.get("video_start")
    video_end = raw.get("video_end") or source_in.get("video_end")

    tags = raw.get("tags", [])
    if tags is None:
        tags = []
    if isinstance(tags, str):
        tags = [tags]
    if not isinstance(tags, list) or not all(isinstance(t, str) for t in tags):
        raise ValidationError("tags must be an array of strings")
    tags = list(dict.fromkeys(t.strip() for t in tags if t.strip()))

    event_key = raw.get("event_key")
    event_key = str(event_key).strip() if event_key not in (None, "") else None
    source_key = raw.get("source_key") or event_key
    source_key = str(source_key).strip() if source_key not in (None, "") else None

    raw_evidence = raw.get("evidence", [])
    if raw_evidence is None:
        raw_evidence = []
    if not isinstance(raw_evidence, list):
        raise ValidationError("evidence must be an array")
    evidence_list: list[dict[str, Any]] = []
    for idx, ev in enumerate(raw_evidence):
        if not isinstance(ev, dict):
            raise ValidationError(f"evidence[{idx}] must be an object")
        try:
            ev_source_type = taxonomy.validate_source_type(
                ev.get("source_type"), default=source_type
            )
            ev_credibility = taxonomy.validate_confidence(
                ev.get("credibility") if "credibility" in ev else ev.get("confidence")
            )
        except TaxonomyError as exc:
            raise ValidationError(f"evidence[{idx}]: {exc}") from exc
        ev_url = ev.get("url")
        ev_title = ev.get("title")
        ev_publisher = ev.get("publisher")
        ev_author = ev.get("author")
        ev_published_at = ev.get("published_at")
        ev_quote = ev.get("quote")
        ev_video_url = ev.get("video_url")
        ev_video_start = ev.get("video_start")
        ev_video_end = ev.get("video_end")
        ev_notes = ev.get("notes")
        ev_dict = {
            "source_type": ev_source_type,
            "url": str(ev_url).strip() if ev_url not in (None, "") else None,
            "title": str(ev_title).strip() if ev_title not in (None, "") else None,
            "publisher": str(ev_publisher).strip() if ev_publisher not in (None, "") else None,
            "author": str(ev_author).strip() if ev_author not in (None, "") else None,
            "published_at": str(ev_published_at).strip() if ev_published_at not in (None, "") else None,
            "quote": str(ev_quote).strip() if ev_quote not in (None, "") else None,
            "video_url": str(ev_video_url).strip() if ev_video_url not in (None, "") else None,
            "video_start": str(ev_video_start).strip() if ev_video_start not in (None, "") else None,
            "video_end": str(ev_video_end).strip() if ev_video_end not in (None, "") else None,
            "credibility": ev_credibility,
            "is_primary": 1 if _as_bool(ev.get("is_primary"), default=False) else 0,
            "notes": str(ev_notes).strip() if ev_notes not in (None, "") else None,
        }
        ev_dict["content_hash"] = compute_evidence_hash(
            source_type=ev_dict["source_type"], url=ev_dict["url"],
            video_url=ev_dict["video_url"], video_start=ev_dict["video_start"],
            video_end=ev_dict["video_end"], quote=ev_dict["quote"],
            title=ev_dict["title"], publisher=ev_dict["publisher"],
        )
        evidence_list.append(ev_dict)

    # Auto-create primary evidence from the primary source if no evidence rows provided.
    if not evidence_list and (source_url or video_url or source_type != "manual"):
        ev_dict = {
            "source_type": source_type,
            "url": source_url,
            "title": None,
            "publisher": None,
            "author": None,
            "published_at": source_published_at,
            "quote": None,
            "video_url": video_url,
            "video_start": video_start,
            "video_end": video_end,
            "credibility": confidence,
            "is_primary": 1,
            "notes": "Auto-created from primary source fields",
        }
        ev_dict["content_hash"] = compute_evidence_hash(
            source_type=ev_dict["source_type"], url=ev_dict["url"],
            video_url=ev_dict["video_url"], video_start=ev_dict["video_start"],
            video_end=ev_dict["video_end"], quote=None, title=None, publisher=None,
        )
        evidence_list.append(ev_dict)

    game_data = dict(game_in)
    game_data["game_id"] = game_id
    for key in (
        "league", "season", "game_date", "date", "home_team", "home_abbr",
        "away_team", "away_abbr", "home_score", "away_score", "status",
        "venue", "espn_event_id", "external_ids", "external_ids_json",
        "source_url", "notes",
    ):
        if raw.get(key) is not None:
            game_data[key] = raw.get(key)
    if not game_data.get("league"):
        game_data["league"] = "NBA"

    fingerprint = compute_fingerprint(
        game_id=game_id, period=period, clock=clock, incident_type=type_info.code,
        primary_player=primary_player, description=description, wallclock=wallclock,
    )

    return {
        "event_key": event_key,
        "source_key": source_key,
        "fingerprint": fingerprint,
        "game_id": game_id,
        "game": game_data,
        "period": period,
        "clock": clock,
        "wallclock": wallclock,
        "occurred_at": occurred_at,
        "team_abbr": team_abbr,
        "primary_player": primary_player,
        "opponent": opponent,
        "players_involved": players_involved,
        "official": official,
        "category_code": type_info.category_code,
        "subcategory_code": type_info.subcategory_code,
        "incident_type": type_info.code,
        "incident_type_label": type_info.label,
        "call_type": call_type,
        "difficulty": difficulty,
        "whistle_called": int(whistle_called),
        "ruling": ruling,
        "rule_reference": rule_reference,
        "impact": impact,
        "description": description,
        "summary": summary,
        "notes": notes,
        "severity": severity,
        "severity_explicit": severity_explicit,
        "event_status": event_status,
        "status_explicit": status_explicit,
        "is_breaking": int(is_breaking),
        "is_breaking_explicit": is_breaking_explicit,
        "score_away": score_away,
        "score_home": score_home,
        "possession_team": possession_team,
        "source_type": source_type,
        "source_url": source_url,
        "source_published_at": source_published_at,
        "confidence": confidence,
        "confidence_explicit": confidence_explicit,
        "verification_status": verification_status,
        "verification_explicit": verification_explicit,
        "video_url": video_url,
        "video_start": str(video_start).strip() if video_start not in (None, "") else None,
        "video_end": str(video_end).strip() if video_end not in (None, "") else None,
        "tags": tags,
        "tags_json": json.dumps(tags, ensure_ascii=False),
        "evidence": evidence_list,
        "raw_json": json.dumps(raw, ensure_ascii=False),
    }


def _insert_evidence(conn: sqlite3.Connection, incident_id: int, evidence: list[dict[str, Any]],
                     *, default_primary: bool = False) -> int:
    existing_hashes = {
        row[0]
        for row in conn.execute(
            "SELECT content_hash FROM incident_evidence WHERE incident_id = ? AND content_hash IS NOT NULL",
            (incident_id,),
        )
    }
    existing_count = conn.execute(
        "SELECT COUNT(*) FROM incident_evidence WHERE incident_id = ?", (incident_id,)
    ).fetchone()[0]
    added = 0
    for ev in evidence:
        if ev["content_hash"] in existing_hashes:
            continue
        is_primary = 1 if ev.get("is_primary") else (1 if default_primary and existing_count == 0 else 0)
        conn.execute(
            """
            INSERT INTO incident_evidence(
              incident_id, source_type, url, title, publisher, author,
              published_at, quote, video_url, video_start, video_end,
              credibility, is_primary, content_hash, notes
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            """,
            (
                incident_id, ev["source_type"], ev["url"], ev["title"], ev["publisher"],
                ev["author"], ev["published_at"], ev["quote"], ev["video_url"],
                ev["video_start"], ev["video_end"], ev["credibility"], is_primary,
                ev["content_hash"], ev["notes"],
            ),
        )
        existing_hashes.add(ev["content_hash"])
        existing_count += 1
        added += 1
    return added


def _log_ingestion(conn: sqlite3.Connection, incident_id: int | None, event_key: str | None,
                   action: str, payload: dict, result: dict, error: str | None = None) -> None:
    conn.execute(
        """
        INSERT INTO incident_ingestions(incident_id, event_key, action, payload_json, result_json, error)
        VALUES (?, ?, ?, ?, ?, ?)
        """,
        (
            incident_id, event_key, action,
            json.dumps(payload, ensure_ascii=False),
            json.dumps(result, ensure_ascii=False), error,
        ),
    )


def _merge_tags(existing_json: str | None, incoming_tags: list[str]) -> str:
    try:
        existing = json.loads(existing_json) if existing_json else []
        if not isinstance(existing, list):
            existing = []
    except (TypeError, ValueError):
        existing = []
    merged = list(dict.fromkeys([*(str(t) for t in existing), *incoming_tags]))
    return json.dumps(merged, ensure_ascii=False)


def _insert_new_incident(conn: sqlite3.Connection, norm: dict[str, Any]) -> int:
    upsert_game(conn, norm["game"])
    cur = conn.execute(
        """
        INSERT INTO unrecorded_events(
          source_key, fingerprint, game_id, period, clock, wallclock, occurred_at,
          team_abbr, primary_player, opponent, players_involved, official,
          category_code, subcategory_code, incident_type, call_type, difficulty,
          whistle_called, ruling, rule_reference, impact, description, summary,
          severity, event_status, is_breaking, score_away, score_home, possession_team,
          source_type, source_url, source_published_at, confidence, verification_status,
          video_url, video_start, video_end, notes, tags_json, raw_json, absorption_count
        ) VALUES (
          ?, ?, ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?,
          ?, ?, ?, ?, ?, 1
        )
        """,
        (
            norm["source_key"], norm["fingerprint"], norm["game_id"], norm["period"],
            norm["clock"], norm["wallclock"], norm["occurred_at"], norm["team_abbr"],
            norm["primary_player"], norm["opponent"], norm["players_involved"],
            norm["official"], norm["category_code"], norm["subcategory_code"],
            norm["incident_type"], norm["call_type"], norm["difficulty"],
            norm["whistle_called"], norm["ruling"], norm["rule_reference"],
            norm["impact"], norm["description"], norm["summary"], norm["severity"],
            norm["event_status"], norm["is_breaking"], norm["score_away"],
            norm["score_home"], norm["possession_team"], norm["source_type"],
            norm["source_url"], norm["source_published_at"], norm["confidence"],
            norm["verification_status"], norm["video_url"], norm["video_start"],
            norm["video_end"], norm["notes"], norm["tags_json"], norm["raw_json"],
        ),
    )
    incident_id = cur.lastrowid
    _insert_evidence(conn, incident_id, norm["evidence"], default_primary=True)
    return incident_id


def _absorb_into_existing(conn: sqlite3.Connection, existing: sqlite3.Row,
                          norm: dict[str, Any]) -> tuple[list[str], int]:
    changed: list[str] = []
    updates: dict[str, Any] = {}

    # Core factual fields: incoming non-null values update the incident.
    for field in (
        "period", "clock", "wallclock", "occurred_at", "team_abbr",
        "primary_player", "opponent", "players_involved", "official",
        "category_code", "subcategory_code", "incident_type", "call_type",
        "difficulty", "ruling", "rule_reference", "impact", "description",
        "summary", "notes", "score_away", "score_home", "possession_team",
        "video_url", "video_start", "video_end",
    ):
        incoming = norm.get(field)
        if incoming is not None and existing[field] != incoming:
            updates[field] = incoming

    # Preserve first primary source fields; new sources go to evidence.
    for field in ("source_type", "source_url", "source_published_at"):
        incoming = norm.get(field)
        if existing[field] in (None, "") and incoming not in (None, ""):
            updates[field] = incoming

    # Severity: keep the highest severity seen (explicit or taxonomy default).
    incoming_sev = norm["severity"]
    if SEVERITY_RANK.get(incoming_sev, 0) > SEVERITY_RANK.get(existing["severity"] or "medium", 2):
        updates["severity"] = incoming_sev

    # Status: explicit incoming wins; otherwise keep existing.
    if norm["status_explicit"] and norm["event_status"] != existing["event_status"]:
        updates["event_status"] = norm["event_status"]

    # Breaking: sticky OR.
    if norm["is_breaking"] and not existing["is_breaking"]:
        updates["is_breaking"] = 1

    # Confidence: take max of provided values.
    if norm["confidence"]:
        existing_conf = existing["confidence"] or "low"
        if CONFIDENCE_RANK.get(norm["confidence"], 0) > CONFIDENCE_RANK.get(existing_conf, 0):
            updates["confidence"] = norm["confidence"]

    # Tags union.
    merged_tags_json = _merge_tags(existing["tags_json"], norm["tags"])
    if merged_tags_json != (existing["tags_json"] or "[]"):
        updates["tags_json"] = merged_tags_json

    # Evidence: insert new evidence, plus auto-primary evidence if source changed.
    incoming_evidence = list(norm["evidence"])
    # If the incoming source is different from the existing primary and not already
    # in evidence, add it as a corroborating evidence row.
    if norm["source_url"] or norm["video_url"] or norm["source_type"] != "manual":
        source_hash = compute_evidence_hash(
            source_type=norm["source_type"], url=norm["source_url"],
            video_url=norm["video_url"], video_start=norm["video_start"],
            video_end=norm["video_end"], quote=None, title=None, publisher=None,
        )
        existing_hashes = {
            r[0] for r in conn.execute(
                "SELECT content_hash FROM incident_evidence WHERE incident_id=? AND content_hash IS NOT NULL",
                (existing["incident_id"],),
            )
        }
        source_already_in_incoming = any(
            ev["source_type"] == norm["source_type"]
            and ev.get("url") == norm["source_url"]
            and ev.get("video_url") == norm["video_url"]
            for ev in incoming_evidence
        )
        if source_hash not in existing_hashes and not source_already_in_incoming and not any(
            ev["content_hash"] == source_hash for ev in incoming_evidence
        ):
            incoming_evidence.append({
                "source_type": norm["source_type"], "url": norm["source_url"],
                "title": None, "publisher": None, "author": None,
                "published_at": norm["source_published_at"], "quote": None,
                "video_url": norm["video_url"], "video_start": norm["video_start"],
                "video_end": norm["video_end"], "credibility": norm["confidence"],
                "is_primary": 0, "content_hash": source_hash,
                "notes": "Auto-created from absorbed primary source",
            })
    evidence_added = _insert_evidence(conn, existing["incident_id"], incoming_evidence)

    # Verification: combine highest status; a distinct new source corroborates unverified.
    cur_ver = existing["verification_status"] or "unverified"
    new_ver = cur_ver
    if norm["verification_explicit"]:
        if VERIFICATION_RANK[norm["verification_status"]] > VERIFICATION_RANK.get(cur_ver, 1):
            new_ver = norm["verification_status"]
    if evidence_added > 0 and cur_ver == "unverified" and new_ver == "unverified":
        new_ver = "corroborated"
    if new_ver != cur_ver:
        updates["verification_status"] = new_ver

    updates["absorption_count"] = int(existing["absorption_count"] or 1) + 1

    for field, value in updates.items():
        if existing[field] != value:
            changed.append(field)
    if not updates:
        return [], evidence_added

    set_clause = ", ".join(f"{field} = ?" for field in updates)
    params = list(updates.values()) + [existing["incident_id"]]
    conn.execute(
        f"UPDATE unrecorded_events SET {set_clause}, updated_at = datetime('now') WHERE incident_id = ?",
        params,
    )
    return changed, evidence_added


def ingest_payload(conn: sqlite3.Connection, payload: Any, taxonomy: Taxonomy | None = None) -> dict[str, Any]:
    tax = taxonomy or load_taxonomy()
    events = extract_events(payload)
    results: list[dict[str, Any]] = []

    for idx, raw in enumerate(events):
        event_key = raw.get("event_key") if isinstance(raw, dict) else None
        try:
            norm = normalize_event(raw, tax)
            existing = None
            if norm["source_key"]:
                existing = conn.execute(
                    "SELECT * FROM unrecorded_events WHERE source_key = ?", (norm["source_key"],)
                ).fetchone()
            if existing is None and norm["fingerprint"]:
                existing = conn.execute(
                    "SELECT * FROM unrecorded_events WHERE fingerprint = ? ORDER BY incident_id LIMIT 1",
                    (norm["fingerprint"],),
                ).fetchone()

            if existing is None:
                incident_id = _insert_new_incident(conn, norm)
                result = {
                    "index": idx,
                    "action": "created",
                    "incident_id": incident_id,
                    "game_id": norm["game_id"],
                    "event_key": norm["event_key"],
                    "fingerprint": norm["fingerprint"],
                    "category": norm["category_code"],
                    "subcategory": norm["subcategory_code"],
                    "type": norm["incident_type"],
                    "severity": norm["severity"],
                    "is_breaking": bool(norm["is_breaking"]),
                    "event_status": norm["event_status"],
                    "verification_status": norm["verification_status"],
                    "summary": norm["summary"],
                    "evidence_added": len(norm["evidence"]),
                }
                _log_ingestion(conn, incident_id, norm["event_key"], "created", raw, result)
            else:
                incident_id = existing["incident_id"]
                key = norm["event_key"] or norm["source_key"]
                duplicate_ingest = None
                if key:
                    duplicate_ingest = conn.execute(
                        "SELECT ingest_id FROM incident_ingestions "
                        "WHERE incident_id = ? AND event_key = ? AND payload_json = ?",
                        (incident_id, key, json.dumps(raw, ensure_ascii=False)),
                    ).fetchone()
                if duplicate_ingest is not None or (
                    norm["source_key"] and existing["source_key"] == norm["source_key"]
                    and existing["raw_json"] == norm["raw_json"]
                ):
                    action = "duplicate"
                    changed: list[str] = []
                    evidence_added = 0
                else:
                    changed, evidence_added = _absorb_into_existing(conn, existing, norm)
                    action = "absorbed" if (changed or evidence_added) else "duplicate"
                updated = conn.execute(
                    "SELECT incident_id, game_id, category_code, subcategory_code, incident_type, "
                    "severity, is_breaking, event_status, verification_status, summary, absorption_count "
                    "FROM unrecorded_events WHERE incident_id = ?",
                    (incident_id,),
                ).fetchone()
                result = {
                    "index": idx,
                    "action": action,
                    "incident_id": incident_id,
                    "game_id": updated["game_id"],
                    "event_key": norm["event_key"],
                    "fingerprint": norm["fingerprint"],
                    "category": updated["category_code"],
                    "subcategory": updated["subcategory_code"],
                    "type": updated["incident_type"],
                    "severity": updated["severity"],
                    "is_breaking": bool(updated["is_breaking"]),
                    "event_status": updated["event_status"],
                    "verification_status": updated["verification_status"],
                    "summary": updated["summary"],
                    "changed_fields": changed,
                    "evidence_added": evidence_added,
                    "absorption_count": updated["absorption_count"],
                }
                _log_ingestion(conn, incident_id, norm["event_key"], action, raw, result)
            conn.commit()
            results.append(result)
        except ValidationError as exc:
            conn.rollback()
            error = str(exc)
            result = {
                "index": idx, "action": "rejected", "incident_id": None,
                "event_key": event_key, "error": error,
            }
            try:
                _log_ingestion(conn, None, str(event_key) if event_key is not None else None,
                               "rejected", raw if isinstance(raw, dict) else {"value": raw}, result, error)
                conn.commit()
            except sqlite3.Error:
                conn.rollback()
            results.append(result)
        except sqlite3.Error as exc:
            conn.rollback()
            error = f"database error: {exc}"
            result = {
                "index": idx, "action": "rejected", "incident_id": None,
                "event_key": event_key, "error": error,
            }
            try:
                _log_ingestion(conn, None, str(event_key) if event_key is not None else None,
                               "rejected", raw if isinstance(raw, dict) else {"value": raw}, result, error)
                conn.commit()
            except sqlite3.Error:
                conn.rollback()
            results.append(result)

    digest = build_ingest_digest(results, len(events))
    return {
        "schema_version": "1.0",
        "generated_at": utc_now_iso(),
        "totals": digest["totals"],
        "by_category": digest["by_category"],
        "by_type": digest["by_type"],
        "by_severity": digest["by_severity"],
        "results": results,
        "digest": {
            "text": digest["text"],
            "summary": digest["summary"],
        },
    }


def build_ingest_digest(results: list[dict[str, Any]], received: int) -> dict[str, Any]:
    totals = {
        "received": received,
        "created": 0,
        "absorbed": 0,
        "duplicate": 0,
        "rejected": 0,
        "breaking": 0,
    }
    by_category: dict[str, int] = {}
    by_type: dict[str, int] = {}
    by_severity: dict[str, int] = {}
    incident_ids: list[int] = []
    latest_by_incident: dict[int, dict[str, Any]] = {}

    for r in results:
        action = r.get("action", "rejected")
        if action in totals:
            totals[action] += 1
        if r.get("incident_id"):
            incident_ids.append(r["incident_id"])
            latest_by_incident[r["incident_id"]] = r

    for r in latest_by_incident.values():
        if r.get("is_breaking"):
            totals["breaking"] += 1
        if r.get("category"):
            by_category[r["category"]] = by_category.get(r["category"], 0) + 1
        if r.get("type"):
            by_type[r["type"]] = by_type.get(r["type"], 0) + 1
        if r.get("severity"):
            by_severity[r["severity"]] = by_severity.get(r["severity"], 0) + 1
    totals["affected_incidents"] = len(set(incident_ids))

    summary = {
        "totals": totals,
        "by_category": by_category,
        "by_type": by_type,
        "by_severity": by_severity,
        "incident_ids": sorted(set(incident_ids)),
    }

    lines = [
        f"Breaking-event intake: received={received}, created={totals['created']}, "
        f"absorbed={totals['absorbed']}, duplicate={totals['duplicate']}, "
        f"rejected={totals['rejected']}, affected_incidents={totals['affected_incidents']}, "
        f"breaking={totals['breaking']}",
    ]
    if by_category:
        lines.append(
            "By category (unique affected incidents): "
            + ", ".join(f"{k}={v}" for k, v in sorted(by_category.items()))
        )
    if by_severity:
        lines.append(
            "By severity (unique affected incidents): "
            + ", ".join(f"{k}={v}" for k, v in sorted(by_severity.items()))
        )
    breaking_items = [
        r for r in latest_by_incident.values()
        if r.get("is_breaking") and r.get("action") != "rejected"
    ]
    if breaking_items:
        lines.append("Breaking items:")
        for r in breaking_items[:10]:
            lines.append(
                f"  - #{r.get('incident_id')} [{r.get('game_id')}] "
                f"{r.get('type')} ({r.get('severity')}) — {r.get('summary', '')}"
            )
        if len(breaking_items) > 10:
            lines.append(f"  ... and {len(breaking_items) - 10} more")
    rejected = [r for r in results if r.get("action") == "rejected"]
    if rejected:
        lines.append("Rejected items:")
        for r in rejected[:10]:
            lines.append(f"  - index {r.get('index')}: {r.get('error')}")
    return {"totals": totals, "by_category": by_category, "by_type": by_type,
            "by_severity": by_severity, "summary": summary, "text": "\n".join(lines)}
