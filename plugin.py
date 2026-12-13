"""Agent Office adapter (third-party ihub plugin).

Replicates magpie-agent-office inside ihub:
- Reads local session files of Claude Code, Codex, DeepSeek Harness, Gemini CLI,
  Qwen Code, Pi, omp, GitHub Copilot CLI, Kimi Code, Grok Build, Qoder,
  WorkBuddy, and CodeBuddy incrementally.
- Serves the full 3D/ISO/2D office and grouped workbench panel.
- Exposes a live wall card tile, an MCP tool, and CLI subcommands.
"""

from __future__ import annotations

import importlib.util
import json
import mimetypes
import os
import pathlib
import re
import shlex
import subprocess
import sys
import time
from typing import Any

from fastapi import Body
from fastapi.responses import FileResponse, JSONResponse

from ihub.plugin_api import ToolError, clip, ok, translator

_HERE = pathlib.Path(__file__).resolve().parent
_PANEL_DIR = _HERE / "panel"
_ICONS_DIR = _PANEL_DIR / "icons"


def _load_impl(name: str):
    """Load a sibling helper module by path so hot reloads never reuse stale code."""
    spec = importlib.util.spec_from_file_location(f"ihub_plugin_{name}", _HERE / f"{name}.py")
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


_READERS = _load_impl("agent_office_readers")
# Make sure sibling helpers pick up the freshly loaded modules on hot reload.
sys.modules["agent_office_readers"] = _READERS
_SQLITE = _load_impl("agent_office_sqlite")
sys.modules["agent_office_sqlite"] = _SQLITE
_SCAN = _load_impl("agent_office_scan")
_CFG = _load_impl("agent_office_config")

t = translator("agent-office")

_SCANNER = _SCAN.Scanner(days=2.0, max_sessions=40)

_ASSET_TYPES = {
    ".js": "text/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".svg": "image/svg+xml",
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".webp": "image/webp",
    ".woff2": "font/woff2",
    ".html": "text/html; charset=utf-8",
}

_ALLOWED_ASSETS = frozenset({
    "style.css",
    "ihub-bridge.js",
    "agents.js",
    "model.js",
    "icons.js",
    "scene.js",
    "three.min.js",
    "scene3d.js",
    "app.js",
    "icon.svg",
})


_AGENT_NAMES = {
    "antigravity": "Antigravity",
    "cindy": "Cindy",
    "hermes": "Hermes",
    "claude": "Claude Code",
    "codex": "Codex",
    "dsh": "DSH",
    "gemini": "Gemini CLI",
    "qwen": "Qwen Code",
    "kimi": "Kimi Code",
    "grok": "Grok",
    "copilot": "Copilot",
    "pi": "Pi",
    "omp": "omp",
    "qoder": "Qoder",
    "qoder-cn": "Qoder",
    "workbuddy": "WorkBuddy",
    "codebuddy": "CodeBuddy",
}


def _agent_label(agent_id: str) -> str:
    key = (agent_id or "").strip().lower()
    if not key:
        return ""
    return _AGENT_NAMES.get(key, key[:1].upper() + key[1:])


def _classify(sessions: list[dict[str, Any]], now_ms: int) -> tuple[int, int, int]:
    """Count (need_you, working, done) using the same phase buckets as the workbench."""
    need = work = done = 0
    for s in sessions:
        phase = s.get("phase") or "done"
        if phase in ("approval", "ask", "error"):
            need += 1
        elif phase in ("thinking", "tool"):
            # If untouched for over 20m, treat as done/stale in the compact summary.
            updated = max(int(s.get("updated") or 0), int(s.get("touched") or 0))
            if updated and (now_ms - updated) > 20 * 60 * 1000:
                done += 1
            else:
                work += 1
        else:
            done += 1
    return need, work, done


def _get_snapshot(*, hours: float = 48.0, private: bool = False, max_sessions: int = 40) -> dict[str, Any]:
    opts = _CFG.load_options()
    show_text = (not private) and (opts.get("text") is not False)
    days = max(1.0 / 24.0, float(hours) / 24.0)
    return _SCANNER.snapshot(text=show_text, days=days, max_sessions=int(max_sessions))


# ---------------------------------------------------------------- wall card


