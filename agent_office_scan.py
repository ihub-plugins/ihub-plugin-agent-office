"""Incremental filesystem scanner for local coding-agent sessions.

Ported from magpie-agent-office's ``lib/scan.mjs``:
- Discovers session files across Claude Code, Codex, DeepSeek Harness (DSH),
  Gemini CLI, Qwen Code, Pi, omp (including profiles), GitHub Copilot CLI,
  Kimi Code, Grok Build, Qoder, Qoder-CN, WorkBuddy, and CodeBuddy.
- Keeps per-file byte cursors and incremental UTF-8 / JSON framing state so
  normal polls only read appended bytes.
- Verifies bounded 64-byte prefix & tail witnesses to detect truncate-and-regrow.
- Tracks sidecar revisions (Kimi ``state.json``, Grok ``summary.json`` and
  ``usage.json``) and Codex's incremental ``session_index.jsonl`` titles.
- Checks Claude-family PID files (``sessions/<pid>.json``) to mark orphaned
  mid-turn sessions as ``aborted``.
"""

from __future__ import annotations

import codecs
import errno
import json
import os
import pathlib
import re
import sys
import threading
import time
from typing import Any, Callable, Iterator

_HERE = pathlib.Path(__file__).resolve().parent
if str(_HERE) not in sys.path:
    sys.path.insert(0, str(_HERE))

import agent_office_readers as R  # noqa: E402
import agent_office_sqlite as SQL  # noqa: E402

READ_CHUNK = 64 * 1024
GUARD_BYTES = 64
ZSTD_MAX = 8 * 1024 * 1024
ZSTD_EVERY = 4000  # ms
META_MAX = 256 * 1024
USAGE_MAX = 32 * 1024 * 1024
GONE_AFTER = 10_000  # ms
MIDTURN = frozenset({"thinking", "tool", "approval", "ask"})

_CODEX_UUID_RE = re.compile(
    r"-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:_[^.]*)?\.jsonl$",
    re.IGNORECASE,
)
_PI_PREFIX_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T[^_]+_")
_PID_JSON_RE = re.compile(r"^\d+\.json$")


class ExtendedTail(Exception):
    """Raised when non-whitespace extends a speculatively committed EOF record."""


def _env(key: str) -> str:
    return (os.environ.get(key) or "").strip()


def _home(*parts: str) -> str:
    base = _env("HOME") or str(pathlib.Path.home())
    return os.path.join(base, *parts)


def _expand(path: str) -> str:
    if path.startswith("~/"):
        return _home(path[2:])
    return path


def _agent_home(env_var: str, *fallback: str) -> str:
    val = _env(env_var)
    if val:
        return _expand(val)
    return _home(*fallback)


def _omp_profiles(omp_root: str) -> list[dict[str, Any]]:
    out: list[dict[str, Any]] = []
    profiles_dir = os.path.join(omp_root, "profiles")
    try:
        entries = list(os.scandir(profiles_dir))
    except OSError:
        return out
    for entry in entries:
        try:
            if not entry.is_dir():
                continue
        except OSError:
            continue
        out.append(
            {
                "agent": "omp",
                "kind": "pi",
                "root": os.path.join(profiles_dir, entry.name, "agent", "sessions"),
                "depth": 1,
                "match": lambda n, _p="": n.endswith(".jsonl"),
                "profile": entry.name,
            }
        )
    return out


