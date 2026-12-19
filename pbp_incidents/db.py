"""SQLite schema management and migrations."""

from __future__ import annotations

import json
import sqlite3
from pathlib import Path
from typing import Any

from .taxonomy import TAXONOMY_PATH, Taxonomy, load_taxonomy
from .util import auto_summary, compute_evidence_hash, compute_fingerprint, utc_now_iso

BASE_DIR = Path(__file__).resolve().parent.parent
DEFAULT_DB = BASE_DIR / "pbp_incidents.db"
SCHEMA_PATH = BASE_DIR / "schema.sql"


def table_exists(conn: sqlite3.Connection, table: str) -> bool:
    return conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (table,)
    ).fetchone() is not None


def table_columns(conn: sqlite3.Connection, table: str) -> set[str]:
    return {row[1] for row in conn.execute(f"PRAGMA table_info({table})")}


def add_column_if_missing(conn: sqlite3.Connection, table: str, column: str, ddl: str) -> None:
    if table_exists(conn, table) and column not in table_columns(conn, table):
        conn.execute(f"ALTER TABLE {table} ADD COLUMN {column} {ddl}")


def canonicalize_legacy_type(
    taxonomy: Taxonomy,
    old_type: str | None,
    call_type: str | None = None,
    ruling: str | None = None,
) -> str:
    """Map v2 incident_type values into the v3 dotted taxonomy."""
    old = (old_type or "").strip()
    if old in taxonomy.types:
        return old
    ct = (call_type or "").lower()
    if ct:
        if "foul" in ct:
            return "officiating.uncalled_foul"
        if any(w in ct for w in ("violation", "out-of-bounds", "stoppage", "travel", "carry", "lane", "inbound")):
            return "officiating.uncalled_violation"
        if "technical" in ct or "flagrant" in ct:
            return "officiating.missed_technical"
    resolved = taxonomy.resolve_type(old)
    if resolved:
        return resolved
    if (ruling or "").upper() == "INC":
        return "officiating.incorrect_non_call"
    if (ruling or "").upper() == "CNC":
        return "officiating.correct_non_call"
    return "other.misc"


def sync_taxonomy(conn: sqlite3.Connection, taxonomy: Taxonomy | None = None) -> None:
    tax = taxonomy or load_taxonomy()
    for cat_code, cat in tax.categories.items():
        conn.execute(
            """
            INSERT INTO event_categories(code, label, description)
            VALUES (?, ?, ?)
            ON CONFLICT(code) DO UPDATE SET
              label = excluded.label,
              description = excluded.description
            """,
            (cat.code, cat.label, cat.description),
        )
    # Deactivate removed types rather than deleting referenced rows.
    conn.execute("UPDATE incident_types SET active = 0")
    for code, info in tax.types.items():
        conn.execute(
            """
            INSERT INTO incident_types(
              code, category_code, subcategory_code, label, description,
              default_severity, breaking_default, pbp_recorded, active
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)
            ON CONFLICT(code) DO UPDATE SET
              category_code = excluded.category_code,
              subcategory_code = excluded.subcategory_code,
              label = excluded.label,
              description = excluded.description,
              default_severity = excluded.default_severity,
              breaking_default = excluded.breaking_default,
              pbp_recorded = excluded.pbp_recorded,
              active = 1
            """,
            (
                info.code, info.category_code, info.subcategory_code,
                info.label, info.description, info.default_severity,
                int(info.breaking_default), int(info.pbp_recorded),
            ),
        )
    conn.execute(
        """
        INSERT INTO meta(key, value) VALUES('schema_version', '3')
        ON CONFLICT(key) DO UPDATE SET value = excluded.value
        """
    )
    conn.execute(
        """
        INSERT INTO meta(key, value) VALUES('taxonomy_version', ?)
        ON CONFLICT(key) DO UPDATE SET value = excluded.value
        """,
        (tax.version,),
    )
    conn.execute(
        """
        INSERT INTO meta(key, value) VALUES(
          'focus', 'PBP-unrecorded events: classification, breaking-event ingestion, evidence, summaries'
        )
        ON CONFLICT(key) DO UPDATE SET value = excluded.value
        """
    )


