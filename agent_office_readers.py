"""Pure session-file readers for coding agents (ported from magpie-agent-office).

Reads the session files the agents themselves write: Claude Code, Codex,
DeepSeek Harness (DSH), Gemini CLI, Qwen Code, Pi, omp, GitHub Copilot CLI,
Kimi Code, Grok Build, and Claude-format derivatives (Qoder, Qoder-CN,
WorkBuddy, CodeBuddy).

No filesystem I/O here: ``agent_office_scan.py`` discovers and incrementally
feeds lines into ``create_session_reader()``.
"""

from __future__ import annotations

import json
import math
import re
import time
from datetime import datetime
from typing import Any, Callable, Iterable

TEXT_MAX = 280
QUERY_MAX = 200
TITLE_MAX = 48
MESSAGES_MAX = 8
MESSAGE_TEXT_MAX = 500

_WS_RE = re.compile(r"\s+")
_ASK_TOOLS_RE = re.compile(
    r"^(?:askuserquestion|ask_?user(?:_?question)?|request_?user_?input|"
    r"ask_?followup_?question|ask_?human|ask_?question|exitplanmode|exit_plan_mode|"
    r"user_?input|ask_user_question)$",
    re.IGNORECASE,
)
_USER_REQ_RE = re.compile(r"<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>", re.DOTALL)
_EXEC_CMD_RE = re.compile(r'exec_command\(\{\s*cmd:\s*"((?:[^"\\]|\\.)*)"')
_INTERRUPTED_RE = re.compile(r"^\[Request interrupted")
_CAVEAT_RE = re.compile(r"^Caveat: The messages below")
_CANCEL_RE = re.compile(r"cancel", re.IGNORECASE)


def clip(value: Any, limit: int) -> str:
    text = _WS_RE.sub(" ", "" if value is None else str(value)).strip()
    if len(text) > limit:
        return text[: limit - 1].rstrip() + "…"
    return text


def _is_finite_num(value: Any) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value)


def _parse_args(args: Any) -> dict[str, Any]:
    if isinstance(args, dict):
        return args
    if isinstance(args, str):
        try:
            parsed = json.loads(args)
            if isinstance(parsed, dict):
                return parsed
        except (ValueError, TypeError):
            pass
        return {"input": args}
    return {}


def tool_line(name: Any, args: Any) -> str:
    """Format a tool call as a human-readable one-liner: 'Bash · npm test'."""
    parsed = _parse_args(args)
    raw_cmd = parsed.get("command")
    if isinstance(raw_cmd, list):
        cmd = " ".join(str(x) for x in raw_cmd)
    elif raw_cmd is not None:
        cmd = raw_cmd
    else:
        cmd = parsed.get("cmd")

    what: Any = None
    for candidate in (
        cmd,
        parsed.get("file_path"),
        parsed.get("path"),
        parsed.get("filePath"),
        parsed.get("pattern"),
        parsed.get("query"),
        parsed.get("url"),
        parsed.get("description"),
        parsed.get("title"),
        parsed.get("prompt"),
        parsed.get("code"),
        parsed.get("input"),
    ):
        if candidate is not None:
            what = candidate
            break
    if what is None:
        what = ""
    if not isinstance(what, str):
        try:
            what = json.dumps(what, ensure_ascii=False)
        except (TypeError, ValueError):
            what = str(what)
    match = _EXEC_CMD_RE.search(what)
    if match:
        what = match.group(1).replace('\\"', '"')
    short = clip(what, 90)
    return f"{name} · {short}" if short else str(name)


def _iter_jsonl(text_or_lines: str | Iterable[str] | None) -> Iterable[dict[str, Any]]:
    if text_or_lines is None:
        return
    items = text_or_lines.split("\n") if isinstance(text_or_lines, str) else text_or_lines
    for raw in items:
        if not isinstance(raw, str):
            continue
        line = raw.lstrip()
        if not line or line[0] != "{":
            continue
        try:
            obj = json.loads(line)
        except (ValueError, TypeError):
            continue
        if isinstance(obj, dict):
            yield obj


def _ms(value: Any) -> int:
    if _is_finite_num(value):
        num = float(value)
        return int(num * 1000) if num < 1e12 else int(num)
    if isinstance(value, str) and value.strip():
        raw = value.strip()
        if raw.endswith("Z"):
            raw = raw[:-1] + "+00:00"
        try:
            dt = datetime.fromisoformat(raw)
            return int(dt.timestamp() * 1000)
        except ValueError:
            pass
    return 0


def _day_key(ts_ms: int | float) -> str:
    dt = datetime.fromtimestamp(ts_ms / 1000.0)
    return f"{dt.year:04d}-{dt.month:02d}-{dt.day:02d}"


def _now_ms() -> int:
    return int(time.time() * 1000)


def _append_chunk(text: str, chunk: Any, max_len: int) -> str:
    combined = text + ("" if chunk is None else str(chunk))
    return _WS_RE.sub(" ", combined).lstrip()[: max_len + 2]


def _text_of(content: Any) -> str:
    if isinstance(content, str):
        return content
    if not isinstance(content, list):
        return ""
    parts: list[str] = []
    for item in content:
        if isinstance(item, str):
            if item:
                parts.append(item)
        elif isinstance(item, dict) and item.get("type") in ("text", "input_text", "output_text"):
            txt = item.get("text") or ""
            if txt:
                parts.append(str(txt))
    return "\n".join(parts)


def _real_prompt(text: Any) -> str:
    s = ("" if text is None else str(text)).strip()
    if not s:
        return ""
    if s.startswith("<") or s.startswith("# AGENTS.md") or s.startswith("# Files mentioned by the user"):
        return ""
    if _INTERRUPTED_RE.match(s) or _CAVEAT_RE.match(s):
        return ""
    return s


def _base_name(path: Any) -> str:
    s = ("" if path is None else str(path)).rstrip("/\\")
    idx = max(s.rfind("/"), s.rfind("\\"))
    return s[idx + 1 :]


def _fresh(agent: str, session_id: str) -> dict[str, Any]:
    return {
        "agent": agent,
        "id": session_id,
        "cwd": "",
        "project": "",
        "title": "",
        "query": "",
        "model": "",
        "started": 0,
        "updated": 0,
        "phase": "",
        "step": "",
        "stepName": "",
        "reply": "",
        "pending": [],
        "error": "",
        "turns": 0,
        "messages": [],
        "tokensToday": 0,
        "turnsToday": 0,
        "context": 0,
        "contextWindow": 0,
        "subagent": False,
        "parent": "",
        "profile": "",
    }


