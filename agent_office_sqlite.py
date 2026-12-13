"""Read-only SQLite session scanners for Cindy and Hermes Agent.

Both Cindy (``CindyGlobal/cindy-*.db``) and Hermes (``~/.hermes/state.db``)
store sessions and messages in WAL-mode SQLite databases rather than JSONL
files. This module reads them strictly in read-only URI mode (``?mode=ro``)
with a short busy timeout so it never locks or interferes with the live apps,
and caches query results by ``(db_mtime, db_size, wal_mtime, wal_size, day)``.
"""

from __future__ import annotations

import glob
import json
import os
import pathlib
import sqlite3
import sys
import time
from datetime import datetime
from typing import Any

_HERE = pathlib.Path(__file__).resolve().parent
if str(_HERE) not in sys.path:
    sys.path.insert(0, str(_HERE))

import agent_office_readers as R  # noqa: E402

_MSG_WINDOW = 80


def _env(key: str) -> str:
    return (os.environ.get(key) or "").strip()


def _home(*parts: str) -> str:
    base = _env("HOME") or str(pathlib.Path.home())
    return os.path.join(base, *parts)


def _expand(path: str) -> str:
    if path.startswith("~/"):
        return _home(path[2:])
    return path


def _day_key(ts_ms: int) -> str:
    dt = datetime.fromtimestamp(ts_ms / 1000.0)
    return f"{dt.year:04d}-{dt.month:02d}-{dt.day:02d}"


def _day_start_ms(now_ms: int) -> int:
    dt = datetime.fromtimestamp(now_ms / 1000.0)
    start = dt.replace(hour=0, minute=0, second=0, microsecond=0)
    return int(start.timestamp() * 1000)


def _db_signature(path: str, now_ms: int) -> tuple[Any, ...] | None:
    try:
        st = os.stat(path)
    except OSError:
        return None
    wal_mtime = 0
    wal_size = 0
    try:
        wst = os.stat(path + "-wal")
        wal_mtime = int(wst.st_mtime * 1000)
        wal_size = wst.st_size
    except OSError:
        pass
    return (
        path,
        st.st_size,
        int(st.st_mtime * 1000),
        wal_size,
        wal_mtime,
        _day_key(now_ms),
    )


def _connect_ro(path: str) -> sqlite3.Connection:
    # Escape '?' and '#' in file paths for SQLite URI mode.
    uri_path = path.replace("?", "%3F").replace("#", "%23")
    conn = sqlite3.connect(f"file:{uri_path}?mode=ro", uri=True, timeout=0.5)
    conn.row_factory = sqlite3.Row
    return conn


def _parse_json_obj(raw: Any) -> dict[str, Any] | None:
    if isinstance(raw, dict):
        return raw
    if isinstance(raw, str) and raw.lstrip().startswith("{"):
        try:
            obj = json.loads(raw)
            if isinstance(obj, dict):
                return obj
        except (ValueError, TypeError):
            pass
    return None


def _parse_json_list(raw: Any) -> list[Any]:
    if isinstance(raw, list):
        return raw
    if isinstance(raw, str) and raw.lstrip().startswith("["):
        try:
            obj = json.loads(raw)
            if isinstance(obj, list):
                return obj
        except (ValueError, TypeError):
            pass
    return []


# ---------------------------------------------------------------- Cindy


def cindy_db_paths() -> list[str]:
    """Locate Cindy SQLite databases (``cindy-*.db``)."""
    roots: list[str] = []
    override = _env("CINDY_HOME")
    if override:
        p = _expand(override)
        if os.path.isfile(p):
            return [p]
        roots.append(p)
    roots.extend([
        _home("Library", "Application Support", "CindyGlobal"),
        _home(".config", "CindyGlobal"),
        _home(".local", "share", "CindyGlobal"),
    ])
    found: list[str] = []
    seen: set[str] = set()
    for root in roots:
        if not os.path.isdir(root):
            continue
        for candidate in sorted(glob.glob(os.path.join(root, "cindy-*.db"))):
            base = os.path.basename(candidate)
            if ".lock." in base or ".bak." in base:
                continue
            real = os.path.realpath(candidate)
            if real not in seen and os.path.isfile(candidate):
                seen.add(real)
                found.append(candidate)
    return found


