#!/usr/bin/env python3
"""Unified Python CLI entrypoint for the PBP-unrecorded events database."""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from pbp_incidents.cli import main  # noqa: E402

if __name__ == "__main__":
    raise SystemExit(main())