class _SessionTracker:
    """Mutable per-session state (daily buckets + streaming message buffer)."""

    def __init__(self, session: dict[str, Any]) -> None:
        self.s = session
        self.days: dict[str, dict[str, float]] = {}
        self.stream: dict[str, Any] | None = None
        self.named: bool = False

    def bucket(self, ts: int) -> dict[str, float] | None:
        if not ts:
            return None
        key = _day_key(ts)
        b = self.days.get(key)
        if b is None:
            b = {"turns": 0, "tokens": 0.0}
            self.days[key] = b
        return b

    def count_turn(self, ts: int) -> None:
        b = self.bucket(ts)
        if b is not None:
            b["turns"] += 1

    def adjust_tokens(self, ts: int, amount: float) -> None:
        if not _is_finite_num(amount) or amount == 0:
            return
        b = self.bucket(ts)
        if b is not None:
            b["tokens"] += amount

    def add_tokens(self, ts: int, amount: float) -> None:
        if not _is_finite_num(amount) or amount <= 0:
            return
        b = self.bucket(ts)
        if b is not None:
            b["tokens"] += amount

    def finalize_usage(self, target: dict[str, Any], now_ms: int) -> None:
        b = self.days.get(_day_key(now_ms))
        target["tokensToday"] = round(b["tokens"]) if b else 0
        target["turnsToday"] = int(b["turns"]) if b else 0

    def end_stream(self) -> None:
        self.stream = None

    def stream_msg(self, role: str, chunk: str, ts: int) -> None:
        if self.stream is None and not chunk:
            return
        if self.stream is None or self.stream["role"] != role:
            msg = {"role": role, "text": "", "at": ts or 0}
            self.s["messages"].append(msg)
            while len(self.s["messages"]) > MESSAGES_MAX:
                self.s["messages"].pop(0)
            self.stream = {"role": role, "text": "", "msg": msg}
        self.stream["text"] = _append_chunk(self.stream["text"], chunk, MESSAGE_TEXT_MAX)
        self.stream["msg"]["text"] = clip(self.stream["text"], MESSAGE_TEXT_MAX)

    def message(
        self,
        role: str,
        text: Any,
        ts: int,
        name: str | None = None,
        stream: bool = False,
    ) -> None:
        if not text:
            return
        if stream:
            self.stream_msg(role, str(text), ts)
            return
        self.end_stream()
        m: dict[str, Any] = {"role": role, "text": clip(text, MESSAGE_TEXT_MAX), "at": ts or 0}
        if name:
            m["name"] = str(name)
        self.s["messages"].append(m)
        while len(self.s["messages"]) > MESSAGES_MAX:
            self.s["messages"].pop(0)

    def touch(self, ts: int) -> None:
        if not ts:
            return
        if not self.s["started"] or ts < self.s["started"]:
            self.s["started"] = ts
        if ts > self.s["updated"]:
            self.s["updated"] = ts

    def prompted(self, text: Any, ts: int) -> bool:
        q = _real_prompt(text)
        if not q:
            return False
        self.s["query"] = clip(q, QUERY_MAX)
        if not self.s["title"]:
            self.s["title"] = clip(q, TITLE_MAX)
        self.s["turns"] += 1
        self.count_turn(ts)
        self.s["phase"] = "thinking"
        self.s["reply"] = ""
        self.s["error"] = ""
        self.s["pending"] = []
        self.message("user", q, ts)
        self.touch(ts)
        return True

    def called(self, call_id: Any, name: Any, args: Any, ts: int) -> None:
        name_str = str(name or "tool")
        line = tool_line(name_str, args)
        self.s["pending"].append({"id": str(call_id or line), "name": name_str, "line": line, "at": ts})
        self.s["step"] = line
        self.s["stepName"] = name_str
        self.s["phase"] = "ask" if _ASK_TOOLS_RE.match(name_str) else "tool"
        self.message("tool", name_str, ts, name_str)
        self.touch(ts)

    def answered(self, call_id: Any, ts: int) -> None:
        pending = self.s["pending"]
        target = str(call_id) if call_id is not None else ""
        idx = next((i for i, p in enumerate(pending) if p["id"] == target), -1)
        if idx >= 0:
            pending.pop(idx)
        elif not call_id and pending:
            pending.pop(0)
        if not pending and self.s["phase"] in ("tool", "approval", "ask"):
            self.s["phase"] = "thinking"
        self.touch(ts)


# ---- Claude Code (and compatible formats: Qoder, WorkBuddy, CodeBuddy) -----


def _claude_events(tr: _SessionTracker, opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s
    if opts.get("subagent"):
        s["subagent"] = True
    response_usage: dict[Any, tuple[int, float]] = {}

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("timestamp"))
        if d.get("sessionId") and not s["id"]:
            s["id"] = str(d["sessionId"])
        if d.get("cwd"):
            s["cwd"] = str(d["cwd"])
            s["project"] = _base_name(s["cwd"])
        if d.get("type") == "custom-title" and d.get("customTitle"):
            s["title"] = clip(d["customTitle"], TITLE_MAX)
            tr.named = True
        elif d.get("type") == "ai-title" and d.get("aiTitle") and not tr.named:
            s["title"] = clip(d["aiTitle"], TITLE_MAX)
        if d.get("isSidechain") and not s["subagent"]:
            return
        m = d.get("message")
        if not isinstance(m, dict):
            return
        if d.get("type") == "user" and m.get("role") == "user":
            content = m.get("content")
            if isinstance(content, list):
                results = 0
                for b in content:
                    if isinstance(b, dict) and b.get("type") == "tool_result":
                        tr.answered(b.get("tool_use_id"), ts)
                        results += 1
                if results:
                    return
                txt = _text_of(content)
                if _INTERRUPTED_RE.match(txt.strip()):
                    s["phase"] = "aborted"
                    s["pending"] = []
                    tr.touch(ts)
                    return
                if not d.get("isMeta"):
                    tr.prompted(txt, ts)
            elif not d.get("isMeta"):
                if _INTERRUPTED_RE.match(str(content or "").strip()):
                    s["phase"] = "aborted"
                    s["pending"] = []
                    tr.touch(ts)
                    return
                tr.prompted(content, ts)
            return
        if d.get("type") == "assistant" and m.get("role") == "assistant":
            model = m.get("model")
            if model and model != "<synthetic>":
                s["model"] = str(model)
            u = m.get("usage")
            if isinstance(u, dict):
                def _num(k: str) -> float:
                    v = u.get(k)
                    return float(v) if _is_finite_num(v) else 0.0

                prompt = _num("input_tokens") + _num("cache_creation_input_tokens") + _num("cache_read_input_tokens")
                out = _num("output_tokens")
                if prompt + out > 0:
                    s["context"] = int(prompt + out)
                    s["contextWindow"] = 1_000_000 if s["context"] > 200_000 else 200_000
                tokens = _num("input_tokens") + _num("cache_creation_input_tokens") + out
                msg_id = m.get("id")
                if msg_id is not None:
                    old = response_usage.get(msg_id)
                    if old is not None:
                        tr.adjust_tokens(old[0], -old[1])
                    response_usage[msg_id] = (ts, tokens)
                    tr.add_tokens(ts, tokens)
                else:
                    tr.add_tokens(ts, tokens)
            blocks = m.get("content") if isinstance(m.get("content"), list) else []
            txt = "\n".join(
                str(b.get("text") or "") for b in blocks if isinstance(b, dict) and b.get("type") == "text"
            ).strip()
            if txt:
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)
            has_tool_use = False
            for b in blocks:
                if isinstance(b, dict) and b.get("type") == "tool_use":
                    has_tool_use = True
                    tr.called(b.get("id"), b.get("name"), b.get("input"), ts)
            if d.get("isApiErrorMessage"):
                s["phase"] = "error"
                s["error"] = clip(txt, 160)
                s["pending"] = []
            elif m.get("stop_reason") in ("end_turn", "stop_sequence"):
                s["phase"] = "done"
                s["pending"] = []
            elif not has_tool_use and s["phase"] != "tool":
                s["phase"] = "thinking"
            tr.touch(ts)

    return consume


