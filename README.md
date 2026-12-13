# Agent Office (`agent-office`)

A live 3D / ISO / 2D office and grouped activity workbench for the coding agents running on **this**
machine — a third-party [ihub](https://github.com/inkandcoin/ihub) plugin (`schema: 1`,
`min_ihub: 0.1.0`).

It reads the session files each agent already writes (Claude Code, Codex, Gemini CLI, Pi, Kimi,
Cindy, …) and turns them into a room: an agent walks in when it starts working, sits at a desk while
it runs a tool, raises a hand when it needs you. No proxy, no external runtime, nothing leaves the
machine.

Ported from [QingJ01/magpie-agent-office](https://github.com/QingJ01/magpie-agent-office) (MIT).
This repository used to live as `agent-office/` inside
[`ihub-plugins/ihub-plugins`](https://github.com/ihub-plugins/ihub-plugins) and releases on its own tag line
from 0.1.3 on.

## Features

- **Real 3D (WebGL)** office with six procedural scenes (`office`, `station`, `cafe`, `castle`,
  `pirate`, `graveyard`), orbit camera, shadows, and three quality presets.
- **ISO / 2D Canvas** fallback with five activity venues, an office cat, day/night window lighting,
  and a drag/zoom camera.
- **Grouped workbench** — `Need you` → `Working` → `Done` — with agent / subagent / idle filters,
  today's counters (turns, tokens, agents), a per-turn context bar, the recent conversation drawer,
  in-page alerts, a picture-in-picture stage, and 9 UI languages.
- **Phases, not just "running"** — raw `phase` is one of `thinking`, `tool`, `ask`, `approval`,
  `done`, `error`, `aborted`; the workbench reads them as thinking · executing · replying ·
  waiting for you · done · error/stopped, and adds "stuck / no progress" once a turn goes quiet.
- **ihub native faces** — panel, wall card, HTTP API, MCP tool and CLI, all from one manifest.

## Supported agents

Session files are read **incrementally** (byte offsets and parser state survive between polls), so a
long transcript is not re-parsed on every tick.

| Agent | Source |
| --- | --- |
| Claude Code | `~/.claude/projects/*/*.jsonl`, `subagents/*.jsonl`, `sessions/<pid>.json` liveness |
| Codex | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl`, `session_index.jsonl` |
| DeepSeek Harness (DSH) | `~/.dsh/sessions/*/*/session.v4.jsonl[.zstd]` |
| Gemini CLI / Qwen Code | `~/.gemini/tmp/*/chats/session-*`, `~/.qwen/tmp/*/chats/session-*` |
| Pi / omp | `~/.pi/agent/sessions/*/*.jsonl`, `~/.omp/agent/sessions/*/*.jsonl`, `~/.omp/profiles/*/agent/sessions` |
| GitHub Copilot CLI | `~/.copilot/session-state/*/events.jsonl` |
| Kimi Code | `~/.kimi-code/sessions/*/*/agents/*/wire.jsonl` + `state.json` |
| Grok Build | `~/.grok/sessions/*/*/updates.jsonl` + `summary.json` + `usage.json` |
| Qoder / Qoder-CN / WorkBuddy / CodeBuddy | `projects/*/*.jsonl` |
| Cindy | `~/Library/Application Support/CindyGlobal/cindy-*.db` (read-only SQLite) |
| Hermes Agent | `~/.hermes/state.db` (read-only SQLite) |
| Antigravity | `~/.gemini/antigravity/brain/*/.system_generated/logs/transcript.jsonl` |

Standard overrides are honoured: `CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `DSH_HOME`,
`PI_CODING_AGENT_DIR`, `OMP_HOME`, `KIMI_CODE_HOME`, `GROK_HOME`, `COPILOT_HOME`,
`ANTIGRAVITY_HOME`, `CINDY_HOME`, `HERMES_HOME`. SQLite sources are only opened `mode=ro`.

## Install

```bash
ihub plugin install agent-office                     # by id, through the registry (pinned tag)
ihub plugin install ihub-plugins/ihub-plugin-agent-office@v0.1.3   # straight from this repo
ihub plugin install . --id agent-office --force      # from a local checkout
```

Then open the workbench and pick **Agent Office** from the launcher. The panel is served at
`/api/plugins/agent-office/panel` (on its own origin, `<id>.plugins.localhost:<port>`, when panel
isolation is on).

## Surfaces

### Panel

The office itself: scene switcher (3D / ISO / 2D), scene picker, quality, filters, settings drawer,
conversation drawer, alerts, and an optional floating (picture-in-picture) stage.

### Wall card

One live tile: `Need you / Working / Done` counters, the summary line, and the top active sessions —
plus a `HERO` embed for the wall when the host asks for one.

### HTTP API

| Route | Purpose |
| --- | --- |
| `GET /api/agent-office/snapshot?hours=48&private=false&max_sessions=40` | the activity snapshot |
| `GET /api/agent-office/options` | current options, host theme, config file path |
| `POST /api/agent-office/options` | partial options update (validated, persisted) |
| `POST /api/agent-office/open` | focus a session: `{agent, session, cwd}` → deep link / app / resume command |
| `GET /api/agent-office/assets/{name}` | panel JS/CSS (allow-listed names only) |
| `GET /api/agent-office/icons/{name}` | agent marks (allow-listed names only) |

`GET /api/agent-office/snapshot` returns:

```json
{
  "v": 2,
  "written": 1765000000000,
  "text": true,
  "sessions": [
    {
      "key": "claude|6f0c…", "agent": "claude", "session": "6f0c…", "source": "files",
      "cwd": "/Users/me/Projects/app", "project": "app", "title": "…", "query": "…",
      "model": "claude-sonnet-4-5",
      "phase": "thinking | tool | ask | approval | done | error | aborted",
      "step": "Read · src/app.py",
      "reply": "…", "error": "", "turns": 12, "tokensToday": 48120, "context": 96240,
      "contextWindow": 200000, "messages": [], "subagent": false, "pendingSince": 1764999990000
    }
  ]
}
```

With `text=false` (or `private=true`) the snapshot keeps `phase`, `step`, counters and tool **names**
but drops `title`/`query`/`reply`/`messages` and tool arguments — on the backend, not just in the UI.

### MCP tool

`agent_office_snapshot(hours = 48, private = false, max_sessions = 40)` — the same snapshot for an
agent that would rather ask than look.

### CLI

```bash
ihub agent-office status              # compact table: phase, agent, project, title
ihub agent-office snapshot            # raw JSON snapshot (up to 200 sessions)
```

Both accept `--hours`, `--private` and `--max-sessions`.

## Options

Stored in `<IHUB_CONFIG_DIR>/agent-office.json` (`~/.ihub/agent-office.json` by default) and editable
from the panel's settings drawer — which writes through the same validated endpoint:

| Key | Default | Meaning |
| --- | --- | --- |
| `mode` | `office` | `office` (scene) or `list` (workbench table) |
| `dim` | `3d` | `3d`, `iso` or `2d` |
| `scene` | `office` | `office`, `station`, `cafe`, `castle`, `pirate`, `graveyard` |
| `quality` | `medium` | `low`, `medium`, `high` |
| `text` | `true` | show prompts, replies and tool arguments (else statuses only) |
| `showDone` / `showSub` / `showIdle` | `true` | who is drawn: finished agents, subagents, idle agents |
| `hideAfter` | `6h` | when a finished agent leaves the office (`1h`, `6h`, `24h`, `never`) |
| `agents` | `[]` | whitelist of agents to show (`[]` = all) |
| `lang` | `auto` | `auto` or one of the 9 bundled UI languages |
| `approvalAfterSec` | `90` | how long "waiting for approval" must last before it raises a hand |
| `demo` | `false` | fill the office with sample agents |
| `side` | `false` | draw the office in the floating (picture-in-picture) stage |
| `cleared` | `{}` | sessions the user dismissed from the office |

Unknown keys are rejected, and an unreadable config file fails **closed** (`text: false`).

## Privacy

- Reads only local session files; nothing leaves this machine.
- SQLite sources are opened read-only; session files are never written or moved.
- One file is written: `<IHUB_CONFIG_DIR>/agent-office.json`.
- `POST /api/agent-office/open` may launch an app or copy a resume command — it never executes a
  session's content.

## Layout

```text
plugin.json             manifest: routes, MCP tool, CLI, panel, `@key` strings
plugin.py               ihub adapter (HTTP routes, MCP, CLI, panel assets, tiles)
agent_office_scan.py    incremental session-file scanner and source discovery
agent_office_readers.py per-agent transcript parsers (one state machine each)
agent_office_sqlite.py  read-only SQLite sources (Cindy, Hermes)
agent_office_config.py  options, host theme, config paths
locales/                en.json + zh-CN.json — the plugin's own strings
panel/                  the office: 3D/ISO/2D scenes, workbench, agent icons
scripts/verify.py       offline self-check (manifest, locales, scanner, panel)
```

## Verify locally

```bash
python3 scripts/verify.py     # manifest + locales + handler bindings + panel assets + scanner
```

The scanner check builds a synthetic Claude Code transcript in a throwaway `CLAUDE_CONFIG_DIR`,
runs the real `Scanner` over it, and asserts both the parsed result and the `text: false` redaction.
`ihub` is not required.

To load it into a real host instead, install into a throwaway config root:

```bash
IHUB_CONFIG_DIR=$(mktemp -d) ihub plugin install . --id agent-office
IHUB_CONFIG_DIR=/that/dir ihub gui        # then open Agent Office from the launcher
```

## Releasing

1. Bump `version` in `plugin.json` (and `min_ihub` if the host API floor moved).
2. Commit, then `git tag v<version> && git push origin main v<version>`.
3. Update the `agent-office` entry in
   [`ihub-plugins/registry.json`](https://github.com/ihub-plugins/ihub-plugins/blob/main/registry.json)
   so `version` and `ref` agree (`ref: v<version>`); `python3 scripts/verify-registry.py --network`
   checks that the tag's `plugin.json` matches the entry.

## Credits & License

MIT. Ported from [magpie-agent-office](https://github.com/QingJ01/magpie-agent-office) by QingJ01
(MIT), which was inspired by [whatsmyagentdoing](https://github.com/Charonyuu/whatsmyagentdoing) by
Charonyuu (MIT). Bundled `three.min.js` (r169) is MIT.
