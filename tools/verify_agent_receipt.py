#!/usr/bin/env python3
"""Verify a Cloud MCP receipt read offline using the demo verifier."""
from pathlib import Path
import runpy
import sys

if __name__ == "__main__":
    demo = Path(__file__).resolve().parents[1] / "demo"
    sys.path.insert(0, str(demo))
    runpy.run_path(str(demo / "verify_agent_receipt.py"), run_name="__main__")