# ---- Codex -----------------------------------------------------------------


def _codex_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("timestamp"))
        p = d.get("payload") if isinstance(d.get("payload"), dict) else {}
        dtype = d.get("type")
        if dtype == "session_meta":
            s["id"] = str(p.get("id") or p.get("session_id") or s["id"])
            if p.get("cwd"):
                s["cwd"] = str(p["cwd"])
                s["project"] = _base_name(s["cwd"])
            tr.touch(_ms(p.get("timestamp")) or ts)
            return
        if dtype == "turn_context" and p.get("cwd"):
            s["cwd"] = str(p["cwd"])
            s["project"] = _base_name(s["cwd"])
            if p.get("model"):
                s["model"] = str(p["model"])
        if dtype == "event_msg":
            ptype = p.get("type")
            if ptype == "thread_settings_applied":
                ts_obj = p.get("thread_settings")
                if isinstance(ts_obj, dict) and ts_obj.get("model"):
                    s["model"] = str(ts_obj["model"])
            elif ptype == "thread_name_updated":
                if p.get("thread_name"):
                    s["title"] = clip(p["thread_name"], TITLE_MAX)
            elif ptype == "task_started":
                s["phase"] = "thinking"
                s["pending"] = []
                s["error"] = ""
                tr.touch(ts)
            elif ptype == "user_message":
                tr.prompted(p.get("message"), ts)
            elif ptype == "item_completed":
                item = p.get("item")
                if isinstance(item, dict) and item.get("type") == "UserMessage":
                    tr.prompted(_text_of(item.get("content")), ts)
            elif ptype in ("exec_approval_request", "apply_patch_approval_request", "request_permissions"):
                s["phase"] = "approval"
                if p.get("command"):
                    s["stepName"] = "shell"
                    s["step"] = tool_line("shell", {"command": p["command"]})
                else:
                    s["stepName"] = "apply_patch" if ptype == "apply_patch_approval_request" else "request_permissions"
                    s["step"] = s["stepName"]
                tr.touch(ts)
            elif ptype == "request_user_input":
                s["phase"] = "ask"
                tr.touch(ts)
            elif ptype == "token_count":
                info = p.get("info") if isinstance(p.get("info"), dict) else {}
                last = info.get("last_token_usage")
                if isinstance(last, dict):
                    def _num(k: str) -> float:
                        v = last.get(k)
                        return float(v) if _is_finite_num(v) else 0.0

                    s["context"] = int(_num("input_tokens") + _num("output_tokens"))
                    win = info.get("model_context_window")
                    if _is_finite_num(win) and win > 0:
                        s["contextWindow"] = int(win)
                    tr.add_tokens(ts, _num("input_tokens") - _num("cached_input_tokens") + _num("output_tokens"))
            elif ptype == "agent_message":
                if p.get("message"):
                    s["reply"] = clip(p["message"], TEXT_MAX)
                    tr.message("assistant", p["message"], ts)
                tr.touch(ts)
            elif ptype == "task_complete":
                s["phase"] = "done"
                s["pending"] = []
                done_ts = _ms(p.get("completed_at")) or ts
                if p.get("last_agent_message"):
                    s["reply"] = clip(p["last_agent_message"], TEXT_MAX)
                    tr.message("assistant", p["last_agent_message"], done_ts)
                tr.touch(done_ts)
            elif ptype == "turn_aborted":
                s["phase"] = "aborted"
                s["pending"] = []
                tr.touch(_ms(p.get("completed_at")) or ts)
            elif ptype == "error":
                s["phase"] = "error"
                s["error"] = clip(p.get("message"), 160)
                s["pending"] = []
                tr.touch(ts)
            return
        if dtype == "response_item":
            ptype = p.get("type")
            if ptype == "function_call":
                tr.called(p.get("call_id"), p.get("name"), p.get("arguments"), ts)
            elif ptype == "custom_tool_call":
                tr.called(p.get("call_id"), p.get("name"), p.get("input"), ts)
            elif ptype == "local_shell_call":
                action = p.get("action") if isinstance(p.get("action"), dict) else {}
                tr.called(p.get("call_id"), "shell", {"command": action.get("command")}, ts)
            elif ptype in ("function_call_output", "custom_tool_call_output", "local_shell_call_output"):
                tr.answered(p.get("call_id"), ts)
            elif ptype == "message":
                if p.get("role") == "assistant":
                    txt = _text_of(p.get("content")).strip()
                    if txt:
                        s["reply"] = clip(txt, TEXT_MAX)
                        tr.message("assistant", txt, ts)
                tr.touch(ts)
            elif ptype == "reasoning":
                if s["phase"] not in ("tool", "approval"):
                    s["phase"] = "done" if s["phase"] == "done" else "thinking"
                tr.touch(ts)

    return consume