HERO = """<!doctype html><meta charset="utf-8">
<style>
  :root { color-scheme: dark light; }
  * { box-sizing: border-box; }
  body {
    margin: 0; padding: 2px 1px 0; color: #e6e8ea; background: transparent;
    font: 12px/1.35 system-ui, -apple-system, "PingFang SC", sans-serif;
    -webkit-font-smoothing: antialiased; overflow: hidden;
    display: flex; flex-direction: column; height: 100vh; justify-content: space-between;
  }
  body.light { color: #14181d; }
  .counts { display: flex; align-items: baseline; gap: 14px; }
  .stat { display: flex; align-items: baseline; gap: 5px; }
  .dot { width: 7px; height: 7px; border-radius: 50%; display: inline-block; align-self: center; }
  .dot.need { background: #a855f7; }
  .dot.work { background: #3b82f6; }
  .dot.done { background: #22c55e; }
  .num { font-size: 24px; font-weight: 400; letter-spacing: -0.5px; font-variant-numeric: tabular-nums; }
  .lbl { font-size: 11px; color: #93a0ad; }
  body.light .lbl, body.light .sub { color: #5c6773; }
  .list { display: flex; flex-direction: column; gap: 3px; margin-top: 4px; overflow: hidden; }
  .row { display: flex; align-items: center; gap: 6px; font-size: 11.5px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pill { font-size: 10px; padding: 1px 5px; border-radius: 99px; background: rgba(148,163,184,.16); color: inherit; flex: 0 0 auto; }
  .pill.need { background: rgba(168,85,247,.22); color: #c084fc; }
  .pill.work { background: rgba(59,130,246,.22); color: #60a5fa; }
  .title { overflow: hidden; text-overflow: ellipsis; color: inherit; opacity: .9; }
  .sub { font-size: 11.5px; color: #93a0ad; }
</style>
<div class="counts">
  <div class="stat"><i class="dot need"></i><span class="num" id="nNeed">0</span><span class="lbl" id="lNeed"></span></div>
  <div class="stat"><i class="dot work"></i><span class="num" id="nWork">0</span><span class="lbl" id="lWork"></span></div>
  <div class="stat"><i class="dot done"></i><span class="num" id="nDone">0</span><span class="lbl" id="lDone"></span></div>
</div>
<div class="list" id="list"></div>
<script>
  const $ = (id) => document.getElementById(id)
  const paint = (msg) => {
    const d = msg.data || {}
    document.body.classList.toggle('light', msg.theme === 'light')
    const L = d.labels || {}
    $('nNeed').textContent = String(d.need ?? 0)
    $('nWork').textContent = String(d.work ?? 0)
    $('nDone').textContent = String(d.done ?? 0)
    $('lNeed').textContent = L.need || 'Need'
    $('lWork').textContent = L.work || 'Working'
    $('lDone').textContent = L.done || 'Done'
    const list = $('list')
    list.innerHTML = ''
    const items = Array.isArray(d.items) ? d.items : []
    if (!items.length) {
      const p = document.createElement('div')
      p.className = 'sub'
      p.textContent = L.quiet || ''
      list.append(p)
      return
    }
    for (const it of items.slice(0, 3)) {
      const row = document.createElement('div')
      row.className = 'row'
      const pill = document.createElement('span')
      pill.className = 'pill ' + (it.bucket || '')
      pill.textContent = it.agent || ''
      const title = document.createElement('span')
      title.className = 'title'
      title.textContent = it.title || ''
      row.append(pill, title)
      list.append(row)
    }
  }
  addEventListener('message', (event) => {
    const msg = event.data
    if (!msg || msg.type !== 'ihub:cell') return
    paint(msg)
  })
</script>
"""


def _status() -> str:
    now_ms = int(time.time() * 1000)
    snap = _get_snapshot(hours=24.0, max_sessions=40)
    sessions = snap.get("sessions") or []
    if not sessions:
        return t("status.empty")
    need, work, done = _classify(sessions, now_ms)
    return t("status.active", need=need, work=work, done=done)


def _tiles() -> list[dict[str, Any]]:
    return [
        {
            "id": "agent-office.live",
            "zone": "status",
            "order": 55,
            "title": t("tile.title"),
            "source": "agent-office:live",
            "stale_after": 60,
            "refresh": 15,
            "href": "/?tool=agent-office",
            "group": "agent-office",
            "critical": False,
            "enabled": True,
            "params": {},
            "fetch": _fetch_tiles,
            "span": "md",
            "page": 1,
        }
    ]