def _cindy_user_text(raw: Any) -> str:
    obj = _parse_json_obj(raw)
    if obj is not None:
        txt = obj.get("text")
        if isinstance(txt, str):
            return txt
    return "" if raw is None else str(raw)


def _cindy_assistant_text(raw: Any) -> str:
    obj = _parse_json_obj(raw)
    if obj is not None:
        if isinstance(obj.get("text"), str):
            return obj["text"]
        if isinstance(obj.get("content"), str):
            return obj["content"]
    return "" if raw is None else str(raw)


def scan_cindy_db(path: str, *, since_ms: int, now_ms: int, limit: int = 40) -> list[dict[str, Any]]:
    """Read recent sessions from a single Cindy SQLite database."""
    conn = _connect_ro(path)
    try:
        cur = conn.cursor()
        rows = cur.execute(
            """
            SELECT id, title, working_dir, project_dir, model, status, agent_kind,
                   parent_session_id, created_at, updated_at, last_activity_at,
                   active_turn_started_at, last_turn_ended_at,
                   context_tokens, context_window
            FROM sessions
            WHERE COALESCE(status, 'active') != 'deleted'
              AND hidden_at IS NULL
              AND COALESCE(last_activity_at, updated_at, created_at, 0) >= ?
            ORDER BY COALESCE(last_activity_at, updated_at, created_at, 0) DESC
            LIMIT ?
            """,
            (since_ms, limit),
        ).fetchall()
        if not rows:
            return []

        today_str = _day_key(now_ms)
        day_start = _day_start_ms(now_ms)
        session_ids = [str(r["id"]) for r in rows]

        # Per-session tokens used today from daily_session_usage (if table exists).
        tokens_by_sid: dict[str, int] = {}
        try:
            placeholders = ",".join("?" for _ in session_ids)
            for urow in cur.execute(
                f"SELECT session_id, tokens FROM daily_session_usage WHERE day = ? AND session_id IN ({placeholders})",
                [today_str, *session_ids],
            ):
                tokens_by_sid[str(urow["session_id"])] = int(urow["tokens"] or 0)
        except sqlite3.Error:
            pass

        out: list[dict[str, Any]] = []
        for row in rows:
            sid = str(row["id"])
            cwd = str(row["project_dir"] or row["working_dir"] or "")
            project = R._base_name(cwd)
            created_at = int(row["created_at"] or 0)
            updated_at = int(row["last_activity_at"] or row["updated_at"] or created_at)
            turn_started = int(row["active_turn_started_at"] or 0)
            turn_ended = int(row["last_turn_ended_at"] or 0)

            s = R._fresh("cindy", sid)
            s["cwd"] = cwd
            s["project"] = project
            s["title"] = R.clip(row["title"] or project, R.TITLE_MAX)
            s["model"] = str(row["model"] or "")
            s["started"] = created_at
            s["updated"] = updated_at
            s["touched"] = updated_at
            s["context"] = int(row["context_tokens"] or 0)
            s["contextWindow"] = int(row["context_window"] or 0)
            if row["parent_session_id"]:
                s["subagent"] = True
                s["parent"] = str(row["parent_session_id"])
            s["tokensToday"] = tokens_by_sid.get(sid, 0)

            # Count today's user turns accurately.
            try:
                t_row = cur.execute(
                    "SELECT COUNT(*) FROM messages WHERE session_id = ? AND role = 'user' AND created_at >= ?",
                    (sid, day_start),
                ).fetchone()
                s["turnsToday"] = int(t_row[0] or 0) if t_row else 0
                all_turns = cur.execute(
                    "SELECT COUNT(*) FROM messages WHERE session_id = ? AND role = 'user'",
                    (sid,),
                ).fetchone()
                s["turns"] = int(all_turns[0] or 0) if all_turns else 0
            except sqlite3.Error:
                pass

            # Replay the latest window of messages in chronological order.
            tr = R._SessionTracker(s)
            saved_turns = s["turns"]
            msgs = cur.execute(
                """
                SELECT role, content, tool_use_id, created_at
                FROM messages
                WHERE session_id = ?
                ORDER BY created_at DESC
                LIMIT ?
                """,
                (sid, _MSG_WINDOW),
            ).fetchall()
            msgs.reverse()

            for m in msgs:
                role = str(m["role"] or "")
                ts = int(m["created_at"] or 0)
                content = m["content"]
                if role == "user":
                    txt = _cindy_user_text(content)
                    q = R._real_prompt(txt)
                    if q:
                        s["query"] = R.clip(q, R.QUERY_MAX)
                        if not s["title"]:
                            s["title"] = R.clip(q, R.TITLE_MAX)
                        s["phase"] = "thinking"
                        s["reply"] = ""
                        s["error"] = ""
                        s["pending"] = []
                        tr.message("user", q, ts)
                        tr.touch(ts)
                elif role == "thinking":
                    if s["phase"] not in ("tool", "approval", "ask"):
                        s["phase"] = "thinking"
                    tr.touch(ts)
                elif role == "tool_use":
                    obj = _parse_json_obj(content) or {}
                    tname = obj.get("toolName") or obj.get("name") or "tool"
                    tid = obj.get("toolUseId") or m["tool_use_id"]
                    tinput = obj.get("input") or obj.get("arguments") or {}
                    tr.called(tid, tname, tinput, ts)
                elif role == "tool_result":
                    tr.answered(m["tool_use_id"], ts)
                elif role == "ask_user":
                    s["phase"] = "ask"
                    s["stepName"] = "AskUser"
                    s["step"] = "AskUser"
                    tr.touch(ts)
                elif role == "assistant":
                    txt = _cindy_assistant_text(content).strip()
                    if txt:
                        s["reply"] = R.clip(txt, R.TEXT_MAX)
                        tr.message("assistant", txt, ts)
                    tr.touch(ts)
                elif role == "error":
                    s["phase"] = "error"
                    s["error"] = R.clip(_cindy_assistant_text(content), 160)
                    s["pending"] = []
                    tr.touch(ts)

            s["turns"] = max(saved_turns, s["turns"])

            # Reconcile turn-level lifecycle from the sessions table.
            if turn_ended and turn_ended >= turn_started:
                if s["phase"] != "error":
                    s["phase"] = "done"
                    s["pending"] = []
            elif turn_started > turn_ended:
                if not s["phase"] or s["phase"] == "done":
                    s["phase"] = "thinking"
            elif not s["phase"]:
                s["phase"] = "done"

            s["touched"] = max(s["updated"], updated_at, turn_started, turn_ended)
            s["updated"] = max(s["updated"], updated_at)
            s["key"] = f"cindy|{sid}"
            s["path"] = path
            out.append(s)
        return out
    finally:
        conn.close()


