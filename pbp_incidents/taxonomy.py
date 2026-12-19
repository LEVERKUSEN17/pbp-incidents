"""Shared taxonomy loading and classification validation.

taxonomy.json is the single source of truth for:
- category / subcategory / type codes (precise classification)
- legacy alias -> canonical type mapping
- allowed enum levels for severity, verification, confidence, status, source_type
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from functools import lru_cache
from pathlib import Path
from typing import Any

BASE_DIR = Path(__file__).resolve().parent.parent
TAXONOMY_PATH = BASE_DIR / "taxonomy.json"


@dataclass(frozen=True)
class TypeInfo:
    code: str
    category_code: str
    subcategory_code: str
    label: str
    description: str | None
    default_severity: str
    breaking_default: bool
    pbp_recorded: bool


@dataclass(frozen=True)
class CategoryInfo:
    code: str
    label: str
    description: str | None
    subcategories: tuple[str, ...]


class TaxonomyError(ValueError):
    pass


class Taxonomy:
    def __init__(self, data: dict[str, Any]):
        self.version = str(data.get("version", "1.0"))
        self.severity_levels = tuple(data.get("severity_levels", ["info", "low", "medium", "high", "critical"]))
        self.verification_levels = tuple(data.get("verification_levels", ["unverified", "corroborated", "official", "rejected"]))
        self.confidence_levels = tuple(data.get("confidence_levels", ["low", "medium", "high"]))
        self.status_levels = tuple(data.get("status_levels", ["open", "monitoring", "resolved", "dismissed"]))
        self.source_types = tuple(data.get("source_types", ["manual", "other"]))
        self.legacy_aliases: dict[str, str] = dict(data.get("legacy_aliases", {}))

        self.categories: dict[str, CategoryInfo] = {}
        self.types: dict[str, TypeInfo] = {}
        self.subcategories: dict[tuple[str, str], str] = {}

        for cat in data.get("categories", []):
            cat_code = cat["code"]
            sub_codes: list[str] = []
            for sub in cat.get("subcategories", []):
                sub_code = sub["code"]
                sub_codes.append(sub_code)
                self.subcategories[(cat_code, sub_code)] = sub.get("label", sub_code)
                for t in sub.get("types", []):
                    info = TypeInfo(
                        code=t["code"],
                        category_code=cat_code,
                        subcategory_code=sub_code,
                        label=t.get("label", t["code"]),
                        description=t.get("description"),
                        default_severity=t.get("default_severity", "medium"),
                        breaking_default=bool(t.get("breaking_default", False)),
                        pbp_recorded=bool(t.get("pbp_recorded", False)),
                    )
                    if info.code in self.types:
                        raise TaxonomyError(f"Duplicate type code: {info.code}")
                    self.types[info.code] = info
            self.categories[cat_code] = CategoryInfo(
                code=cat_code,
                label=cat.get("label", cat_code),
                description=cat.get("description"),
                subcategories=tuple(sub_codes),
            )

        self._aliases = dict(self.legacy_aliases)
        # Allow lower-case lookups for robustness while preserving canonical codes.
        self._type_lookup = {code.lower(): code for code in self.types}

    def resolve_type(self, value: str | None) -> str | None:
        if not value:
            return None
        raw = str(value).strip()
        if raw in self.types:
            return raw
        if raw in self._aliases:
            return self._aliases[raw]
        lowered = raw.lower()
        if lowered in self._type_lookup:
            return self._type_lookup[lowered]
        # Case-insensitive legacy aliases
        for alias, canonical in self._aliases.items():
            if alias.lower() == lowered:
                return canonical
        return None

    def type_info(self, code_or_alias: str) -> TypeInfo:
        resolved = self.resolve_type(code_or_alias)
        if not resolved:
            raise TaxonomyError(f"Unknown event type: {code_or_alias}")
        return self.types[resolved]

    def validate_classification(self, value: Any) -> TypeInfo:
        """Validate classification JSON and return the canonical TypeInfo.

        Accepts either:
          - string: "officiating.uncalled_foul"
          - dict: {"category": "...", "subcategory": "...", "type": "...", "pbp_recorded": false}
        If category/subcategory are omitted, they are derived from the type.
        If provided, they must match the taxonomy exactly.
        """
        if isinstance(value, str):
            return self.type_info(value)
        if not isinstance(value, dict):
            raise TaxonomyError("classification must be an object or type code string")

        type_raw = value.get("type") or value.get("code") or value.get("incident_type")
        if not type_raw:
            raise TaxonomyError("classification.type is required")
        canonical = self.resolve_type(str(type_raw))
        if not canonical:
            raise TaxonomyError(f"Unknown classification.type: {type_raw}")
        info = self.types[canonical]

        category = value.get("category") or value.get("category_code")
        if category is not None and str(category) != info.category_code:
            raise TaxonomyError(
                f"classification.category {category!r} does not match type {info.code} "
                f"(expected {info.category_code!r})"
            )
        subcategory = value.get("subcategory") or value.get("subcategory_code")
        if subcategory is not None and str(subcategory) != info.subcategory_code:
            raise TaxonomyError(
                f"classification.subcategory {subcategory!r} does not match type {info.code} "
                f"(expected {info.subcategory_code!r})"
            )
        if value.get("pbp_recorded") is True or info.pbp_recorded:
            raise TaxonomyError(
                "Only PBP-unrecorded events are supported (classification.pbp_recorded must be false)"
            )
        return info

    def validate_enum(self, name: str, value: str | None, allowed: tuple[str, ...], default: str | None = None) -> str | None:
        if value is None or value == "":
            return default
        normalized = str(value).strip().lower()
        if normalized not in allowed:
            raise TaxonomyError(f"Invalid {name}: {value!r}; allowed: {', '.join(allowed)}")
        return normalized

    def validate_severity(self, value: str | None, default: str | None = None) -> str:
        return self.validate_enum("severity", value, self.severity_levels, default or "medium")  # type: ignore[return-value]

    def validate_verification(self, value: str | None, default: str = "unverified") -> str:
        return self.validate_enum("verification_status", value, self.verification_levels, default)  # type: ignore[return-value]

    def validate_confidence(self, value: str | None) -> str | None:
        return self.validate_enum("confidence", value, self.confidence_levels)

    def validate_status(self, value: str | None, default: str = "open") -> str:
        return self.validate_enum("event_status", value, self.status_levels, default)  # type: ignore[return-value]

    def validate_source_type(self, value: str | None, default: str = "manual") -> str:
        return self.validate_enum("source_type", value, self.source_types, default)  # type: ignore[return-value]


@lru_cache(maxsize=4)
def load_taxonomy(path: str | None = None) -> Taxonomy:
    p = Path(path) if path else TAXONOMY_PATH
    return Taxonomy(json.loads(p.read_text(encoding="utf-8")))