def _fetch_tiles(specs: list[dict[str, Any]]) -> dict[str, dict[str, Any]]:
    now_ms = int(time.time() * 1000)
    snap = _get_snapshot(hours=24.0, max_sessions=40)
    sessions = snap.get("sessions") or []
    need, work, done = _classify(sessions, now_ms)
    summary = t("tile.summary", need=need, work=work, done=done) if sessions else t("tile.empty")
    detail = [
        {
            "text": t(
                "tile.detail.row",
                agent=_agent_label(s.get("agent") or ""),
                phase=s.get("phase") or "done",
                title=clip(s.get("title") or s.get("project") or s.get("session") or "", 48),
            )
        }
        for s in sessions[:4]
    ]
    hero_items = []
    for s in sessions[:3]:
        phase = s.get("phase") or "done"
        bucket = "need" if phase in ("approval", "ask", "error") else ("work" if phase in ("thinking", "tool") else "done")
        hero_items.append({
            "agent": _agent_label(s.get("agent") or ""),
            "bucket": bucket,
            "title": clip(s.get("title") or s.get("project") or s.get("session") or "", 42),
        })
    payload = ok(
        clip(summary, 80),
        detail=detail,
        updated_at=None,
        blocks=[
            {"label": t("tile.block.need"), "value": str(need)},
            {"label": t("tile.block.work"), "value": str(work)},
            {"label": t("tile.block.done"), "value": str(done)},
        ],
        embed={
            "html": HERO,
            "data": {
                "need": need,
                "work": work,
                "done": done,
                "items": hero_items,
                "labels": {
                    "need": t("hero.need"),
                    "work": t("hero.work"),
                    "done": t("hero.done"),
                    "quiet": t("hero.quiet"),
                },
            },
        },
    )
    return {spec["id"]: payload for spec in specs}


TOOL_META = {
    "ready": lambda: True,
    "status": _status,
    "tiles": _tiles,
}


# ---------------------------------------------------------------- HTTP routes


def _route_snapshot(hours: float = 48.0, private: bool = False, max_sessions: int = 40) -> dict[str, Any]:
    snap = _get_snapshot(hours=hours, private=private, max_sessions=max_sessions)
    snap["theme"] = _CFG.host_theme()
    return snap


def _route_options_get() -> dict[str, Any]:
    return {
        "ok": True,
        "options": _CFG.load_options(),
        "theme": _CFG.host_theme(),
        "path": str(_CFG.config_path()),
    }


def _route_options_save(payload: dict[str, Any] = Body(...)) -> dict[str, Any]:
    if not isinstance(payload, dict):
        raise ToolError(t("err.bad_options"))
    saved = _CFG.save_options(payload)
    return {"ok": True, "options": saved, "path": str(_CFG.config_path())}


_SAFE_SESSION_RE = re.compile(r"^[A-Za-z0-9._:/-]+$")

_GUI_APPS = {
    "antigravity": "Antigravity",
    "cursor": "Cursor",
    "zed": "Zed",
    "trae": "Trae",
    "kiro": "Kiro",
    "windsurf": "Windsurf",
}

_CLI_RESUME_ARGS: dict[str, tuple[str, ...]] = {
    "claude": ("claude", "--resume"),
    "codex": ("codex", "resume"),
    "opencode": ("opencode", "--session"),
    "gemini": ("gemini", "--resume"),
    "qwen": ("qwen", "--resume"),
    "pi": ("pi", "--session"),
    "copilot": ("copilot", "--resume"),
    "kimi": ("kimi", "--session"),
    "grok": ("grok", "--resume"),
    "omp": ("omp", "--resume"),
    "dsh": ("dsh", "--resume"),
    "hermes": ("hermes", "--resume"),
    "qoder": ("qoder", "--resume"),
    "qoder-cn": ("qoder", "--resume"),
    "workbuddy": ("workbuddy", "--resume"),
    "codebuddy": ("codebuddy", "--resume"),
}