def sources() -> list[dict[str, Any]]:
    """Return the list of local session-file source descriptors."""
    claude = _agent_home("CLAUDE_CONFIG_DIR", ".claude")
    codex = _agent_home("CODEX_HOME", ".codex")
    dsh = _agent_home("DSH_HOME", ".dsh")
    pi = _expand(_env("PI_CODING_AGENT_DIR")) if _env("PI_CODING_AGENT_DIR") else _home(".pi", "agent")
    omp = _agent_home("OMP_HOME", ".omp")
    kimi = _agent_home("KIMI_CODE_HOME", ".kimi-code")
    grok = _agent_home("GROK_HOME", ".grok")
    copilot = _agent_home("COPILOT_HOME", ".copilot")
    qoder = _home(".qoder")
    qodercn = _home(".qoder-cn")
    workbuddy = _home(".workbuddy")
    codebuddy = _home(".codebuddy")
    antigravity = _agent_home("ANTIGRAVITY_HOME", ".gemini", "antigravity")

    def is_jsonl(n: str, _p: str = "") -> bool:
        return n.endswith(".jsonl")

    return [
        {
            "agent": "claude",
            "kind": "claude",
            "root": os.path.join(claude, "projects"),
            "depth": 1,
            "match": is_jsonl,
            "live": os.path.join(claude, "sessions"),
        },
        {
            "agent": "claude",
            "kind": "claude",
            "root": os.path.join(claude, "projects"),
            "depth": 3,
            "match": lambda n, p="": n.endswith(".jsonl") and os.path.basename(os.path.dirname(p)) == "subagents",
            "subagent": True,
        },
        {
            "agent": "codex",
            "kind": "codex",
            "root": os.path.join(codex, "sessions"),
            "depth": 3,
            "match": lambda n, _p="": n.startswith("rollout-") and n.endswith(".jsonl"),
        },
        {
            "agent": "dsh",
            "kind": "dsh",
            "root": os.path.join(dsh, "sessions"),
            "depth": 2,
            "match": lambda n, _p="": n in ("session.v4.jsonl.zstd", "session.v4.jsonl"),
        },
        {
            "agent": "gemini",
            "kind": "gemini",
            "root": _home(".gemini", "tmp"),
            "depth": 2,
            "match": lambda n, _p="": n.startswith("session-") and (n.endswith(".json") or n.endswith(".jsonl")),
        },
        {
            "agent": "qwen",
            "kind": "gemini",
            "root": _home(".qwen", "tmp"),
            "depth": 2,
            "match": lambda n, _p="": n.startswith("session-") and (n.endswith(".json") or n.endswith(".jsonl")),
        },
        {
            "agent": "pi",
            "kind": "pi",
            "root": os.path.join(pi, "sessions"),
            "depth": 1,
            "match": is_jsonl,
        },
        {
            "agent": "omp",
            "kind": "pi",
            "root": os.path.join(omp, "agent", "sessions"),
            "depth": 1,
            "match": is_jsonl,
        },
        *_omp_profiles(omp),
        {
            "agent": "kimi",
            "kind": "kimi",
            "root": os.path.join(kimi, "sessions"),
            "depth": 4,
            "match": lambda n, _p="": n == "wire.jsonl",
            "meta": lambda p: os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(p))), "state.json"),
        },
        {
            "agent": "grok",
            "kind": "grok",
            "root": os.path.join(grok, "sessions"),
            "depth": 2,
            "match": lambda n, _p="": n == "updates.jsonl",
            "meta": lambda p: os.path.join(os.path.dirname(p), "summary.json"),
            "usage": lambda p: os.path.join(os.path.dirname(p), "usage.json"),
        },
        {
            "agent": "copilot",
            "kind": "copilot",
            "root": os.path.join(copilot, "session-state"),
            "depth": 1,
            "match": lambda n, _p="": n == "events.jsonl",
        },
        {
            "agent": "qoder",
            "kind": "claude",
            "root": os.path.join(qoder, "projects"),
            "depth": 1,
            "match": is_jsonl,
            "live": os.path.join(qoder, "sessions"),
        },
        {
            "agent": "qoder-cn",
            "kind": "claude",
            "root": os.path.join(qodercn, "projects"),
            "depth": 1,
            "match": is_jsonl,
            "live": os.path.join(qodercn, "sessions"),
        },
        {
            "agent": "workbuddy",
            "kind": "claude",
            "root": os.path.join(workbuddy, "projects"),
            "depth": 1,
            "match": is_jsonl,
            "live": os.path.join(workbuddy, "sessions"),
        },
        {
            "agent": "codebuddy",
            "kind": "claude",
            "root": os.path.join(codebuddy, "projects"),
            "depth": 1,
            "match": is_jsonl,
            "live": os.path.join(codebuddy, "sessions"),
        },
        {
            "agent": "antigravity",
            "kind": "antigravity",
            "root": os.path.join(antigravity, "brain"),
            "depth": 3,
            "match": lambda n, p="": n == "transcript.jsonl" and os.path.basename(os.path.dirname(p)) == "logs",
        },
    ]


