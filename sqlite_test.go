package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("exec %s: %v", q, err)
	}
}

func createCindyFixtureDB(t *testing.T, path string, nowMS int64) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `CREATE TABLE sessions (
		id TEXT PRIMARY KEY, title TEXT, working_dir TEXT, project_dir TEXT, model TEXT, status TEXT, agent_kind TEXT,
		parent_session_id TEXT, created_at INTEGER, updated_at INTEGER, last_activity_at INTEGER,
		active_turn_started_at INTEGER, last_turn_ended_at INTEGER, context_tokens INTEGER, context_window INTEGER, hidden_at INTEGER
	)`)
	mustExec(t, db, `CREATE TABLE messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, role TEXT, content TEXT, tool_use_id TEXT, created_at INTEGER
	)`)
	mustExec(t, db, `CREATE TABLE daily_session_usage (day TEXT, session_id TEXT, tokens INTEGER)`)

	dayStart := dayStartMS(nowMS)
	// 1) finished session with tools and assistant reply.
	mustExec(t, db, `INSERT INTO sessions (id, title, working_dir, project_dir, model, status, created_at, updated_at, last_activity_at, active_turn_started_at, last_turn_ended_at, context_tokens, context_window)
		VALUES ('c1', 'Finished task', '/tmp/wd', '/tmp/proj-c', 'model-c', 'active', ?, ?, ?, ?, ?, 12345, 200000)`,
		dayStart+1000, dayStart+5000, dayStart+5000, dayStart+2000, dayStart+4000)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, created_at) VALUES ('c1', 'user', '{"text":"Build feature"}', ?)`, dayStart+1100)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, created_at) VALUES ('c1', 'tool_use', '{"toolName":"bash","toolUseId":"t1","input":{"command":"ls"}}', ?)`, dayStart+1200)
	mustExec(t, db, `INSERT INTO messages (session_id, role, tool_use_id, created_at) VALUES ('c1', 'tool_result', 't1', ?)`, dayStart+1300)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, created_at) VALUES ('c1', 'assistant', '{"text":"All built"}', ?)`, dayStart+3900)
	mustExec(t, db, `INSERT INTO daily_session_usage (day, session_id, tokens) VALUES (?, 'c1', 777)`, dayKey(nowMS))

	// 2) active turn still running (no end yet).
	mustExec(t, db, `INSERT INTO sessions (id, title, working_dir, model, status, created_at, updated_at, last_activity_at, active_turn_started_at, last_turn_ended_at, parent_session_id)
		VALUES ('c2', '', '/tmp/sub', 'm2', 'active', ?, ?, ?, ?, 0, 'parent-sid')`,
		dayStart+20000, dayStart+22000, dayStart+22000, dayStart+21000)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, created_at) VALUES ('c2', 'user', '{"text":"Run long job"}', ?)`, dayStart+21000)

	// 3) deleted and hidden sessions excluded.
	mustExec(t, db, `INSERT INTO sessions (id, status, created_at, updated_at, last_activity_at) VALUES ('c-del', 'deleted', ?, ?, ?)`, dayStart+1, dayStart+1, dayStart+1)
	mustExec(t, db, `INSERT INTO sessions (id, status, created_at, updated_at, last_activity_at, hidden_at) VALUES ('c-hid', 'active', ?, ?, ?, ?)`, dayStart+1, dayStart+1, dayStart+1, dayStart+2)
	_ = os.Chtimes(path, time.Now(), time.Now())
}

