"""Shared utility helpers."""

from __future__ import annotations

import hashlib
import json
import re
from datetime import datetime, timezone


def utc_now_iso() -> str:
    return datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def normalize_clock(value: str | None) -> str:
    if not value:
        return ""
    raw = str(value).strip()
    # normalize "1:25.8" -> "01:25.8"; keep OT/unknown values as-is
    match = re.match(r"^(\d{1,2}):(\d{2})(?:\.(\d+))?$", raw)
    if not match:
        return raw
    minutes, seconds, tenths = match.group(1), match.group(2), match.group(3)
    out = f"{int(minutes):02d}:{seconds}"
    if tenths:
        out += "." + tenths
    return out


def auto_summary(type_label: str, description: str, *, team_abbr: str | None = None,
                 primary_player: str | None = None, period: int | None = None,
                 clock: str | None = None) -> str:
    desc = re.sub(r"\s+", " ", (description or "").strip())
    prefix_parts = []
    if period is not None and clock:
        prefix_parts.append(f"Q{period} {clock}")
    elif clock:
        prefix_parts.append(clock)
    if team_abbr:
        prefix_parts.append(team_abbr)
    if primary_player:
        prefix_parts.append(primary_player)
    prefix = " ".join(prefix_parts)
    core = f"{type_label}: {desc}" if type_label and type_label not in desc else desc
    if prefix:
        core = f"[{prefix}] {core}"
    if len(core) > 280:
        core = core[:277].rstrip() + "..."
    return core


def compute_fingerprint(
    *,
    game_id: str | None,
    period: int | None,
    clock: str | None,
    incident_type: str | None,
    primary_player: str | None,
    description: str | None,
    wallclock: str | None = None,
) -> str:
    """Stable fingerprint used to absorb duplicate/corroborating reports."""
    parts = [
        (game_id or "").strip().lower(),
        str(period) if period is not None else "",
        normalize_clock(clock),
        (incident_type or "").strip().lower(),
        (primary_player or "").strip().lower(),
    ]
    if not (game_id and period is not None and clock and incident_type):
        parts.append(re.sub(r"\s+", " ", (description or "").strip().lower()))
        parts.append((wallclock or "").strip())
    return hashlib.sha256("|".join(parts).encode("utf-8")).hexdigest()


def compute_evidence_hash(
    *,
    source_type: str | None,
    url: str | None,
    video_url: str | None,
    video_start: str | None,
    video_end: str | None,
    quote: str | None,
    title: str | None,
    publisher: str | None,
) -> str:
    payload = [
        (source_type or "").strip().lower(),
        (url or "").strip(),
        (video_url or "").strip(),
        (video_start or "").strip(),
        (video_end or "").strip(),
        (quote or "").strip(),
        (title or "").strip(),
        (publisher or "").strip(),
    ]
    return hashlib.sha256(json.dumps(payload, ensure_ascii=False).encode("utf-8")).hexdigest()


def dumps_json(value) -> str:
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))