def _stat_info(path: str, st: os.stat_result) -> dict[str, Any]:
    return {
        "path": path,
        "size": st.st_size,
        "mtime": int(st.st_mtime * 1000),
        "ctime": int(st.st_ctime * 1000),
        "dev": st.st_dev,
        "ino": st.st_ino,
        "birthtime": int(getattr(st, "st_birthtime", 0.0) * 1000),
    }


def _walk(root: str, depth: int, match: Callable[[str, str], bool], since_ms: int, out: list[dict[str, Any]]) -> None:
    try:
        entries = list(os.scandir(root))
    except OSError:
        return
    for entry in entries:
        path = entry.path
        if depth > 0:
            try:
                if not entry.is_dir(follow_symlinks=False):
                    continue
            except OSError:
                continue
            _walk(path, depth - 1, match, since_ms, out)
        else:
            try:
                if not entry.is_file(follow_symlinks=True):
                    continue
                if not match(entry.name, path):
                    continue
                st = entry.stat(follow_symlinks=True)
            except OSError:
                continue
            mtime_ms = int(st.st_mtime * 1000)
            if mtime_ms >= since_ms:
                out.append(_stat_info(path, st))


def _new_framing() -> dict[str, Any]:
    return {
        "started": False,
        "quoted": False,
        "escape": False,
        "depth": 0,
        "complete": False,
        "invalid": False,
    }


def _frame_part(state: dict[str, Any], text: str) -> None:
    for ch in text:
        if state["invalid"]:
            return
        if not state["started"]:
            if ch.isspace():
                continue
            state["started"] = True
            if ch != "{":
                state["invalid"] = True
                return
            state["depth"] = 1
        elif state["complete"]:
            if not ch.isspace():
                state["invalid"] = True
        elif state["quoted"]:
            if state["escape"]:
                state["escape"] = False
            elif ch == "\\":
                state["escape"] = True
            elif ch == '"':
                state["quoted"] = False
        elif ch == '"':
            state["quoted"] = True
        elif ch in ("{", "["):
            state["depth"] += 1
        elif ch in ("}", "]"):
            state["depth"] -= 1
            if state["depth"] == 0:
                state["complete"] = True


def _new_cursor() -> dict[str, Any]:
    return {
        "offset": 0,
        "decoder": codecs.getincrementaldecoder("utf-8")(errors="replace"),
        "parts": [],
        "framed_parts": 0,
        "frame": _new_framing(),
        "committed_tail": False,
        "prefix": b"",
        "tail": b"",
    }


def _append_witness_matches(f: dict[str, Any], c: dict[str, Any]) -> bool:
    try:
        fd = os.open(f["path"], os.O_RDONLY)
    except OSError:
        return False
    try:
        st = os.fstat(fd)
        if st.st_dev != f["dev"] or st.st_ino != f["ino"] or st.st_size < c["offset"]:
            return False
        prefix: bytes = c["prefix"]
        if prefix:
            got = os.pread(fd, len(prefix), 0)
            if got != prefix:
                return False
        tail: bytes = c["tail"]
        if c["offset"] > len(prefix) and tail:
            got_tail = os.pread(fd, len(tail), c["offset"] - len(tail))
            if got_tail != tail:
                return False
        return True
    except OSError:
        return False
    finally:
        os.close(fd)