def _open_url_or_app(args: list[str], agent: str) -> None:
    try:
        subprocess.Popen(
            args,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
    except OSError as exc:
        raise ToolError(t("err.open_failed", agent=agent, reason=str(exc)))


def _open_in_terminal(command: str, agent: str) -> None:
    if sys.platform == "darwin":
        escaped = command.replace("\\", "\\\\").replace('"', '\\"')
        script = f'tell application "Terminal"\nactivate\ndo script "{escaped}"\nend tell'
        _open_url_or_app(["osascript", "-e", script], agent)
        return
    raise ToolError(t("err.open_unsupported", agent=agent))


def _has_mac_app(app_name: str) -> bool:
    if sys.platform != "darwin":
        return False
    return (
        pathlib.Path(f"/Applications/{app_name}.app").is_dir()
        or (pathlib.Path.home() / "Applications" / f"{app_name}.app").is_dir()
    )


def _route_open(payload: dict[str, Any] = Body(...)) -> dict[str, Any]:
    if not isinstance(payload, dict):
        raise ToolError(t("err.open_bad_payload"))
    agent = str(payload.get("agent") or "").strip().lower()
    session = str(payload.get("session") or "").strip()
    cwd = str(payload.get("cwd") or "").strip()
    if not agent:
        raise ToolError(t("err.open_bad_payload"))

    valid_session = session if (session and _SAFE_SESSION_RE.match(session)) else ""
    valid_cwd = cwd if (cwd and os.path.isdir(cwd)) else ""

    # 1. Cindy deep link: cindy://session/<id> jumps directly to the conversation.
    if agent == "cindy":
        if valid_session:
            url = f"cindy://session/{valid_session}"
            if sys.platform == "darwin":
                _open_url_or_app(["open", url], agent)
            elif os.name == "nt":
                os.startfile(url)  # type: ignore[attr-defined]
            else:
                _open_url_or_app(["xdg-open", url], agent)
            return {"ok": True, "method": "deeplink", "target": url}
        if _has_mac_app("Cindy"):
            _open_url_or_app(["open", "-a", "Cindy"], agent)
            return {"ok": True, "method": "app", "target": "Cindy"}
        raise ToolError(t("err.open_unsupported", agent=agent))

    # 2. Hermes: activate Hermes.app on macOS if installed, else resume in terminal.
    if agent == "hermes" and _has_mac_app("Hermes"):
        _open_url_or_app(["open", "-a", "Hermes"], agent)
        return {"ok": True, "method": "app", "target": "Hermes"}

    # 3. GUI IDE agents: activate app (optionally opening the project folder).
    if agent in _GUI_APPS and sys.platform == "darwin":
        app_name = _GUI_APPS[agent]
        cmd = ["open", "-a", app_name]
        if valid_cwd:
            cmd.append(valid_cwd)
        _open_url_or_app(cmd, agent)
        return {"ok": True, "method": "app", "target": app_name}

    # 4. CLI coding agents: construct safe resume command and open in terminal.
    if agent in _CLI_RESUME_ARGS:
        base_cmd = list(_CLI_RESUME_ARGS[agent])
        sid = valid_session
        if agent == "dsh" and sid.startswith("session-"):
            sid = sid[len("session-") :]
        if sid:
            parts = base_cmd + [sid]
        else:
            parts = [base_cmd[0]]
        shell_cmd = " ".join(shlex.quote(p) for p in parts)
        if valid_cwd:
            shell_cmd = f"cd {shlex.quote(valid_cwd)} && {shell_cmd}"
        _open_in_terminal(shell_cmd, agent)
        return {"ok": True, "method": "terminal", "target": shell_cmd}

    raise ToolError(t("err.open_unsupported", agent=agent))


def _serve_safe(base_dir: pathlib.Path, name: str, allowlist: frozenset[str] | None = None):
    if not name or "/" in name or "\\" in name or ".." in name:
        return JSONResponse(status_code=404, content={"ok": False, "error": t("err.not_found", name=name)})
    if allowlist is not None and name not in allowlist:
        return JSONResponse(status_code=404, content={"ok": False, "error": t("err.not_found", name=name)})
    target = (base_dir / name).resolve()
    if base_dir.resolve() not in target.parents or not target.is_file():
        return JSONResponse(status_code=404, content={"ok": False, "error": t("err.not_found", name=name)})
    ext = target.suffix.lower()
    media_type = _ASSET_TYPES.get(ext) or mimetypes.guess_type(target.name)[0] or "application/octet-stream"
    return FileResponse(target, media_type=media_type)


def _route_asset(name: str):
    return _serve_safe(_PANEL_DIR, name, allowlist=_ALLOWED_ASSETS)


def _route_icon(name: str):
    return _serve_safe(_ICONS_DIR, name)


# ---------------------------------------------------------------- MCP face


def mcp_snapshot(hours: float = 48.0, private: bool = False, max_sessions: int = 40) -> dict[str, Any]:
    return _get_snapshot(hours=hours, private=private, max_sessions=max_sessions)


# ---------------------------------------------------------------- CLI face


def _cli_status(hours: float = 48.0, private: bool = False, max_sessions: int = 40, json_out: bool = False) -> int:
    snap = _get_snapshot(hours=hours, private=private, max_sessions=max_sessions)
    if json_out:
        print(json.dumps(snap, ensure_ascii=False, indent=2))
        return 0
    sessions = snap.get("sessions") or []
    if not sessions:
        print(t("cli.empty", hours=hours))
        return 0
    need, work, done = _classify(sessions, snap["written"])
    print(t("cli.header", count=len(sessions), need=need, work=work, done=done))
    for s in sessions:
        print(
            t(
                "cli.row",
                phase=str(s.get("phase") or "done").ljust(8),
                agent=_agent_label(str(s.get("agent") or "")).ljust(12),
                project=str(s.get("project") or "-").ljust(18),
                title=clip(s.get("title") or s.get("project") or s.get("session") or "", 56),
            )
        )
    return 0


def _cli_snapshot(hours: float = 48.0, private: bool = False, max_sessions: int = 200) -> int:
    snap = _get_snapshot(hours=hours, private=private, max_sessions=max_sessions)
    print(json.dumps(snap, ensure_ascii=False, indent=2))
    return 0