# ---------------------------------------------------------------- Hermes


def hermes_db_paths() -> list[str]:
    """Locate Hermes Agent's ``state.db``."""
    override = _env("HERMES_HOME")
    if override:
        p = _expand(override)
        if os.path.isfile(p):
            return [p]
        candidate = os.path.join(p, "state.db")
        return [candidate] if os.path.isfile(candidate) else []
    candidate = _home(".hermes", "state.db")
    return [candidate] if os.path.isfile(candidate) else []


def _hermes_tool_calls(raw: Any) -> list[tuple[str, str, Any]]:
    calls: list[tuple[str, str, Any]] = []
    for item in _parse_json_list(raw):
        if not isinstance(item, dict):
            continue
        call_id = str(item.get("call_id") or item.get("id") or "")
        fn = item.get("function") if isinstance(item.get("function"), dict) else {}
        name = str(fn.get("name") or item.get("name") or "tool")
        args = fn.get("arguments") if "arguments" in fn else item.get("arguments", {})
        calls.append((call_id, name, args))
    return calls


def scan_hermes_db(path: str, *, since_ms: int, now_ms: int, limit: int = 40) -> list[dict[str, Any]]:
    """Read recent sessions from Hermes Agent's ``state.db``."""
    conn = _connect_ro(path)
    try:
        cur = conn.cursor()
        since_sec = since_ms / 1000.0
        now_sec = now_ms / 1000.0
        day_start_sec = _day_start_ms(now_ms) / 1000.0

        rows = cur.execute(
            """
            SELECT id, source, display_name, model, model_config, parent_session_id,
                   started_at, ended_at, end_reason, input_tokens, output_tokens,
                   cwd, title, last_activity_at, profile_name
            FROM sessions
            WHERE COALESCE(archived, 0) = 0
              AND COALESCE(last_activity_at, ended_at, started_at, 0) >= ?
            ORDER BY COALESCE(last_activity_at, ended_at, started_at, 0) DESC
            LIMIT ?
            """,
            (since_sec, limit),
        ).fetchall()
        if not rows:
            return []

        # Active turn leases indicate sessions actively mid-turn right now.
        active_leases: set[str] = set()
        try:
            for lrow in cur.execute(
                "SELECT conversation_id FROM session_turn_leases WHERE expires_at > ?",
                (now_sec,),
            ):
                if lrow[0]:
                    active_leases.add(str(lrow[0]))
        except sqlite3.Error:
            pass

        out: list[dict[str, Any]] = []
        for row in rows:
            sid = str(row["id"])
            cwd = str(row["cwd"] or "")
            source = str(row["source"] or "")
            project = R._base_name(cwd) or source
            started_ms = R._ms(row["started_at"])
            ended_ms = R._ms(row["ended_at"])
            last_act_ms = R._ms(row["last_activity_at"])
            updated_ms = max(last_act_ms, ended_ms, started_ms)

            s = R._fresh("hermes", sid)
            s["cwd"] = cwd
            s["project"] = project
            s["title"] = R.clip(row["title"] or row["display_name"] or project, R.TITLE_MAX)
            s["model"] = str(row["model"] or "")
            s["started"] = started_ms
            s["updated"] = updated_ms
            s["touched"] = updated_ms
            if row["parent_session_id"]:
                s["subagent"] = True
                s["parent"] = str(row["parent_session_id"])
            prof = str(row["profile_name"] or "")
            if prof and prof != "default":
                s["profile"] = prof

            # Context fullness from model_config._usage_anchor
            mcfg = _parse_json_obj(row["model_config"])
            if mcfg:
                anchor = mcfg.get("_usage_anchor")
                if isinstance(anchor, dict):
                    pt = int(anchor.get("prompt_tokens") or 0)
                    ct = int(anchor.get("completion_tokens") or 0)
                    if pt + ct > 0:
                        s["context"] = pt + ct
                        s["contextWindow"] = 1_000_000 if s["context"] > 200_000 else 200_000

            # Today's turns & tokens
            try:
                t_row = cur.execute(
                    "SELECT COUNT(*), COALESCE(SUM(token_count), 0) FROM messages "
                    "WHERE session_id = ? AND timestamp >= ?",
                    (sid, day_start_sec),
                ).fetchone()
                u_today = cur.execute(
                    "SELECT COUNT(*) FROM messages WHERE session_id = ? AND role = 'user' AND timestamp >= ?",
                    (sid, day_start_sec),
                ).fetchone()
                u_all = cur.execute(
                    "SELECT COUNT(*) FROM messages WHERE session_id = ? AND role = 'user'",
                    (sid,),
                ).fetchone()
                s["turnsToday"] = int(u_today[0] or 0) if u_today else 0
                s["turns"] = int(u_all[0] or 0) if u_all else 0
                msg_toks = int(t_row[1] or 0) if t_row else 0
                if msg_toks > 0:
                    s["tokensToday"] = msg_toks
                elif started_ms >= _day_start_ms(now_ms):
                    s["tokensToday"] = int(row["input_tokens"] or 0) + int(row["output_tokens"] or 0)
            except sqlite3.Error:
                pass

            # Replay recent messages chronologically
            tr = R._SessionTracker(s)
            saved_turns = s["turns"]
            msgs = cur.execute(
                """
                SELECT role, content, tool_call_id, tool_calls, tool_name, timestamp, finish_reason
                FROM messages
                WHERE session_id = ?
                ORDER BY id DESC
                LIMIT ?
                """,
                (sid, _MSG_WINDOW),
            ).fetchall()
            msgs.reverse()

            for m in msgs:
                role = str(m["role"] or "")
                ts = R._ms(m["timestamp"])
                content = m["content"]
                if role == "user":
                    q = R._real_prompt(content)
                    if q:
                        s["query"] = R.clip(q, R.QUERY_MAX)
                        if not s["title"]:
                            s["title"] = R.clip(q, R.TITLE_MAX)
                        s["phase"] = "thinking"
                        s["reply"] = ""
                        s["error"] = ""
                        s["pending"] = []
                        tr.message("user", q, ts)
                        tr.touch(ts)
                elif role == "assistant":
                    txt = str(content or "").strip()
                    if txt:
                        s["reply"] = R.clip(txt, R.TEXT_MAX)
                        tr.message("assistant", txt, ts)
                    tcalls = _hermes_tool_calls(m["tool_calls"])
                    for call_id, tname, targs in tcalls:
                        tr.called(call_id, tname, targs, ts)
                    finish = str(m["finish_reason"] or "").lower()
                    if finish in ("stop", "length"):
                        s["phase"] = "done"
                        s["pending"] = []
                    elif finish == "interrupted":
                        s["phase"] = "aborted"
                        s["pending"] = []
                    elif not tcalls and s["phase"] not in ("tool", "approval", "ask"):
                        s["phase"] = "thinking"
                    tr.touch(ts)
                elif role == "tool":
                    tr.answered(m["tool_call_id"], ts)

            s["turns"] = max(saved_turns, s["turns"])

            # Reconcile session end / active turn lease
            end_reason = str(row["end_reason"] or "").lower()
            if ended_ms:
                if s["phase"] in ("thinking", "tool", "approval", "ask"):
                    if end_reason in ("ws_orphan_reap", "startup_orphan_reap", "acp_disconnect", "interrupted"):
                        s["phase"] = "aborted"
                    else:
                        s["phase"] = "done"
                    s["pending"] = []
            elif sid in active_leases:
                if not s["phase"] or s["phase"] == "done":
                    s["phase"] = "thinking"
            elif not s["phase"]:
                s["phase"] = "done"

            s["touched"] = max(s["updated"], updated_ms)
            s["updated"] = max(s["updated"], updated_ms)
            s["key"] = f"hermes|{sid}"
            s["path"] = path
            out.append(s)
        return out
    finally:
        conn.close()