# ---- DeepSeek Harness (DSH) ------------------------------------------------


def _dsh_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("time") or d.get("createdAt"))
        x = d.get("data") if isinstance(d.get("data"), dict) else {}
        dtype = d.get("type")
        if dtype == "session":
            if d.get("id"):
                s["id"] = str(d["id"])
            if d.get("cwd"):
                s["cwd"] = str(d["cwd"])
                s["project"] = _base_name(s["cwd"])
            tr.touch(_ms(d.get("createdAt")))
        elif dtype == "session/title":
            if x.get("title"):
                s["title"] = clip(x["title"], TITLE_MAX)
        elif dtype == "working-directory/change":
            cwd = x.get("cwd") or x.get("to")
            if cwd:
                s["cwd"] = str(cwd)
                s["project"] = _base_name(s["cwd"])
        elif dtype == "model/selection":
            if x.get("model"):
                s["model"] = str(x["model"])
        elif dtype == "user/message":
            src = x.get("source")
            if isinstance(src, dict) and src.get("kind") == "user":
                tr.prompted(_text_of(x.get("content")), ts)
        elif dtype == "turn/start":
            s["phase"] = "thinking"
            s["pending"] = []
            s["error"] = ""
            tr.touch(ts)
        elif dtype == "tool/call":
            tr.called(x.get("callId"), x.get("name"), x.get("arguments"), ts)
        elif dtype == "approval/asked":
            s["phase"] = "approval"
            tr.touch(ts)
        elif dtype == "approval/decided":
            if s["phase"] == "approval":
                s["phase"] = "tool" if s["pending"] else "thinking"
            tr.touch(ts)
        elif dtype == "tool/result":
            msg = x.get("message") if isinstance(x.get("message"), dict) else {}
            src = msg.get("source") if isinstance(msg.get("source"), dict) else {}
            tr.answered(msg.get("toolCallId") or src.get("callId"), ts)
        elif dtype == "assistant/message":
            msg = x.get("message") if isinstance(x.get("message"), dict) else {}
            c = msg.get("content")
            txt = (
                "\n".join(str(b.get("text") or "") for b in c if isinstance(b, dict) and b.get("type") == "text").strip()
                if isinstance(c, list)
                else ""
            )
            if txt:
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)
            tr.touch(ts)
        elif dtype == "turn/end":
            reason = x.get("reason") if isinstance(x.get("reason"), dict) else {}
            kind = reason.get("kind")
            s["pending"] = []
            if kind == "aborted":
                s["phase"] = "aborted"
            elif kind == "error":
                s["phase"] = "error"
                err_obj = reason.get("error") if isinstance(reason.get("error"), dict) else {}
                s["error"] = clip(err_obj.get("message"), 160)
            else:
                s["phase"] = "done"
            tr.touch(ts)

    return consume


# ---- Gemini CLI / Qwen Code ------------------------------------------------


def _gemini_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s
    seen_tools: set[str] = set()

    def consume(m: dict[str, Any]) -> None:
        ts = _ms(m.get("timestamp"))
        mtype = m.get("type")
        if mtype == "user":
            content = m.get("content")
            txt = content if isinstance(content, str) else _text_of(content)
            try:
                raw_json = json.dumps(content or "")
            except (TypeError, ValueError):
                raw_json = str(content or "")
            if "functionResponse" not in raw_json:
                tr.prompted(txt, ts)
            return
        if mtype in ("gemini", "model", "assistant"):
            if m.get("model"):
                s["model"] = str(m["model"])
            content = m.get("content")
            txt = content if isinstance(content, str) else _text_of(content)
            if txt.strip():
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)
            calls = m.get("toolCalls") if isinstance(m.get("toolCalls"), list) else []
            s["pending"] = []
            s["phase"] = "thinking"
            for c in calls:
                if not isinstance(c, dict):
                    continue
                st = str(c.get("status") or "").lower()
                cname = c.get("name")
                if cname:
                    s["stepName"] = str(cname)
                    key = str(c.get("id") or cname)
                    if key not in seen_tools:
                        seen_tools.add(key)
                        tr.message("tool", str(cname), ts, str(cname))
                if st == "awaiting_approval":
                    s["phase"] = "approval"
                    s["step"] = tool_line(cname, c.get("args"))
                elif st in ("scheduled", "executing", "validating"):
                    s["pending"].append(
                        {"id": c.get("id"), "name": cname, "line": tool_line(cname, c.get("args")), "at": ts}
                    )
                    s["step"] = tool_line(cname, c.get("args"))
                elif cname:
                    s["step"] = tool_line(cname, c.get("args"))
            if s["phase"] != "approval":
                s["phase"] = "tool" if s["pending"] else ("thinking" if calls else "done")
            tr.touch(ts)
            return
        if mtype == "error":
            s["phase"] = "error"
            s["error"] = clip(m.get("content"), 160)
            tr.touch(ts)
        elif mtype == "info" and _CANCEL_RE.search(str(m.get("content") or "")):
            s["phase"] = "aborted"
            tr.touch(ts)

    return consume


# ---- Pi / omp --------------------------------------------------------------


def _pi_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("timestamp"))
        dtype = d.get("type")
        if dtype == "session":
            if d.get("id"):
                s["id"] = str(d["id"])
            if d.get("cwd"):
                s["cwd"] = str(d["cwd"])
                s["project"] = _base_name(s["cwd"])
            tr.touch(ts)
            return
        if dtype == "session_info" and d.get("name"):
            s["title"] = clip(d["name"], TITLE_MAX)
        if dtype == "title_change" and d.get("title"):
            s["title"] = clip(d["title"], TITLE_MAX)
        if dtype == "model_change":
            s["model"] = str(d.get("modelId") or d.get("model") or s["model"])
        m = d.get("message")
        if dtype != "message" or not isinstance(m, dict):
            return
        role = m.get("role")
        if role == "user":
            tr.prompted(_text_of(m.get("content")), ts)
            return
        if role == "toolResult":
            tr.answered(m.get("toolCallId"), ts)
            return
        if role == "assistant":
            if m.get("model"):
                s["model"] = str(m["model"])
            parts = m.get("content") if isinstance(m.get("content"), list) else []
            txt = "\n".join(
                str(p.get("text") or "") for p in parts if isinstance(p, dict) and p.get("type") == "text"
            ).strip()
            if txt:
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)
            for p in parts:
                if isinstance(p, dict) and p.get("type") == "toolCall":
                    tr.called(p.get("id"), p.get("name"), p.get("arguments"), ts)
            stop = m.get("stopReason")
            if stop in ("stop", "length"):
                s["phase"] = "done"
                s["pending"] = []
            elif stop == "aborted":
                s["phase"] = "aborted"
                s["pending"] = []
            elif stop == "error":
                s["phase"] = "error"
                s["error"] = clip(m.get("errorMessage"), 160)
                s["pending"] = []
            tr.touch(ts)

    return consume