func createHermesFixtureDB(t *testing.T, path string, nowMS int64) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `CREATE TABLE sessions (
		id TEXT PRIMARY KEY, source TEXT, display_name TEXT, model TEXT, model_config TEXT, parent_session_id TEXT,
		started_at REAL, ended_at REAL, end_reason TEXT, input_tokens INTEGER, output_tokens INTEGER,
		cwd TEXT, title TEXT, last_activity_at REAL, profile_name TEXT, archived INTEGER
	)`)
	mustExec(t, db, `CREATE TABLE messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, role TEXT, content TEXT, tool_call_id TEXT,
		tool_calls TEXT, tool_name TEXT, timestamp REAL, finish_reason TEXT, token_count INTEGER
	)`)
	mustExec(t, db, `CREATE TABLE session_turn_leases (conversation_id TEXT, expires_at REAL)`)

	dayStartSec := float64(dayStartMS(nowMS)) / 1000.0
	nowSec := float64(nowMS) / 1000.0
	// Orphan-reaped ended session that otherwise looked mid-turn.
	mustExec(t, db, `INSERT INTO sessions (id, source, title, model, model_config, started_at, ended_at, end_reason, input_tokens, output_tokens, cwd, last_activity_at, profile_name, archived)
		VALUES ('h1', 'cli', 'Hermes task', 'herm-1', '{"_usage_anchor":{"prompt_tokens":150000,"completion_tokens":60000}}', ?, ?, 'ws_orphan_reap', 1000, 200, '/tmp/h', ?, 'work', 0)`,
		dayStartSec+1, dayStartSec+10, dayStartSec+10)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, timestamp, finish_reason, token_count) VALUES ('h1', 'user', 'Investigate bug', ?, NULL, 300)`, dayStartSec+2)
	mustExec(t, db, `INSERT INTO messages (session_id, role, content, timestamp, finish_reason, token_count) VALUES ('h1', 'assistant', 'Let me check', ?, NULL, 200)`, dayStartSec+3)

	// Leased active session.
	mustExec(t, db, `INSERT INTO sessions (id, source, display_name, started_at, ended_at, cwd, last_activity_at, profile_name, archived)
		VALUES ('h2', 'api', 'Leased', ?, NULL, '/tmp/h2', ?, 'default', 0)`, nowSec-5, nowSec-1)
	mustExec(t, db, `INSERT INTO session_turn_leases (conversation_id, expires_at) VALUES ('h2', ?)`, nowSec+60)

	// Archived excluded.
	mustExec(t, db, `INSERT INTO sessions (id, source, started_at, last_activity_at, archived) VALUES ('h-arch', 'cli', ?, ?, 1)`, dayStartSec+1, dayStartSec+1)
}

func TestSQLiteReadOnlyCindyAndHermes(t *testing.T) {
	_ = setupTestEnv(t)
	nowMS := time.Now().UnixMilli()
	sinceMS := nowMS - 48*3600*1000

	cPath := filepath.Join(t.TempDir(), "cindy-test.db")
	createCindyFixtureDB(t, cPath, nowMS)

	// Verify mode=ro blocks writes.
	ro, err := openSQLiteRO(cPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ro.Exec(`INSERT INTO daily_session_usage (day, session_id, tokens) VALUES ('x', 'x', 1)`); err == nil {
		t.Fatal("mode=ro database must reject writes")
	}
	_ = ro.Close()

	cItems, err := scanCindyDB(cPath, sinceMS, nowMS, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(cItems) != 2 {
		t.Fatalf("expected 2 cindy sessions (deleted/hidden excluded), got %d", len(cItems))
	}
	byID := map[string]map[string]any{}
	for _, s := range cItems {
		byID[mapStrVal(s, "id")] = s
	}
	c1, c2 := byID["c1"], byID["c2"]
	if c1 == nil || c1["phase"] != "done" || c1["reply"] != "All built" || mapIntVal(c1, "tokensToday") != 777 ||
		mapIntVal(c1, "context") != 12345 || mapIntVal(c1, "turnsToday") != 1 || mapIntVal(c1, "turns") != 1 {
		t.Fatalf("cindy c1 mismatch: %+v", c1)
	}
	if c2 == nil || c2["phase"] != "thinking" || c2["subagent"] != true || c2["parent"] != "parent-sid" || c2["query"] != "Run long job" {
		t.Fatalf("cindy c2 mismatch: %+v", c2)
	}

	// Hermes tests.
	hPath := filepath.Join(t.TempDir(), "state.db")
	createHermesFixtureDB(t, hPath, nowMS)
	hItems, err := scanHermesDB(hPath, sinceMS, nowMS, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(hItems) != 2 {
		t.Fatalf("expected 2 hermes sessions (archived excluded), got %d", len(hItems))
	}
	hByID := map[string]map[string]any{}
	for _, s := range hItems {
		hByID[mapStrVal(s, "id")] = s
	}
	h1, h2 := hByID["h1"], hByID["h2"]
	if h1 == nil || h1["phase"] != "aborted" || h1["profile"] != "work" || mapIntVal(h1, "context") != 210000 || mapIntVal(h1, "contextWindow") != 1000000 {
		t.Fatalf("hermes h1 mismatch: %+v", h1)
	}
	if h2 == nil || h2["phase"] != "thinking" || h2["profile"] != "" || h2["title"] != "Leased" {
		t.Fatalf("hermes h2 mismatch: %+v", h2)
	}

	// Cached coordinator returns consistent results and isolates DB paths.
	ss := newSqliteScanner()
	ss.hasCustomC = true
	ss.customCindy = []string{cPath}
	ss.hasCustomH = true
	ss.customHermes = []string{hPath}
	res1 := ss.scan(sinceMS, nowMS, 40)
	res2 := ss.scan(sinceMS, nowMS, 40)
	if len(res1) != 4 || len(res2) != 4 {
		t.Fatalf("cached sqlite coordinator mismatch: %d %d", len(res1), len(res2))
	}

	// Whole scanner merges SQLite results and dedups keys.
	sc := newScanner()
	sc.includeSQLite = true
	sc.sqlite = ss
	sc.customSources = []sourceSpec{}
	sc.hasCustom = true
	snap := sc.snapshot(true, nowMS, 2.0, 40)
	if len(snap["sessions"].([]map[string]any)) != 4 {
		t.Fatalf("scanner with sqlite expected 4 sessions, got %d", len(snap["sessions"].([]map[string]any)))
	}
}