# ---------------------------------------------------------------- Cached coordinator


class SqliteScanner:
    """Caches Cindy & Hermes SQLite scans by DB + WAL file metadata."""

    def __init__(
        self,
        *,
        cindy_dbs: list[str] | None = None,
        hermes_dbs: list[str] | None = None,
    ) -> None:
        self._custom_cindy = cindy_dbs
        self._custom_hermes = hermes_dbs
        self._cache: dict[str, tuple[tuple[Any, ...], list[dict[str, Any]]]] = {}

    def scan(self, *, since_ms: int, now_ms: int, limit: int = 40) -> list[dict[str, Any]]:
        results: list[dict[str, Any]] = []
        c_paths = self._custom_cindy if self._custom_cindy is not None else cindy_db_paths()
        h_paths = self._custom_hermes if self._custom_hermes is not None else hermes_db_paths()

        jobs: list[tuple[str, str]] = [("cindy", p) for p in c_paths] + [("hermes", p) for p in h_paths]
        live_keys: set[str] = set()

        for kind, path in jobs:
            sig = _db_signature(path, now_ms)
            if sig is None:
                continue
            cache_key = f"{kind}:{path}"
            live_keys.add(cache_key)
            # Include bucketed since_ms (rounded to 1 minute) so window changes invalidate cleanly.
            full_sig = (*sig, since_ms // 60_000, limit)
            cached = self._cache.get(cache_key)
            if cached is not None and cached[0] == full_sig:
                results.extend(cached[1])
                continue
            try:
                items = (
                    scan_cindy_db(path, since_ms=since_ms, now_ms=now_ms, limit=limit)
                    if kind == "cindy"
                    else scan_hermes_db(path, since_ms=since_ms, now_ms=now_ms, limit=limit)
                )
            except Exception:  # noqa: BLE001 — keep last good snapshot if DB is transiently busy
                if cached is not None:
                    results.extend(cached[1])
                continue
            self._cache[cache_key] = (full_sig, items)
            results.extend(items)

        for k in list(self._cache.keys()):
            if k not in live_keys:
                self._cache.pop(k, None)
        return results