# ---- GitHub Copilot CLI ----------------------------------------------------


def _extract_copilot_text(value: Any, depth: int = 0) -> str:
    if value is None or depth > 4:
        return ""
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return "\n".join(_extract_copilot_text(v, depth + 1) for v in value)
    if isinstance(value, dict):
        if isinstance(value.get("text"), str):
            return value["text"]
        if isinstance(value.get("content"), str):
            return value["content"]
        if isinstance(value.get("content"), list):
            return _extract_copilot_text(value["content"], depth + 1)
        if isinstance(value.get("message"), str):
            return value["message"]
    return ""


def _copilot_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s

    def consume(d: dict[str, Any]) -> None:
        if not isinstance(d, dict):
            return
        data = d.get("data") if isinstance(d.get("data"), dict) else d
        ts = _ms(d.get("timestamp")) or _ms(data.get("startTime")) or _ms(data.get("timestamp"))
        dtype = d.get("type")
        if dtype == "session.start":
            ctx = data.get("context") if isinstance(data.get("context"), dict) else {}
            if ctx.get("cwd"):
                s["cwd"] = str(ctx["cwd"])
                s["project"] = _base_name(s["cwd"])
            elif ctx.get("gitRoot"):
                s["cwd"] = str(ctx["gitRoot"])
                s["project"] = _base_name(s["cwd"])
            if data.get("selectedModel"):
                s["model"] = str(data["selectedModel"])
            tr.touch(_ms(data.get("startTime")) or ts)
        elif dtype == "user.message":
            raw = data.get("content")
            if raw is None:
                raw = data.get("transformedContent")
            if raw is None:
                raw = data.get("prompt")
            tr.prompted(_extract_copilot_text(raw), ts)
        elif dtype == "assistant.message":
            raw = data.get("content") if data.get("content") is not None else data.get("message")
            txt = _extract_copilot_text(raw)
            if txt:
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)
            if data.get("model"):
                s["model"] = str(data["model"])
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"
            tr.touch(ts)
        elif dtype == "tool.execution_start":
            name = data.get("toolName") or data.get("tool_name") or "tool"
            call_id = data.get("toolCallId") or data.get("callId") or data.get("id")
            tr.called(call_id, name, {}, ts)
        elif dtype == "tool.execution_complete":
            tr.answered(data.get("toolCallId") or data.get("callId") or data.get("id"), ts)
            if data.get("model"):
                s["model"] = str(data["model"])
        elif dtype == "tool.execution_error":
            s["phase"] = "error"
            s["error"] = clip(data.get("message") or "Tool error", 160)
            tr.touch(ts)
        elif dtype == "session.end":
            s["phase"] = "done"
            s["pending"] = []
            tr.touch(ts)
        elif dtype == "session.error":
            s["phase"] = "error"
            s["error"] = clip(data.get("message") or data.get("error"), 160)
            tr.touch(ts)

    return consume


# ---- Kimi Code -------------------------------------------------------------


def _kimi_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s
    raw_id = str(s["id"] or "")
    if "/" in raw_id:
        s["subagent"] = True
        s["parent"] = raw_id.rsplit("/", 1)[0]
    approvals: dict[str, str] = {}

    def sync() -> None:
        if approvals:
            s["phase"] = next(iter(approvals.values()))
            return
        s["phase"] = "tool" if s["pending"] else "thinking"

    def ended(reason: Any, ts: int, err: Any = None) -> None:
        tr.end_stream()
        s["pending"] = []
        approvals.clear()
        k = str(reason or "").lower()
        if k in ("cancelled", "canceled", "aborted", "interrupted", "max-tokens", "max_tokens"):
            s["phase"] = "aborted"
        elif k in ("error", "failed", "failure"):
            s["phase"] = "error"
            s["error"] = clip(err or "Turn failed", 160)
        else:
            s["phase"] = "done"
        tr.touch(ts)

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("time"))
        e = d.get("event") if isinstance(d.get("event"), dict) else {}
        dtype = d.get("type")
        if dtype == "profile.bind":
            if d.get("modelAlias"):
                s["model"] = str(d["modelAlias"])
            env_disc = d.get("environmentDisclosure")
            if isinstance(env_disc, dict) and env_disc.get("cwd"):
                s["cwd"] = str(env_disc["cwd"])
                s["project"] = _base_name(s["cwd"])
        elif dtype == "turn.prompt":
            tr.end_stream()
            s["pending"] = []
            approvals.clear()
            if not tr.prompted(_text_of(d.get("input")), ts):
                s["phase"] = "thinking"
                s["reply"] = ""
                tr.touch(ts)
        elif dtype == "agent.turn.started":
            tr.end_stream()
            s["pending"] = []
            approvals.clear()
            s["reply"] = ""
            s["phase"] = "thinking"
            s["error"] = ""
            tr.touch(ts)
        elif dtype == "llm.request":
            if d.get("modelAlias") or d.get("model"):
                s["model"] = str(d.get("modelAlias") or d.get("model"))
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"
        elif dtype == "interaction.request":
            req_id = str(d.get("id") or "")
            kind = "ask" if d.get("kind") == "question" else "approval"
            approvals[req_id] = kind
            s["stepName"] = "Question" if d.get("kind") == "question" else "Approval"
            s["step"] = s["stepName"]
            s["phase"] = kind
            tr.touch(ts)
        elif dtype == "interaction.resolved":
            approvals.pop(str(d.get("id") or ""), None)
            sync()
            tr.touch(ts)
        elif dtype in ("turn.cancel", "prompt.aborted"):
            ended("cancelled", ts)
        elif dtype == "turn.ended":
            err_obj = d.get("error")
            err_msg = err_obj.get("message") if isinstance(err_obj, dict) else err_obj
            ended(d.get("reason"), ts, err_msg)
        elif dtype == "agent.turn.ended":
            err_obj = d.get("error")
            err_msg = err_obj.get("message") if isinstance(err_obj, dict) else err_obj
            ended(d.get("outcome"), ts, err_msg)
        elif dtype == "forked":
            tr.end_stream()
            s["pending"] = []
            approvals.clear()
            s["reply"] = ""
            s["query"] = ""
            s["phase"] = "thinking"
            tr.touch(ts)
        elif dtype == "context.append_loop_event":
            etype = e.get("type")
            if etype == "step.begin":
                s["reply"] = ""
                tr.end_stream()
                sync()
                tr.touch(ts)
            elif etype == "tool.call":
                tr.called(e.get("toolCallId"), e.get("name"), e.get("arguments") or e.get("args"), ts)
                if approvals:
                    sync()
            elif etype == "tool.result":
                tr.answered(e.get("toolCallId"), ts)
                if approvals:
                    sync()
            elif etype == "content.part":
                part = e.get("part") if isinstance(e.get("part"), dict) else {}
                if part.get("type") == "text" and part.get("text"):
                    tr.message("assistant", part["text"], ts, stream=True)
                    if tr.stream is not None:
                        s["reply"] = clip(tr.stream["text"], TEXT_MAX)
                    if s["phase"] not in ("tool", "approval", "ask"):
                        s["phase"] = "thinking"
                    tr.touch(ts)
                elif part.get("type") == "think":
                    if s["phase"] not in ("tool", "approval", "ask"):
                        s["phase"] = "thinking"
        elif dtype == "usage.record":
            data_obj = d.get("data") if isinstance(d.get("data"), dict) else {}
            u = d.get("usage") or data_obj.get("usage") or e.get("usage")
            if isinstance(u, dict):
                def _num(k: str) -> float:
                    v = u.get(k)
                    return float(v) if _is_finite_num(v) else 0.0

                added = (_num("inputTokens") + _num("outputTokens")) or (_num("input_tokens") + _num("output_tokens"))
                tr.add_tokens(ts, added)

    return consume


