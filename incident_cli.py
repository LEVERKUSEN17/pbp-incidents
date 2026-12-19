#!/usr/bin/env python3
"""Backward-compatible entrypoint for incident management commands.

All functionality lives in pbp_incidents.cli (also available via pbpctl.py).
"""

import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from pbp_incidents.cli import main  # noqa: E402

if __name__ == "__main__":
    raise SystemExit(main())