def _read_appended(f: dict[str, Any], c: dict[str, Any]) -> Iterator[str]:
    fd = os.open(f["path"], os.O_RDONLY)
    try:
        st = os.fstat(fd)
        if st.st_dev != f["dev"] or st.st_ino != f["ino"] or st.st_size < c["offset"]:
            raise OSError("session file changed while opening")
        while c["offset"] < f["size"]:
            to_read = min(READ_CHUNK, f["size"] - c["offset"])
            block = os.pread(fd, to_read, c["offset"])
            if not block:
                break
            c["offset"] += len(block)
            if len(c["prefix"]) < GUARD_BYTES:
                need = GUARD_BYTES - len(c["prefix"])
                c["prefix"] += block[:need]
            if len(block) >= GUARD_BYTES:
                c["tail"] = block[-GUARD_BYTES:]
            else:
                c["tail"] = (c["tail"] + block)[-GUARD_BYTES:]
            text = c["decoder"].decode(block, final=False)
            start = 0
            text_len = len(text)
            while start < text_len:
                end = text.find("\n", start)
                part = text[start:] if end < 0 else text[start:end]
                if c["committed_tail"]:
                    if part.strip():
                        raise ExtendedTail()
                    if end >= 0:
                        c["committed_tail"] = False
                elif end >= 0:
                    c["parts"].append(part)
                    line = "".join(c["parts"])
                    c["parts"] = []
                    c["framed_parts"] = 0
                    c["frame"] = _new_framing()
                    yield line
                elif part:
                    c["parts"].append(part)
                if end < 0:
                    break
                start = end + 1

        while c["framed_parts"] < len(c["parts"]):
            _frame_part(c["frame"], c["parts"][c["framed_parts"]])
            c["framed_parts"] += 1

        frame = c["frame"]
        if not c["committed_tail"] and frame["complete"] and not frame["invalid"] and not frame["quoted"]:
            tail_str = "".join(c["parts"])
            complete = False
            try:
                record = json.loads(tail_str)
                complete = isinstance(record, dict)
            except (ValueError, TypeError):
                frame["invalid"] = True
            if complete:
                c["parts"] = []
                c["framed_parts"] = 0
                c["frame"] = _new_framing()
                c["committed_tail"] = True
                yield tail_str
    finally:
        os.close(fd)


def _decompress_zstd(path: str) -> str:
    raw = pathlib.Path(path).read_bytes()
    try:
        from compression import zstd as _stdlib_zstd  # Python 3.14+

        return _stdlib_zstd.decompress(raw).decode("utf-8", errors="replace")
    except ImportError:
        pass
    try:
        import zstandard  # optional third-party package

        return zstandard.ZstdDecompressor().decompress(raw).decode("utf-8", errors="replace")
    except ImportError as exc:
        raise RuntimeError("zstd decompression unavailable") from exc


def _pid_alive(pid: int) -> bool:
    if pid <= 0:
        return False
    try:
        os.kill(pid, 0)
        return True
    except OSError as exc:
        return exc.errno != errno.ESRCH


class _ProcessTracker:
    """Tracks Claude-family ``sessions/<pid>.json`` files for liveness."""

    def __init__(self) -> None:
        self._dirs: dict[str, dict[str, Any]] = {}

    def running(self, directory: str) -> set[str] | None:
        state = self._dirs.get(directory)
        if state is None:
            state = {"kept": False, "files": {}}
            self._dirs[directory] = state
        try:
            names = os.listdir(directory)
        except OSError:
            return None
        seen: set[str] = set()
        platform_name = "darwin" if sys.platform == "darwin" else ("win32" if os.name == "nt" else sys.platform)
        for name in names:
            if not _PID_JSON_RE.match(name):
                continue
            seen.add(name)
            path = os.path.join(directory, name)
            try:
                st = os.stat(path)
            except OSError:
                continue
            mtime = int(st.st_mtime * 1000)
            entry = state["files"].get(name)
            if entry is None or entry["mtime"] != mtime:
                try:
                    data = json.loads(pathlib.Path(path).read_text(encoding="utf-8"))
                except (OSError, ValueError):
                    state["files"].pop(name, None)
                    return None
                if not isinstance(data, dict):
                    state["files"].pop(name, None)
                    return None
                domain = data.get("pidDomain")
                here = (not domain) or (domain == platform_name)
                try:
                    pid = int(data.get("pid") or 0)
                except (TypeError, ValueError):
                    pid = 0
                entry = {"mtime": mtime, "pid": pid, "id": str(data.get("sessionId") or ""), "here": here}
                state["files"][name] = entry
            if entry["id"] and entry["pid"] > 0:
                state["kept"] = True
        for name in list(state["files"].keys()):
            if name not in seen:
                state["files"].pop(name, None)
        if not state["kept"]:
            return None
        ids: set[str] = set()
        for entry in state["files"].values():
            if entry["id"] and (not entry["here"] or _pid_alive(entry["pid"])):
                ids.add(entry["id"])
        return ids