def _migrate_v2_to_v3(conn: sqlite3.Connection, taxonomy: Taxonomy) -> None:
    """Upgrade an existing schema v2 database in place without losing incidents."""
    # 1) Add all new columns first (must exist before schema.sql creates indexes/views).
    for column, ddl in (
        ("fingerprint", "TEXT"),
        ("occurred_at", "TEXT"),
        ("category_code", "TEXT NOT NULL DEFAULT 'other'"),
        ("subcategory_code", "TEXT NOT NULL DEFAULT 'misc'"),
        ("impact", "TEXT"),
        ("summary", "TEXT"),
        ("severity", "TEXT NOT NULL DEFAULT 'medium'"),
        ("event_status", "TEXT NOT NULL DEFAULT 'open'"),
        ("is_breaking", "INTEGER NOT NULL DEFAULT 0"),
        ("tags_json", "TEXT"),
        ("absorption_count", "INTEGER NOT NULL DEFAULT 1"),
    ):
        add_column_if_missing(conn, "unrecorded_events", column, ddl)

    for column, ddl in (
        ("category_code", "TEXT"),
        ("subcategory_code", "TEXT"),
        ("default_severity", "TEXT NOT NULL DEFAULT 'medium'"),
        ("breaking_default", "INTEGER NOT NULL DEFAULT 0"),
        ("pbp_recorded", "INTEGER NOT NULL DEFAULT 0"),
        ("active", "INTEGER NOT NULL DEFAULT 1"),
    ):
        add_column_if_missing(conn, "incident_types", column, ddl)

    add_column_if_missing(conn, "games", "espn_event_id", "TEXT")
    add_column_if_missing(conn, "games", "external_ids_json", "TEXT")

    add_column_if_missing(conn, "incident_evidence", "credibility", "TEXT")
    add_column_if_missing(conn, "incident_evidence", "is_primary", "INTEGER NOT NULL DEFAULT 0")
    add_column_if_missing(conn, "incident_evidence", "content_hash", "TEXT")

    add_column_if_missing(conn, "l2m_reports", "called_skipped", "INTEGER NOT NULL DEFAULT 0")
    add_column_if_missing(conn, "l2m_reports", "unknown_rating", "INTEGER NOT NULL DEFAULT 0")

    # 2) Run schema.sql (creates new tables, indexes, view, seeds taxonomy).
    conn.executescript(SCHEMA_PATH.read_text())
    sync_taxonomy(conn, taxonomy)

    # 3) Remap legacy incident_type values and fill new classification columns.
    rows = conn.execute(
        "SELECT incident_id, incident_type, call_type, ruling, source_type, description, "
        "game_id, period, clock, primary_player, wallclock, fingerprint, summary, severity, event_status "
        "FROM unrecorded_events"
    ).fetchall()
    for row in rows:
        old_type = row["incident_type"]
        canonical = canonicalize_legacy_type(taxonomy, old_type, row["call_type"], row["ruling"])
        info = taxonomy.types.get(canonical) or taxonomy.types["other.misc"]
        source_type = row["source_type"] or ""
        ruling = (row["ruling"] or "").upper()
        severity = row["severity"]
        status = row["event_status"]
        if source_type == "l2m_report" or ruling in {"CNC", "INC"}:
            severity = "medium" if ruling == "INC" else "info"
            status = "resolved"
        elif severity == "medium" and info.default_severity != "medium":
            severity = info.default_severity
        summary = row["summary"] or auto_summary(
            info.label, row["description"] or "", team_abbr=None,
            primary_player=row["primary_player"], period=row["period"], clock=row["clock"],
        )
        fingerprint = row["fingerprint"] or compute_fingerprint(
            game_id=row["game_id"], period=row["period"], clock=row["clock"],
            incident_type=canonical, primary_player=row["primary_player"],
            description=row["description"], wallclock=row["wallclock"],
        )
        conn.execute(
            """
            UPDATE unrecorded_events SET
              incident_type = ?, category_code = ?, subcategory_code = ?,
              severity = ?, event_status = ?, summary = ?, fingerprint = ?,
              updated_at = COALESCE(updated_at, datetime('now'))
            WHERE incident_id = ?
            """,
            (
                info.code, info.category_code, info.subcategory_code,
                severity, status, summary, fingerprint, row["incident_id"],
            ),
        )

    # Remove obsolete legacy type rows that are no longer referenced.
    canonical_codes = list(taxonomy.types.keys())
    placeholders = ",".join("?" for _ in canonical_codes)
    conn.execute(
        f"DELETE FROM incident_types WHERE code NOT IN ({placeholders})",
        canonical_codes,
    )

    # 4) Backfill primary evidence rows for incidents that have none.
    incidents_without_evidence = conn.execute(
        """
        SELECT e.* FROM unrecorded_events e
        WHERE NOT EXISTS (
          SELECT 1 FROM incident_evidence ev WHERE ev.incident_id = e.incident_id
        )
        """
    ).fetchall()
    for e in incidents_without_evidence:
        content_hash = compute_evidence_hash(
            source_type=e["source_type"], url=e["source_url"], video_url=e["video_url"],
            video_start=e["video_start"], video_end=e["video_end"], quote=None,
            title=None, publisher=None,
        )
        conn.execute(
            """
            INSERT INTO incident_evidence(
              incident_id, source_type, url, video_url, video_start, video_end,
              credibility, is_primary, content_hash, notes
            ) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
            """,
            (
                e["incident_id"], e["source_type"], e["source_url"], e["video_url"],
                e["video_start"], e["video_end"], e["confidence"], content_hash,
                "Backfilled from primary incident fields during v2->v3 migration",
            ),
        )

    conn.execute("PRAGMA user_version = 3")
    sync_taxonomy(conn, taxonomy)