# ---- Grok Build ------------------------------------------------------------


def _grok_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s
    st: dict[str, Any] = {
        "previous": "",
        "user_buf": "",
        "user_turn": None,
        "user_prompted": False,
        "reply_stream": None,
        "reply_buf": "",
    }

    def complete_tool(call_id: Any, title: Any) -> None:
        target = str(call_id)
        for i, p in enumerate(s["pending"]):
            if p["id"] == target:
                if title:
                    p["name"] = str(title)
                    p["line"] = str(title)
                s["pending"].pop(i)
                break
        if not s["pending"] and s["phase"] == "tool":
            s["phase"] = "thinking"

    def consume(d: dict[str, Any]) -> None:
        p = d.get("params") if isinstance(d.get("params"), dict) else {}
        e = p.get("update") if isinstance(p.get("update"), dict) else {}
        utype = e.get("sessionUpdate")
        ts = _ms(d.get("timestamp"))
        tm = p.get("_meta") if isinstance(p.get("_meta"), dict) else {}
        turn_start = tm.get("turnStartMs")
        start = int(turn_start) if _is_finite_num(turn_start) else ts

        if utype == "user_message_chunk":
            if st["previous"] != utype or (_is_finite_num(turn_start) and turn_start != st["user_turn"]):
                tr.end_stream()
                st["reply_stream"] = None
                st["reply_buf"] = ""
                st["user_buf"] = ""
                st["user_prompted"] = False
                st["user_turn"] = start
            content = e.get("content") if isinstance(e.get("content"), dict) else {}
            st["user_buf"] = _append_chunk(st["user_buf"], content.get("text"), MESSAGE_TEXT_MAX)
            if not st["user_prompted"]:
                st["user_prompted"] = tr.prompted(st["user_buf"], start)
            if st["user_prompted"]:
                s["query"] = clip(st["user_buf"], QUERY_MAX)
                if s["turns"] == 1:
                    s["title"] = clip(st["user_buf"], TITLE_MAX)
                if s["messages"] and s["messages"][-1].get("role") == "user":
                    s["messages"][-1]["text"] = clip(st["user_buf"], MESSAGE_TEXT_MAX)
            emeta = e.get("_meta") if isinstance(e.get("_meta"), dict) else {}
            model_id = emeta.get("modelId") or tm.get("modelId")
            if model_id:
                s["model"] = str(model_id)
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"
            tr.touch(start)
        elif utype == "agent_thought_chunk":
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"
            tr.touch(ts)
        elif utype == "agent_message_chunk":
            stream_start = tm.get("streamStartMs")
            if (stream_start is not None and stream_start != st["reply_stream"]) or (
                stream_start is None and st["previous"] != utype
            ):
                st["reply_stream"] = stream_start
                st["reply_buf"] = ""
                tr.end_stream()
            content = e.get("content") if isinstance(e.get("content"), dict) else {}
            chunk_text = content.get("text") or ""
            st["reply_buf"] = _append_chunk(st["reply_buf"], chunk_text, TEXT_MAX)
            if st["reply_buf"]:
                s["reply"] = clip(st["reply_buf"], TEXT_MAX)
            tr.message("assistant", chunk_text, ts, stream=True)
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"
            tr.touch(ts)
        elif utype in ("tool_call", "tool_call_update"):
            call_id = e.get("toolCallId") or e.get("id")
            emeta = e.get("_meta") if isinstance(e.get("_meta"), dict) else {}
            xai_tool = emeta.get("x.ai/tool") if isinstance(emeta.get("x.ai/tool"), dict) else {}
            up = tm.get("updateParams") if isinstance(tm.get("updateParams"), dict) else {}
            title = e.get("title") or xai_tool.get("name") or up.get("title")
            status = str(e.get("status") or up.get("status") or "").lower()
            if status in ("completed", "complete", "failed"):
                complete_tool(call_id, title)
            elif call_id:
                existing = next((x for x in s["pending"] if x["id"] == str(call_id)), None)
                if existing is not None:
                    if title:
                        existing["name"] = str(title)
                        existing["line"] = str(title)
                        s["stepName"] = str(title)
                        s["step"] = str(title)
                else:
                    tr.called(call_id, title or "Tool", {}, ts)
                if s["phase"] not in ("approval", "ask"):
                    s["phase"] = "tool"
            tr.touch(ts)
        elif utype == "turn_completed":
            s["pending"] = []
            reason = str(e.get("stop_reason") or "").lower()
            if reason == "rate_limit":
                s["phase"] = "error"
                s["error"] = "Rate limited"
            elif reason in ("max_tokens", "refusal", "cancelled", "canceled", "interrupted", "aborted"):
                s["phase"] = "aborted"
            elif reason in ("error", "failed"):
                s["phase"] = "error"
                s["error"] = "Turn failed"
            else:
                s["phase"] = "done"
            tr.touch(ts)
        elif utype == "retry_state":
            if s["phase"] not in ("tool", "approval", "ask"):
                s["phase"] = "thinking"

        if utype:
            st["previous"] = utype

    return consume


