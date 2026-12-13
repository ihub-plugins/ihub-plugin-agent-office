#!/usr/bin/env python3
"""Offline self-verification for ihub-plugin-agent-office.

Three layers, none of which needs the host or the network:

1. **manifest & locales** — schema 1, id/version/min_ihub as declared, every `@key` in
   `plugin.json` and every `t("...")` call site resolved in both catalogs, handler bindings real.
2. **panel assets** — the files the adapter is allowed to serve exist and are non-trivial.
3. **scanner smoke test** — a synthetic Claude Code transcript in a throwaway `CLAUDE_CONFIG_DIR`
   is discovered, parsed and sanitised (`text: false` drops prompts/replies).

Usage: `python3 scripts/verify.py`
"""

from __future__ import annotations

import importlib.util
import json
import os
import pathlib
import re
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parent.parent
CJK = re.compile(r"[\u4e00-\u9fff]")

#: Assets `plugin.py` serves through `_route_asset` / `_route_icon`. Keep in sync with `_ALLOWED_ASSETS`.
PANEL_ASSETS = (
    "index.html",
    "style.css",
    "ihub-bridge.js",
    "agents.js",
    "model.js",
    "icons.js",
    "scene.js",
    "scene3d.js",
    "three.min.js",
    "app.js",
    "icon.svg",
)


def _load_module(name: str, path: pathlib.Path):
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


def _check_manifest_and_locales() -> None:
    manifest = json.loads((ROOT / "plugin.json").read_text(encoding="utf-8"))
    assert manifest["schema"] == 1, "schema must be 1"
    assert manifest["id"] == "agent-office", "id mismatch"
    assert re.fullmatch(r"\d+\.\d+\.\d+", manifest["version"]), "version must be x.y.z"
    assert manifest["min_ihub"] == "0.1.0", "min_ihub must be 0.1.0"
    assert manifest["trust"] in {"full", "sandboxed", "prompt"}, "trust must be explicit"
    assert (manifest.get("presentation") or {}).get("panel") == "panel/index.html"

    en = json.loads((ROOT / "locales" / "en.json").read_text(encoding="utf-8"))
    zh = json.loads((ROOT / "locales" / "zh-CN.json").read_text(encoding="utf-8"))
    assert set(en) == set(zh), f"locale key mismatch: {sorted(set(en) ^ set(zh))}"
    assert len(en["name"]) <= 40, "name too long for the host"
    assert len(en["description"]) <= 120, "description too long for the host"
    assert CJK.search(zh["name"]) and not CJK.search(en["name"]), "name locales look swapped"

    def walk(node) -> None:
        if isinstance(node, str) and node.startswith("@"):
            key = node[1:]
            assert key in en, f"missing @{key} in en.json"
            assert key in zh, f"missing @{key} in zh-CN.json"
        elif isinstance(node, dict):
            for key, value in node.items():
                if key != "keywords":
                    walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)

    walk(manifest)

    sources = sorted(ROOT.glob("*.py"))
    for path in sources:
        for match in re.finditer(r'\bt\(\s*"([^"]+)"', path.read_text(encoding="utf-8")):
            key = match.group(1)
            assert key in en, f'{path.name}: missing t("{key}") in en.json'
            assert key in zh, f'{path.name}: missing t("{key}") in zh-CN.json'

    plugin_src = (ROOT / "plugin.py").read_text(encoding="utf-8")
    handlers: list[str] = [r["handler"] for r in manifest["faces"]["routes"]]
    handlers += [m["handler"] for m in manifest["faces"]["mcp"]]
    handlers += [c["handler"] for c in manifest["faces"]["cli"]["subcommands"]]
    for handler in handlers:
        assert re.search(rf"\bdef\s+{re.escape(handler)}\s*\(", plugin_src), f"missing def {handler}() in plugin.py"

    print(f"[OK] Manifest ({manifest['version']}), locales (100% parity), handler bindings")


def _check_sources() -> None:
    for path in sorted(ROOT.glob("*.py")):
        compile(path.read_text(encoding="utf-8"), str(path), "exec")
    print("[OK] All plugin modules compile")


def _check_panel() -> None:
    panel = ROOT / "panel"
    assert panel.is_dir(), "panel/ is missing"
    for name in PANEL_ASSETS:
        path = panel / name
        assert path.is_file() and path.stat().st_size > 100, f"missing or empty panel asset: {name}"
    icons = sorted((panel / "icons").iterdir())
    assert len(icons) >= 10, f"expected the agent icon set, found {len(icons)}"
    for icon in icons:
        assert icon.suffix.lower() in {".svg", ".png", ".jpg", ".jpeg", ".webp"}, f"unexpected icon {icon.name}"

    # The panel must work offline: no remote scripts, styles or fonts.
    for name in ("index.html", "app.js"):
        text = (panel / name).read_text(encoding="utf-8")
        remote = re.findall(r"""(?:src|href)\s*=\s*["']https?://[^"']+""", text) + re.findall(
            r"""(?:import|fetch)\s*\(?\s*["']https?://""", text
        )
        assert not remote, f"{name} pulls remote assets: {remote}"

    print(f"[OK] Panel assets offline-safe ({len(PANEL_ASSETS)} files, {len(icons)} agent icons)")