def _id_of(src: dict[str, Any], path: str) -> str:
    name = os.path.basename(path)
    kind = src["kind"]
    if kind == "dsh":
        return os.path.basename(os.path.dirname(path))
    if kind == "codex":
        m = _CODEX_UUID_RE.search(name)
        return m.group(1) if m else name
    if kind in ("grok", "copilot"):
        return os.path.basename(os.path.dirname(path))
    if kind == "kimi":
        child = os.path.basename(os.path.dirname(path))
        session = os.path.basename(os.path.dirname(os.path.dirname(os.path.dirname(path))))
        return session if child == "main" else f"{session}/{child}"
    if kind == "antigravity":
        # .../<conversation-id>/.system_generated/logs/transcript.jsonl
        return os.path.basename(os.path.dirname(os.path.dirname(os.path.dirname(path))))
    stem = re.sub(r"\.jsonl?$", "", name)
    return _PI_PREFIX_RE.sub("", stem)


def _parent_of(src: dict[str, Any], path: str, session_id: str) -> str:
    if src["kind"] == "claude" and src.get("subagent"):
        return os.path.basename(os.path.dirname(os.path.dirname(path)))
    if "/" in session_id:
        return session_id.rsplit("/", 1)[0]
    return ""


def _read_meta(src: dict[str, Any], path: str, field: str = "meta") -> Any:
    fn = src.get(field)
    if not callable(fn):
        return None
    try:
        target = fn(path)
        st = os.stat(target)
        limit = USAGE_MAX if field == "usage" else META_MAX
        if not os.path.isfile(target) or st.st_size > limit:
            return None
        return json.loads(pathlib.Path(target).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None


def _sidecars_sig(src: dict[str, Any], path: str) -> str:
    parts: list[str] = []
    for field in ("meta", "usage"):
        fn = src.get(field)
        if not callable(fn):
            parts.append("")
            continue
        try:
            st = os.stat(fn(path))
            parts.append(f"{st.st_size}:{int(st.st_mtime * 1000)}:{int(st.st_ctime * 1000)}")
        except OSError:
            parts.append("missing")
    return "|".join(parts)


def _read_whole(src: dict[str, Any], text: str, session_id: str, meta: Any, now_ms: int, usage: Any) -> dict[str, Any]:
    kind = src["kind"]
    agent = src["agent"]
    if kind == "claude":
        return R.read_claude(text, agent, session_id, subagent=bool(src.get("subagent")), now=now_ms)
    if kind == "codex":
        return R.read_codex(text, session_id, now=now_ms)
    if kind == "dsh":
        return R.read_dsh(text, session_id, now=now_ms)
    if kind == "gemini":
        return R.read_gemini(text, agent, session_id, now=now_ms)
    if kind == "pi":
        return R.read_pi(text, agent, session_id, now=now_ms)
    if kind == "copilot":
        return R.read_copilot(text, session_id, now=now_ms)
    if kind == "kimi":
        return R.read_kimi(text, session_id, meta=meta, now=now_ms)
    if kind == "grok":
        return R.read_grok(text, session_id, meta=meta, usage=usage, now=now_ms)
    if kind == "antigravity":
        return R.read_antigravity(text, session_id, now=now_ms)
    raise TypeError(f"Unknown session kind: {kind}")


def _codex_titles(was: dict[str, Any] | None) -> dict[str, Any]:
    codex_dir = _expand(_env("CODEX_HOME")) if _env("CODEX_HOME") else _home(".codex")
    path = os.path.join(codex_dir, "session_index.jsonl")
    try:
        st = os.stat(path)
        f = _stat_info(path, st)
    except OSError:
        return {"titles": {}}
    same = (
        was is not None
        and was.get("path") == path
        and was.get("dev") == f["dev"]
        and was.get("ino") == f["ino"]
        and was.get("birthtime") == f["birthtime"]
    )
    if same and was["size"] == f["size"] and was["mtime"] == f["mtime"] and was["ctime"] == f["ctime"]:
        return was
    reusable = (
        same
        and was.get("cursor") is not None
        and f["size"] > was["size"]
        and f["size"] >= was["cursor"]["offset"]
        and _append_witness_matches(f, was["cursor"])
    )
    state = was if reusable else {"cursor": _new_cursor(), "titles": {}}

    def consume() -> None:
        for line in _read_appended(f, state["cursor"]):
            try:
                d = json.loads(line)
                if isinstance(d, dict) and d.get("id") and d.get("thread_name"):
                    state["titles"][str(d["id"])] = str(d["thread_name"]).strip()
            except (ValueError, TypeError):
                pass

    try:
        consume()
    except ExtendedTail:
        if reusable:
            state = {"cursor": _new_cursor(), "titles": {}}
            consume()
        else:
            return was or {"titles": {}}
    except OSError:
        return was or {"titles": {}}
    state.update(f)
    return state


def from_files(s: dict[str, Any], text: bool) -> dict[str, Any]:
    """Convert a scanned session dict into the payload shape expected by the frontend."""
    pending = s.get("pending") or []
    pending_since = pending[0].get("at", 0) if pending and isinstance(pending[0], dict) else 0
    project = s.get("project") or ""
    msgs = s.get("messages")
    return {
        "key": s["key"],
        "source": "files",
        "agent": s["agent"],
        "session": s["id"],
        "cwd": s.get("cwd") or "",
        "project": project,
        "title": (s.get("title") or project) if text else project,
        "query": s.get("query", "") if text else "",
        "model": s.get("model", ""),
        "started": s.get("started", 0),
        "updated": max(s.get("updated", 0) or 0, s.get("touched", 0) or 0),
        "touched": s.get("touched", 0),
        "phase": s.get("phase") or "done",
        "step": s.get("step", "") if text else (s.get("stepName") or ""),
        "reply": s.get("reply", "") if text else "",
        "error": s.get("error", "") if text else "",
        "pendingSince": pending_since,
        "turns": s.get("turns", 0),
        "subagent": s.get("subagent") is True,
        "parent": s.get("parent") or "",
        "profile": s.get("profile") or "",
        "messages": msgs[-8:] if (text and isinstance(msgs, list)) else [],
        "tokensToday": int(s.get("tokensToday") or 0),
        "turnsToday": int(s.get("turnsToday") or 0),
        "context": int(s.get("context") or 0),
        "contextWindow": int(s.get("contextWindow") or 0),
    }


class Scanner:
    """Thread-safe incremental session scanner."""

    def __init__(
        self,
        *,
        days: float = 2.0,
        max_sessions: int = 40,
        zstd_max: int = ZSTD_MAX,
        zstd_every: int = ZSTD_EVERY,
        custom_sources: list[dict[str, Any]] | None = None,
        include_sqlite: bool | None = None,
        sqlite_scanner: SQL.SqliteScanner | None = None,
    ) -> None:
        self.days = days
        self.max_sessions = max_sessions
        self.zstd_max = zstd_max
        self.zstd_every = zstd_every
        self._custom_sources = custom_sources
        self._include_sqlite = (custom_sources is None) if include_sqlite is None else include_sqlite
        self._sqlite = sqlite_scanner if sqlite_scanner is not None else SQL.SqliteScanner()
        self._files: dict[str, dict[str, Any]] = {}
        self._procs = _ProcessTracker()
        self._title_cache: dict[str, Any] | None = None
        self._lock = threading.Lock()

    def _finish(self, s: dict[str, Any], f: dict[str, Any]) -> dict[str, Any]:
        src = f["src"]
        if not s.get("id"):
            s["id"] = _id_of(src, f["path"])
        if src.get("subagent"):
            s["subagent"] = True
            if not s.get("parent"):
                s["parent"] = _parent_of(src, f["path"], s["id"])
        if src["kind"] == "kimi" and s.get("subagent") and not s.get("parent"):
            s["parent"] = _parent_of(src, f["path"], s["id"])
        if src.get("profile"):
            s["profile"] = src["profile"]
        if not s.get("updated"):
            s["updated"] = f["mtime"]
        s["touched"] = f["mtime"]
        s["key"] = f"{s['agent']}|{s['id']}"
        return s

    def _read_one(self, f: dict[str, Any], was: dict[str, Any] | None, now_ms: int) -> dict[str, Any]:
        src = f["src"]
        session_id = _id_of(src, f["path"])
        sig = f["metadata"].split("|")
        before = was["metadata"].split("|") if (was and "metadata" in was) else None
        compressed = f["path"].endswith(".zstd")
        document = src["kind"] == "gemini" and f["path"].endswith(".json")
        if compressed or document:
            if compressed and f["size"] > self.zstd_max:
                return {**f, "session": was.get("session") if was else None, "decodedAt": now_ms}
            text = _decompress_zstd(f["path"]) if compressed else pathlib.Path(f["path"]).read_text(
                encoding="utf-8", errors="replace"
            )
            s = _read_whole(
                src,
                text,
                session_id,
                _read_meta(src, f["path"]),
                now_ms,
                _read_meta(src, f["path"], "usage"),
            )
            s["path"] = f["path"]
            return {
                "size": f["size"],
                "mtime": f["mtime"],
                "ctime": f["ctime"],
                "dev": f["dev"],
                "ino": f["ino"],
                "birthtime": f["birthtime"],
                "session": self._finish(s, f),
                "decodedAt": now_ms,
            }

        same_file = (
            was is not None
            and was.get("dev") == f["dev"]
            and was.get("ino") == f["ino"]
            and was.get("birthtime") == f["birthtime"]
        )
        rewritten = same_file and f["size"] == was["size"] and (
            f["mtime"] != was["mtime"] or f["ctime"] != was["ctime"]
        )
        reusable = (
            same_file
            and was.get("reader") is not None
            and was.get("cursor") is not None
            and f["size"] >= was["cursor"]["offset"]
            and not rewritten
            and (f["size"] == was["cursor"]["offset"] or _append_witness_matches(f, was["cursor"]))
        )
        c: dict[str, Any] = (
            was
            if reusable
            else {
                "reader": R.create_session_reader(
                    src["kind"], src["agent"], session_id, subagent=bool(src.get("subagent"))
                ),
                "cursor": _new_cursor(),
            }
        )
        update_kwargs: dict[str, Any] = {"now": now_ms}
        if not reusable or not before or before[0] != sig[0]:
            update_kwargs["meta"] = _read_meta(src, f["path"])
        if not reusable or not before or before[1] != sig[1]:
            update_kwargs["usage"] = _read_meta(src, f["path"], "usage")
        try:
            c["reader"].update(_read_appended(f, c["cursor"]), **update_kwargs)
        except ExtendedTail:
            if not reusable:
                raise
            c = {
                "reader": R.create_session_reader(
                    src["kind"], src["agent"], session_id, subagent=bool(src.get("subagent"))
                ),
                "cursor": _new_cursor(),
            }
            c["reader"].update(
                _read_appended(f, c["cursor"]),
                meta=_read_meta(src, f["path"]),
                usage=_read_meta(src, f["path"], "usage"),
                now=now_ms,
            )
        c.update(
            {
                "size": f["size"],
                "mtime": f["mtime"],
                "ctime": f["ctime"],
                "dev": f["dev"],
                "ino": f["ino"],
                "birthtime": f["birthtime"],
                "decodedAt": now_ms,
            }
        )
        c["session"] = self._finish({**c["reader"].session, "path": f["path"]}, f)
        return c

    def scan(
        self,
        now_ms: int | None = None,
        *,
        days: float | None = None,
        max_sessions: int | None = None,
    ) -> list[dict[str, Any]]:
        with self._lock:
            now = now_ms if now_ms is not None else int(time.time() * 1000)
            window_days = self.days if days is None else days
            cap = self.max_sessions if max_sessions is None else max_sessions
            since_ms = now - int(window_days * 86_400_000)
            srcs = self._custom_sources if self._custom_sources is not None else sources()

            found: list[dict[str, Any]] = []
            for src in srcs:
                if not os.path.exists(src["root"]):
                    continue
                got: list[dict[str, Any]] = []
                _walk(src["root"], src["depth"], src["match"], since_ms, got)
                for f in got:
                    f["src"] = src
                    found.append(f)

            found.sort(key=lambda item: item["mtime"], reverse=True)
            keep = found[:cap]
            live_paths = {f["path"] for f in keep}
            for p in list(self._files.keys()):
                if p not in live_paths:
                    self._files.pop(p, None)

            out: list[dict[str, Any]] = []
            running_cache: dict[str, set[str] | None] = {}
            titles: dict[str, str] | None = None

            for f in keep:
                c = self._files.get(f["path"])
                metadata = _sidecars_sig(f["src"], f["path"])
                changed = (
                    c is None
                    or c.get("size") != f["size"]
                    or c.get("mtime") != f["mtime"]
                    or c.get("ctime") != f["ctime"]
                    or c.get("dev") != f["dev"]
                    or c.get("ino") != f["ino"]
                    or c.get("birthtime") != f["birthtime"]
                    or c.get("metadata") != metadata
                    or (c.get("cursor") is not None and c["cursor"]["offset"] < f["size"])
                )
                if changed:
                    is_zstd = f["path"].endswith(".zstd")
                    if is_zstd and c and c.get("session") and (now - c.get("decodedAt", 0) < self.zstd_every):
                        c["session"]["touched"] = max(c["session"].get("touched", 0), f["mtime"])
                    else:
                        try:
                            c = self._read_one({**f, "metadata": metadata}, c, now)
                            c["metadata"] = metadata
                            self._files[f["path"]] = c
                        except Exception:  # noqa: BLE001 — keep last good state on transient read failure
                            if not c or not c.get("session"):
                                continue
                if not c or not c.get("session"):
                    continue

                if c.get("reader") is not None:
                    c["reader"].finalize_usage(now)
                    s = self._finish({**c["reader"].session, "path": f["path"]}, f)
                else:
                    s = dict(c["session"])
                c["session"] = s

                if s["agent"] == "codex":
                    if titles is None:
                        self._title_cache = _codex_titles(self._title_cache)
                        titles = self._title_cache.get("titles", {})
                    title = titles.get(s["id"])
                    if title:
                        s["title"] = (title[:47] + "…") if len(title) > 48 else title

                live_dir = f["src"].get("live")
                if live_dir and s.get("phase") in MIDTURN and (now - f["mtime"]) >= GONE_AFTER:
                    if live_dir not in running_cache:
                        running_cache[live_dir] = self._procs.running(live_dir)
                    ids = running_cache[live_dir]
                    if ids is not None and s["id"] not in ids:
                        out.append({**s, "phase": "aborted", "pending": [], "gone": True})
                        continue
                out.append(s)

            if self._include_sqlite:
                sql_sessions = self._sqlite.scan(since_ms=since_ms, now_ms=now, limit=cap)
                if sql_sessions:
                    out.extend(sql_sessions)
                    out.sort(
                        key=lambda item: max(int(item.get("touched") or 0), int(item.get("updated") or 0)),
                        reverse=True,
                    )
                    out = out[:cap]
            return out

    def snapshot(
        self,
        *,
        text: bool = True,
        now_ms: int | None = None,
        days: float | None = None,
        max_sessions: int | None = None,
    ) -> dict[str, Any]:
        now = now_ms if now_ms is not None else int(time.time() * 1000)
        sessions: list[dict[str, Any]] = []
        seen: set[str] = set()
        for s in self.scan(now, days=days, max_sessions=max_sessions):
            if s["key"] in seen:
                continue
            seen.add(s["key"])
            sessions.append(from_files(s, text))
        return {"v": 2, "written": now, "text": bool(text), "sessions": sessions}