# ---- Antigravity -----------------------------------------------------------
# ~/.gemini/antigravity/brain/<conversation-id>/.system_generated/logs/transcript.jsonl:
# USER_INPUT, PLANNER_RESPONSE (model, tokens, content, tool_calls), GENERIC
# (tool results), ERROR_MESSAGE.


def _clean_agy_args(args: Any) -> dict[str, Any]:
    if not isinstance(args, dict):
        return _parse_args(args)
    cleaned: dict[str, Any] = {}
    for k, v in args.items():
        if isinstance(v, str) and len(v) >= 2 and v[0] == '"' and v[-1] == '"':
            try:
                v = json.loads(v)
            except (ValueError, TypeError):
                v = v[1:-1]
        cleaned[k] = v
    return cleaned


def _antigravity_events(tr: _SessionTracker, _opts: dict[str, Any]) -> Callable[[dict[str, Any]], None]:
    s = tr.s
    _META_TOOLS = frozenset({"update_focus", "update_steps"})

    def consume(d: dict[str, Any]) -> None:
        ts = _ms(d.get("created_at"))
        dtype = str(d.get("type") or "")
        status = str(d.get("status") or "").upper()

        if dtype == "USER_INPUT":
            raw = str(d.get("content") or "")
            m = _USER_REQ_RE.search(raw)
            text = m.group(1) if m else raw
            tr.prompted(text, ts)
            return

        if dtype == "PLANNER_RESPONSE":
            if d.get("model"):
                s["model"] = str(d["model"])
            in_tok = float(d["input_tokens"]) if _is_finite_num(d.get("input_tokens")) else 0.0
            cache_tok = float(d["cache_read_tokens"]) if _is_finite_num(d.get("cache_read_tokens")) else 0.0
            out_tok = float(d["output_tokens"]) if _is_finite_num(d.get("output_tokens")) else 0.0
            total_ctx = in_tok + cache_tok + out_tok
            if total_ctx > 0:
                s["context"] = int(total_ctx)
                s["contextWindow"] = 1_000_000
            tr.add_tokens(ts, in_tok + out_tok)

            txt = str(d.get("content") or "").strip()
            if txt:
                s["reply"] = clip(txt, TEXT_MAX)
                tr.message("assistant", txt, ts)

            raw_calls = d.get("tool_calls") if isinstance(d.get("tool_calls"), list) else []
            step_idx = d.get("step_index", 0)
            for idx, tc in enumerate(raw_calls):
                if not isinstance(tc, dict):
                    continue
                name = str(tc.get("name") or "tool")
                args = _clean_agy_args(tc.get("args"))
                # Infer project folder from file/cwd tool arguments when not yet set.
                if not s["cwd"]:
                    p_arg = args.get("Path") or args.get("Cwd") or args.get("path")
                    if isinstance(p_arg, str) and p_arg.startswith("/") and "/.gemini/antigravity/" not in p_arg:
                        parts = [x for x in p_arg.split("/") if x]
                        if len(parts) >= 3:
                            # Use the directory containing the file (or the dir itself)
                            parent_dir = p_arg.rsplit("/", 1)[0] if "." in parts[-1] else p_arg
                            s["cwd"] = parent_dir
                            s["project"] = _base_name(parent_dir)
                if name in _META_TOOLS:
                    continue
                # Normalize PascalCase tool args (Path, CommandLine, query, etc.) for tool_line
                norm_args = {
                    "command": args.get("CommandLine") or args.get("command"),
                    "path": args.get("Path") or args.get("path"),
                    "query": args.get("query") or args.get("Prompt"),
                    "description": args.get("toolSummary") or args.get("Description"),
                }
                tr.called(f"{step_idx}:{idx}", name, norm_args, ts)

            if status == "ERROR":
                s["phase"] = "error"
                s["error"] = clip(txt or "Planner error", 160)
                s["pending"] = []
            elif raw_calls:
                if not s["pending"]:
                    s["phase"] = "thinking"
            elif status == "DONE":
                s["phase"] = "done"
                s["pending"] = []
            else:
                s["phase"] = "thinking"
            tr.touch(ts)
            return

        if dtype == "GENERIC":
            if status in ("DONE", "ERROR"):
                tr.answered(None, ts)
            else:
                tr.touch(ts)
            return

        if dtype == "ERROR_MESSAGE":
            s["phase"] = "error"
            s["error"] = clip(d.get("content"), 160)
            s["pending"] = []
            tr.touch(ts)

    return consume


_PROCESSORS = {
    "claude": _claude_events,
    "codex": _codex_events,
    "dsh": _dsh_events,
    "gemini": _gemini_events,
    "pi": _pi_events,
    "copilot": _copilot_events,
    "kimi": _kimi_events,
    "grok": _grok_events,
    "antigravity": _antigravity_events,
}


def _refresh_metadata(s: dict[str, Any], kind: str, meta: Any, tr: _SessionTracker) -> None:
    if not isinstance(meta, dict):
        return
    if kind == "kimi":
        cwd = meta.get("cwd") if isinstance(meta.get("cwd"), str) and meta.get("cwd") else meta.get("workDir")
        if not s["cwd"] and isinstance(cwd, str) and cwd:
            s["cwd"] = cwd
            s["project"] = _base_name(cwd)
        title = meta.get("title") if isinstance(meta.get("title"), str) and meta.get("title") else meta.get("customTitle")
        if isinstance(title, str) and title:
            s["title"] = clip(title, TITLE_MAX)
        model = meta.get("model") if isinstance(meta.get("model"), str) and meta.get("model") else meta.get("modelAlias")
        if not s["model"] and isinstance(model, str) and model:
            s["model"] = model
        ts = _ms(meta.get("createdAt"))
        if ts:
            if not s["started"] or ts < s["started"]:
                s["started"] = ts
            if ts > s["updated"]:
                s["updated"] = ts
    elif kind == "grok":
        info = meta.get("info") if isinstance(meta.get("info"), dict) else {}
        cwd = info.get("cwd")
        if not s["cwd"] and isinstance(cwd, str) and cwd:
            s["cwd"] = cwd
            s["project"] = _base_name(cwd)
        title = meta.get("generated_title") or meta.get("session_summary") or meta.get("title")
        if isinstance(title, str) and title:
            s["title"] = clip(title, TITLE_MAX)
        cur_model = meta.get("current_model_id")
        if not s["model"] and isinstance(cur_model, str) and cur_model:
            s["model"] = cur_model
        ts = _ms(meta.get("created_at"))
        if ts:
            if not s["started"] or ts < s["started"]:
                s["started"] = ts
            if ts > s["updated"]:
                s["updated"] = ts
        sk = meta.get("session_kind")
        if isinstance(sk, str):
            s["subagent"] = sk.startswith("subagent")
            parent_id = meta.get("parent_session_id")
            s["parent"] = str(parent_id) if (s["subagent"] and parent_id) else ""


