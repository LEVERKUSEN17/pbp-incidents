#!/usr/bin/env python3
"""Backward-compatible entrypoint for the NBA L2M scraper.

Usage: python3 l2m_scraper.py [--db path] sync --season 2026-27
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from pbp_incidents.l2m import main  # noqa: E402

if __name__ == "__main__":
    raise SystemExit(main())