def _check_scanner() -> None:
    """One synthetic Claude Code session, through the real scanner — and with text redacted."""
    scan = _load_module("verify_agent_office_scan", ROOT / "agent_office_scan.py")

    now_ms = int(time.time() * 1000)
    stamp = time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(now_ms / 1000)) + "Z"
    base = {"sessionId": "verify-session", "cwd": "/tmp/verify-project", "timestamp": stamp}
    lines = [
        {**base, "type": "user", "message": {"role": "user", "content": "please review the diff"}},
        {
            **base,
            "type": "assistant",
            "message": {
                "role": "assistant",
                "model": "claude-sonnet-4-5",
                "id": "msg_verify_1",
                "usage": {"input_tokens": 1200, "cache_read_input_tokens": 800, "output_tokens": 300},
                "content": [{"type": "text", "text": "Looking at the diff now."}],
            },
        },
        {
            **base,
            "type": "assistant",
            "message": {
                "role": "assistant",
                "model": "claude-sonnet-4-5",
                "id": "msg_verify_2",
                "usage": {"input_tokens": 1500, "output_tokens": 120},
                "content": [
                    {"type": "tool_use", "id": "toolu_verify_1", "name": "Read", "input": {"file_path": "/tmp/a.py"}}
                ],
            },
        },
    ]

    with tempfile.TemporaryDirectory() as tmp:
        home = pathlib.Path(tmp) / "claude"
        project = home / "projects" / "-tmp-verify-project"
        project.mkdir(parents=True)
        (project / "verify-session.jsonl").write_text(
            "\n".join(json.dumps(line) for line in lines) + "\n", encoding="utf-8"
        )

        old = {k: os.environ.get(k) for k in ("CLAUDE_CONFIG_DIR", "IHUB_CONFIG_DIR", "CINDY_HOME", "HERMES_HOME")}
        try:
            os.environ["CLAUDE_CONFIG_DIR"] = str(home)
            os.environ["IHUB_CONFIG_DIR"] = str(pathlib.Path(tmp) / "config")
            os.environ["CINDY_HOME"] = str(pathlib.Path(tmp) / "no-cindy")
            os.environ["HERMES_HOME"] = str(pathlib.Path(tmp) / "no-hermes")

            custom = [s for s in scan.sources() if s["kind"] == "claude" and not s.get("subagent")]
            scanner = scan.Scanner(custom_sources=custom, include_sqlite=False)
            snap = scanner.snapshot(text=True, now_ms=now_ms, days=7.0, max_sessions=10)
            sessions = snap["sessions"]
            assert len(sessions) == 1, f"expected exactly 1 session, got {len(sessions)}"
            s = sessions[0]
            assert s["agent"] == "claude", f"agent mismatch: {s['agent']}"
            assert s["phase"] == "tool", f"expected the tool call to be in flight, got {s['phase']!r}"
            assert s["query"] == "please review the diff", f"prompt not parsed: {s.get('query')!r}"
            assert s["reply"] == "Looking at the diff now.", f"reply not parsed: {s.get('reply')!r}"
            assert s["model"] == "claude-sonnet-4-5", f"model not parsed: {s.get('model')!r}"
            assert s["context"] > 0, "token accounting lost"
            assert s["step"].startswith("Read"), f"tool call not tracked: {s['step']!r}"
            assert [m["role"] for m in s["messages"]] == ["user", "assistant", "tool"], "conversation lost"

            redacted = scanner.snapshot(text=False, now_ms=now_ms, days=7.0, max_sessions=10)["sessions"][0]
            assert not redacted["query"] and not redacted["reply"], "text: false leaked prompts/replies"
            assert not redacted["messages"], "text: false leaked the conversation"
            assert redacted["step"] == "Read", f"text: false leaked tool arguments: {redacted['step']!r}"
        finally:
            for key, value in old.items():
                if value is None:
                    os.environ.pop(key, None)
                else:
                    os.environ[key] = value

    print("[OK] Scanner discovers, parses and redacts a synthetic Claude Code session")


def main() -> int:
    _check_manifest_and_locales()
    _check_sources()
    _check_panel()
    _check_scanner()
    print("ALL CHECKS PASSED")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
