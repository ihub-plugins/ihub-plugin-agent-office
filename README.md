# Agent Office (Go)

[English](#english) | [简体中文](#简体中文)

## 简体中文

`agent-office` 的独立外部纯 Go 实现：直读本机各编码 Agent 的会话文件与只读 SQLite 数据库，提供实时 3D/2D/ISO 办公室、分组工作台面板和墙卡。不内嵌宿主，不依赖 Python 或任何 `ihub` 内部包。

### 数据源
- 增量文件扫描：Claude Code（含子代理与兼容格式 Qoder / Qoder-CN / WorkBuddy / CodeBuddy）、Codex（含 `session_index.jsonl` 标题与 zstd）、DeepSeek Harness（`.zstd`）、Gemini CLI、Qwen Code、Pi、omp（含 profiles）、GitHub Copilot CLI、Kimi Code（含 `state.json` 与子会话）、Grok Build（含 `summary.json` / `usage.json`）、Antigravity。
- 只读 SQLite（`mode=ro` + 短 busy timeout，绝不写库）：Cindy（`cindy-*.db`）与 Hermes Agent（`state.db`）。
- Claude 系 `sessions/<pid>.json` 存活检测，孤儿中途会话标记为 `aborted`；64 字节首尾见证校验截断重建。

### 构建与测试
```bash
make vet
make test
make build    # 输出 dist/agent-office/（二进制 + manifest.json + panel/）
```

### 协议端点
- `GET /tile/cells`：墙卡 `agent-office.live`（显式 ID、zone/order、blocks、detail、内嵌 HERO）。
- `GET /api/agent-office/snapshot?hours=48&private=false&max_sessions=40`
- `GET|POST /api/agent-office/options`：持久化到 `<IHUB_CONFIG_DIR>/agent-office.json`（兼容 `IHUB_SETTINGS_FILE`）。
- `POST /api/agent-office/open`：安全校验后拉起 Cindy 深链、Hermes/IDE 应用或终端恢复 CLI 会话。
- `GET /api/agent-office/assets/{name}`、`GET /api/agent-office/icons/{name}`：白名单面板资源与图标。
- `GET /api/settings`、`GET /health`。

也可直接以 CLI 运行：`./agent-office status [--hours 48 --private]` 或 `./agent-office snapshot`。

## English

Standalone pure-Go port of `agent-office` as an external ihub plugin (no host embedding, no Python, no ihub internal packages). It incrementally reads local coding-agent session logs and queries Cindy and Hermes SQLite databases strictly in read-only `mode=ro` URI mode.

### Build & test
```bash
make vet
make test
make build    # produces dist/agent-office/ (binary + manifest.json + panel/)
```

### Endpoints
- `GET /tile/cells` — wall cell `agent-office.live` preserving zone/order 55 and HERO embed.
- `GET /api/agent-office/snapshot`, `GET|POST /api/agent-office/options`, `POST /api/agent-office/open`
- `GET /api/agent-office/assets/{name}`, `GET /api/agent-office/icons/{name}`, `GET /api/settings`, `GET /health`
- Optional CLI: `./agent-office status` or `./agent-office snapshot`.

Licensed under MIT (see `LICENSE`).