class SessionReader:
    """Incremental reader for a single session log."""

    def __init__(
        self,
        kind: str,
        agent: str | None = None,
        session_id: str = "",
        *,
        subagent: bool = False,
        meta: Any = None,
        usage: Any = None,
        now: int | None = None,
    ) -> None:
        processor = _PROCESSORS.get(kind)
        if processor is None:
            raise TypeError(f"Unknown session reader: {kind}")
        self.kind = kind
        self._base = _fresh(agent or kind, session_id)
        self._has_sidecar = kind in ("kimi", "grok")
        self.session: dict[str, Any] = _fresh(agent or kind, session_id) if self._has_sidecar else self._base
        self._tracker = _SessionTracker(self._base)
        self._metadata = meta
        self._default_now = now
        self._consume = processor(self._tracker, {"subagent": subagent})
        self._usage_days: dict[str, tuple[int, float]] = {}
        if kind == "grok" and usage is not None:
            self._refresh_usage(usage)
        self.publish(now if now is not None else _now_ms())

    def _refresh_usage(self, usage: Any) -> None:
        next_days: dict[str, tuple[int, float]] = {}
        turns = usage.get("turns") if isinstance(usage, dict) and isinstance(usage.get("turns"), list) else []
        for turn in turns:
            if not isinstance(turn, dict):
                continue
            ts = _ms(turn.get("endedAt"))
            if not ts:
                continue

            def _pos(k: str) -> float:
                v = turn.get(k)
                return float(v) if (_is_finite_num(v) and v > 0) else 0.0

            key = _day_key(ts)
            prev_ts, prev_tok = next_days.get(key, (ts, 0.0))
            added = max(0.0, _pos("inputTokens") - _pos("cachedReadTokens")) + _pos("outputTokens")
            next_days[key] = (prev_ts, prev_tok + added)
        for day_ts, day_tok in self._usage_days.values():
            self._tracker.adjust_tokens(day_ts, -day_tok)
        for day_ts, day_tok in next_days.values():
            self._tracker.add_tokens(day_ts, day_tok)
        self._usage_days = next_days

    def finalize_usage(self, now_ms: int) -> None:
        self._tracker.finalize_usage(self.session, now_ms)

    def publish(self, now_ms: int) -> dict[str, Any]:
        if self._has_sidecar:
            self.session.update(self._base)
            # shallow-copy mutable lists so callers never alias internal lists
            self.session["pending"] = list(self._base["pending"])
            self.session["messages"] = list(self._base["messages"])
            _refresh_metadata(self.session, self.kind, self._metadata, self._tracker)
        self._tracker.finalize_usage(self.session, now_ms)
        return self.session

    def update(
        self,
        text_or_lines: str | Iterable[str] | None,
        *,
        meta: Any = ...,
        usage: Any = ...,
        now: int | None = None,
    ) -> dict[str, Any]:
        if meta is not ...:
            self._metadata = meta
        for d in _iter_jsonl(text_or_lines):
            if self.kind == "gemini":
                if d.get("sessionId") and not self._base["id"]:
                    self._base["id"] = str(d["sessionId"])
                if d.get("startTime"):
                    self._tracker.touch(_ms(d["startTime"]))
                msgs = d.get("messages")
                if isinstance(msgs, list):
                    for m in msgs:
                        if isinstance(m, dict):
                            self._consume(m)
                elif d.get("type"):
                    self._consume(d)
            else:
                self._consume(d)
        if self.kind == "grok" and usage is not ...:
            self._refresh_usage(usage)
        ts = now if now is not None else (self._default_now if self._default_now is not None else _now_ms())
        return self.publish(ts)


def create_session_reader(
    kind: str,
    agent: str | None = None,
    session_id: str = "",
    *,
    subagent: bool = False,
    meta: Any = None,
    usage: Any = None,
    now: int | None = None,
) -> SessionReader:
    return SessionReader(kind, agent, session_id, subagent=subagent, meta=meta, usage=usage, now=now)


def read_claude(text: str, agent: str = "claude", session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("claude", agent, session_id, **opts).update(text)


def read_codex(text: str, session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("codex", "codex", session_id, **opts).update(text)


def read_dsh(text: str, session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("dsh", "dsh", session_id, **opts).update(text)


def read_gemini(text: str, agent: str = "gemini", session_id: str = "", **opts: Any) -> dict[str, Any]:
    payload: Any = text
    if isinstance(text, str):
        try:
            doc = json.loads(text)
            if isinstance(doc, dict) and isinstance(doc.get("messages"), list):
                session_id = str(doc.get("sessionId") or session_id)
                payload = [json.dumps(doc)]
        except (ValueError, TypeError):
            pass
    return create_session_reader("gemini", agent, session_id, **opts).update(payload)


def read_pi(text: str, agent: str = "pi", session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("pi", agent, session_id, **opts).update(text)


def read_copilot(text: str, session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("copilot", "copilot", session_id, **opts).update(text)


def read_kimi(text: str, session_id: str = "", meta: Any = None, **opts: Any) -> dict[str, Any]:
    return create_session_reader("kimi", "kimi", session_id, meta=meta, **opts).update(text)


def read_grok(text: str, session_id: str = "", meta: Any = None, **opts: Any) -> dict[str, Any]:
    return create_session_reader("grok", "grok", session_id, meta=meta, **opts).update(text)


def read_antigravity(text: str, session_id: str = "", **opts: Any) -> dict[str, Any]:
    return create_session_reader("antigravity", "antigravity", session_id, **opts).update(text)