def ensure_schema(conn: sqlite3.Connection, taxonomy: Taxonomy | None = None) -> None:
    tax = taxonomy or load_taxonomy()
    if not table_exists(conn, "unrecorded_events"):
        conn.executescript(SCHEMA_PATH.read_text())
        sync_taxonomy(conn, tax)
        conn.commit()
        return
    if "category_code" not in table_columns(conn, "unrecorded_events"):
        _migrate_v2_to_v3(conn, tax)
    else:
        conn.executescript(SCHEMA_PATH.read_text())
        sync_taxonomy(conn, tax)
    conn.commit()


def open_db(path: str | Path | None = None, taxonomy: Taxonomy | None = None) -> sqlite3.Connection:
    db_path = Path(path) if path else DEFAULT_DB
    if str(db_path) != ":memory:":
        db_path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(str(db_path))
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA foreign_keys = ON")
    conn.execute("PRAGMA busy_timeout = 5000")
    ensure_schema(conn, taxonomy)
    return conn


def upsert_game(conn: sqlite3.Connection, data: dict[str, Any]) -> None:
    game_id = data.get("game_id") or data.get("gameId") or data.get("id")
    if not game_id:
        return
    external_ids = data.get("external_ids_json")
    if external_ids is None and isinstance(data.get("external_ids"), (dict, list)):
        external_ids = json.dumps(data["external_ids"], ensure_ascii=False)
    conn.execute(
        """
        INSERT INTO games(
          game_id, league, season, game_date, home_team, home_abbr,
          away_team, away_abbr, home_score, away_score, status, venue,
          espn_event_id, external_ids_json, source_url, notes, updated_at
        ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now'))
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
          espn_event_id = COALESCE(excluded.espn_event_id, games.espn_event_id),
          external_ids_json = COALESCE(excluded.external_ids_json, games.external_ids_json),
          source_url = COALESCE(excluded.source_url, games.source_url),
          notes = COALESCE(excluded.notes, games.notes),
          updated_at = datetime('now')
        """,
        (
            str(game_id), data.get("league") or "NBA", data.get("season"),
            data.get("game_date") or data.get("date"), data.get("home_team"),
            data.get("home_abbr"), data.get("away_team"), data.get("away_abbr"),
            data.get("home_score"), data.get("away_score"), data.get("status"),
            data.get("venue"), data.get("espn_event_id"), external_ids,
            data.get("source_url"), data.get("notes"),
        ),
    )
