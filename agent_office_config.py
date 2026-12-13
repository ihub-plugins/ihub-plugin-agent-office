"""Persisted options for the Agent Office ihub plugin.

Stored as JSON in the host config directory (``<IHUB_CONFIG_DIR>/agent-office.json``),
matching the convention used by other ihub plugins (e.g. ``weather.json``).
"""

from __future__ import annotations

import json
import os
import pathlib
import re
from typing import Any

CONFIG_NAME = "agent-office.json"

DEFAULT_OPTIONS: dict[str, Any] = {
    "mode": "office",
    "dim": "3d",
    "scene": "office",
    "quality": "medium",
    "demo": False,
    "showDone": True,
    "hideAfter": "6h",
    "text": True,
    "remote": False,
    "agents": [],
    "showSub": True,
    "showIdle": True,
    "side": False,
    "sideV": 2,
    "lang": "auto",
    "cleared": {},
    "approvalAfterSec": 90,
}

ALLOWED_KEYS = frozenset(DEFAULT_OPTIONS.keys())


def config_dir() -> pathlib.Path:
    """Host config root: ``IHUB_SETTINGS_FILE`` parent > ``IHUB_CONFIG_DIR`` > ``~/.ihub``."""
    explicit = os.environ.get("IHUB_SETTINGS_FILE", "").strip()
    if explicit:
        return pathlib.Path(explicit).expanduser().parent
    raw = os.environ.get("IHUB_CONFIG_DIR", "").strip()
    if raw:
        return pathlib.Path(raw).expanduser()
    return pathlib.Path.home() / ".ihub"


def config_path() -> pathlib.Path:
    return config_dir() / CONFIG_NAME


_THEME_RE = re.compile(r"^\s*theme\s*:\s*[\"']?(dark|light)[\"']?\s*(?:#.*)?$", re.IGNORECASE)
_THEME_CACHE: tuple[str, int, int, str] | None = None


def host_theme() -> str:
    """Read ihub's active wall theme (``dark`` | ``light``) from ``wall.yaml``."""
    global _THEME_CACHE
    wall = config_dir() / "wall.yaml"
    try:
        st = wall.stat()
    except OSError:
        return "dark"
    key = (str(wall), int(st.st_mtime * 1000), st.st_size)
    if _THEME_CACHE is not None and _THEME_CACHE[:3] == key:
        return _THEME_CACHE[3]
    found = "dark"
    try:
        for line in wall.read_text(encoding="utf-8", errors="ignore").splitlines():
            m = _THEME_RE.match(line)
            if m:
                found = m.group(1).lower()
                break
    except OSError:
        found = "dark"
    _THEME_CACHE = (*key, found)
    return found


def load_options() -> dict[str, Any]:
    """Load options merged over defaults; fail-closed on ``text`` if the file is unreadable/corrupt."""
    path = config_path()
    if not path.is_file():
        return dict(DEFAULT_OPTIONS)
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        # Fail closed on text privacy if config exists but cannot be parsed.
        return {**DEFAULT_OPTIONS, "text": False}
    if not isinstance(raw, dict):
        return {**DEFAULT_OPTIONS, "text": False}
    merged = dict(DEFAULT_OPTIONS)
    for key in ALLOWED_KEYS:
        if key in raw:
            merged[key] = raw[key]
    return merged


def save_options(patch: dict[str, Any]) -> dict[str, Any]:
    """Validate and persist a partial options update."""
    current = load_options()
    for key, value in patch.items():
        if key not in ALLOWED_KEYS:
            continue
        if key in ("demo", "showDone", "text", "remote", "showSub", "showIdle", "side"):
            if isinstance(value, bool):
                current[key] = value
        elif key == "mode" and value in ("office", "list"):
            current[key] = value
        elif key == "dim" and value in ("2d", "iso", "3d"):
            current[key] = value
        elif key == "scene" and value in ("office", "station", "cafe", "castle", "pirate", "graveyard"):
            current[key] = value
        elif key == "quality" and value in ("low", "medium", "high"):
            current[key] = value
        elif key == "hideAfter" and value in ("1h", "6h", "24h", "never"):
            current[key] = value
        elif key == "agents" and isinstance(value, list):
            current[key] = [str(x) for x in value if isinstance(x, str)]
        elif key == "cleared" and isinstance(value, dict):
            current[key] = {str(k): v for k, v in value.items() if isinstance(v, (int, float))}
        elif key == "lang" and isinstance(value, str):
            current[key] = value
        elif key in ("sideV", "approvalAfterSec") and isinstance(value, (int, float)) and not isinstance(value, bool):
            current[key] = int(value)

    path = config_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(current, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    tmp.replace(path)
    return current
