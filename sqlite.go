package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

const msgWindow = 80

func openSQLiteRO(path string) (*sql.DB, error) {
	uriPath := strings.ReplaceAll(strings.ReplaceAll(path, "?", "%3F"), "#", "%23")
	dsn := "file:" + uriPath + "?mode=ro&_pragma=busy_timeout(500)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func queryMaps(db *sql.DB, query string, args ...any) ([]map[string]any, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, col := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[col] = string(b)
			} else {
				m[col] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func sqlInt(v any) int64 {
	if v == nil {
		return 0
	}
	if isFiniteNum(v) {
		return int64(numFloat(v))
	}
	if s, ok := v.(string); ok {
		var f float64
		if _, err := fmt.Sscanf(s, "%f", &f); err == nil {
			return int64(f)
		}
	}
	return 0
}

func parseJSONObj(raw any) map[string]any {
	if m := asMap(raw); m != nil {
		return m
	}
	if s, ok := raw.(string); ok {
		t := strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(t, "{") {
			var obj map[string]any
			if json.Unmarshal([]byte(s), &obj) == nil && obj != nil {
				return obj
			}
		}
	}
	return nil
}

func parseJSONList(raw any) []any {
	if list, ok := raw.([]any); ok {
		return list
	}
	if s, ok := raw.(string); ok {
		t := strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(t, "[") {
			var list []any
			if json.Unmarshal([]byte(s), &list) == nil {
				return list
			}
		}
	}
	return []any{}
}

func isFilePath(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func cindyDBPaths() []string {
	roots := []string{}
	if override := envTrim("CINDY_HOME"); override != "" {
		p := expandHomePath(override)
		if isFilePath(p) {
			return []string{p}
		}
		roots = append(roots, p)
	}
	roots = append(roots,
		homeDir("Library", "Application Support", "CindyGlobal"),
		homeDir(".config", "CindyGlobal"),
		homeDir(".local", "share", "CindyGlobal"),
	)
	found := []string{}
	seen := map[string]bool{}
	for _, root := range roots {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			continue
		}
		candidates, _ := filepath.Glob(filepath.Join(root, "cindy-*.db"))
		sort.Strings(candidates)
		for _, cand := range candidates {
			base := filepath.Base(cand)
			if strings.Contains(base, ".lock.") || strings.Contains(base, ".bak.") {
				continue
			}
			realPath, err := filepath.EvalSymlinks(cand)
			if err != nil || seen[realPath] || !isFilePath(cand) {
				continue
			}
			seen[realPath] = true
			found = append(found, cand)
		}
	}
	return found
}

func cindyUserText(raw any) string {
	if obj := parseJSONObj(raw); obj != nil {
		if txt, ok := obj["text"].(string); ok {
			return txt
		}
	}
	if raw == nil {
		return ""
	}
	return valStr(raw)
}

func cindyAssistantText(raw any) string {
	if obj := parseJSONObj(raw); obj != nil {
		if txt, ok := obj["text"].(string); ok {
			return txt
		}
		if txt, ok := obj["content"].(string); ok {
			return txt
		}
	}
	if raw == nil {
		return ""
	}
	return valStr(raw)
}

func maxInt64Vals(vals ...int64) int64 {
	m := vals[0]
	for _, v := range vals[1:] {
		if v > m {
			m = v
		}
	}
	return m
}

func scanCindyDB(path string, sinceMS, nowMS int64, limit int) ([]map[string]any, error) {
	db, err := openSQLiteRO(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := queryMaps(db, `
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
	`, sinceMS, limit)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []map[string]any{}, nil
	}

	todayStr := dayKey(nowMS)
	dayStart := dayStartMS(nowMS)
	sessionIDs := make([]string, len(rows))
	placeholders := make([]string, len(rows))
	args := make([]any, 0, len(rows)+1)
	args = append(args, todayStr)
	for i, r := range rows {
		sid := valStr(r["id"])
		sessionIDs[i] = sid
		placeholders[i] = "?"
		args = append(args, sid)
	}
	_ = sessionIDs

	tokensBySID := map[string]int64{}
	if urows, err := queryMaps(db,
		"SELECT session_id, tokens FROM daily_session_usage WHERE day = ? AND session_id IN ("+strings.Join(placeholders, ",")+")",
		args...); err == nil {
		for _, u := range urows {
			tokensBySID[valStr(u["session_id"])] = sqlInt(u["tokens"])
		}
	}

	out := []map[string]any{}
	for _, row := range rows {
		sid := valStr(row["id"])
		cwd := ""
		if pyTruthy(row["project_dir"]) {
			cwd = valStr(row["project_dir"])
		} else if pyTruthy(row["working_dir"]) {
			cwd = valStr(row["working_dir"])
		}
		project := baseName(cwd)
		createdAt := sqlInt(row["created_at"])
		updatedAt := createdAt
		if pyTruthy(row["last_activity_at"]) {
			updatedAt = sqlInt(row["last_activity_at"])
		} else if pyTruthy(row["updated_at"]) {
			updatedAt = sqlInt(row["updated_at"])
		}
		turnStarted := sqlInt(row["active_turn_started_at"])
		turnEnded := sqlInt(row["last_turn_ended_at"])

		s := freshSession("cindy", sid)
		s["cwd"] = cwd
		s["project"] = project
		s["title"] = clipText(orVal(row["title"], project), titleMax)
		s["model"] = valStr(orVal(row["model"], ""))
		s["started"] = createdAt
		s["updated"] = updatedAt
		s["touched"] = updatedAt
		s["context"] = sqlInt(row["context_tokens"])
		s["contextWindow"] = sqlInt(row["context_window"])
		if pyTruthy(row["parent_session_id"]) {
			s["subagent"] = true
			s["parent"] = valStr(row["parent_session_id"])
		}
		s["tokensToday"] = tokensBySID[sid]

		if tRows, err := queryMaps(db,
			"SELECT COUNT(*) AS c FROM messages WHERE session_id = ? AND role = 'user' AND created_at >= ?",
			sid, dayStart); err == nil && len(tRows) > 0 {
			s["turnsToday"] = int(sqlInt(tRows[0]["c"]))
		}
		if allRows, err := queryMaps(db,
			"SELECT COUNT(*) AS c FROM messages WHERE session_id = ? AND role = 'user'",
			sid); err == nil && len(allRows) > 0 {
			s["turns"] = int(sqlInt(allRows[0]["c"]))
		}

		tr := newSessionTracker(s)
		savedTurns := int(mapIntVal(s, "turns"))
		msgs, err := queryMaps(db, `
			SELECT role, content, tool_use_id, created_at
			FROM messages
			WHERE session_id = ?
			ORDER BY created_at DESC
			LIMIT ?
		`, sid, msgWindow)
		if err != nil {
			return nil, err
		}
		reverseMaps(msgs)

		for _, m := range msgs {
			role := valStr(m["role"])
			ts := sqlInt(m["created_at"])
			content := m["content"]
			switch role {
			case "user":
				txt := cindyUserText(content)
				q := realPrompt(txt)
				if q != "" {
					s["query"] = clipText(q, queryMax)
					if mapStrVal(s, "title") == "" {
						s["title"] = clipText(q, titleMax)
					}
					s["phase"] = "thinking"
					s["reply"] = ""
					s["error"] = ""
					setPending(s, nil)
					tr.message("user", q, ts, "", false)
					tr.touch(ts)
				}
			case "thinking":
				if !isPhaseBusy(getPhase(s)) {
					s["phase"] = "thinking"
				}
				tr.touch(ts)
			case "tool_use":
				obj := parseJSONObj(content)
				if obj == nil {
					obj = map[string]any{}
				}
				tname := orVal(orVal(obj["toolName"], obj["name"]), "tool")
				tid := orVal(obj["toolUseId"], m["tool_use_id"])
				tinput := orVal(orVal(obj["input"], obj["arguments"]), map[string]any{})
				tr.called(tid, tname, tinput, ts)
			case "tool_result":
				tr.answered(m["tool_use_id"], ts)
			case "ask_user":
				s["phase"] = "ask"
				s["stepName"] = "AskUser"
				s["step"] = "AskUser"
				tr.touch(ts)
			case "assistant":
				txt := strings.TrimSpace(cindyAssistantText(content))
				if txt != "" {
					s["reply"] = clipText(txt, textMax)
					tr.message("assistant", txt, ts, "", false)
				}
				tr.touch(ts)
			case "error":
				s["phase"] = "error"
				s["error"] = clipText(cindyAssistantText(content), 160)
				setPending(s, nil)
				tr.touch(ts)
			}
		}

		if t := int(mapIntVal(s, "turns")); savedTurns > t {
			s["turns"] = savedTurns
		} else {
			s["turns"] = savedTurns
		}

		if turnEnded != 0 && turnEnded >= turnStarted {
			if getPhase(s) != "error" {
				s["phase"] = "done"
				setPending(s, nil)
			}
		} else if turnStarted > turnEnded {
			if getPhase(s) == "" || getPhase(s) == "done" {
				s["phase"] = "thinking"
			}
		} else if getPhase(s) == "" {
			s["phase"] = "done"
		}

		s["touched"] = maxInt64Vals(mapIntVal(s, "updated"), updatedAt, turnStarted, turnEnded)
		s["updated"] = maxInt64Vals(mapIntVal(s, "updated"), updatedAt)
		s["key"] = "cindy|" + sid
		s["path"] = path
		out = append(out, s)
	}
	return out, nil
}

func reverseMaps(m []map[string]any) {
	for i, j := 0, len(m)-1; i < j; i, j = i+1, j-1 {
		m[i], m[j] = m[j], m[i]
	}
}

func hermesDBPaths() []string {
	if override := envTrim("HERMES_HOME"); override != "" {
		p := expandHomePath(override)
		if isFilePath(p) {
			return []string{p}
		}
		cand := filepath.Join(p, "state.db")
		if isFilePath(cand) {
			return []string{cand}
		}
		return []string{}
	}
	cand := homeDir(".hermes", "state.db")
	if isFilePath(cand) {
		return []string{cand}
	}
	return []string{}
}

type hermesCall struct {
	id   string
	name string
	args any
}

func hermesToolCalls(raw any) []hermesCall {
	calls := []hermesCall{}
	for _, item := range parseJSONList(raw) {
		m := asMap(item)
		if m == nil {
			continue
		}
		callID := valStr(orVal(m["call_id"], orVal(m["id"], "")))
		fn := asMap(m["function"])
		name := "tool"
		if fn != nil && pyTruthy(fn["name"]) {
			name = valStr(fn["name"])
		} else if pyTruthy(m["name"]) {
			name = valStr(m["name"])
		}
		var args any
		if fn != nil {
			if v, ok := fn["arguments"]; ok {
				args = v
			}
		}
		if args == nil {
			if v, ok := m["arguments"]; ok {
				args = v
			} else {
				args = map[string]any{}
			}
		}
		calls = append(calls, hermesCall{id: callID, name: name, args: args})
	}
	return calls
}

func scanHermesDB(path string, sinceMS, nowMS int64, limit int) ([]map[string]any, error) {
	db, err := openSQLiteRO(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	sinceSec := float64(sinceMS) / 1000.0
	nowSec := float64(nowMS) / 1000.0
	dayStartSec := float64(dayStartMS(nowMS)) / 1000.0

	rows, err := queryMaps(db, `
		SELECT id, source, display_name, model, model_config, parent_session_id,
		       started_at, ended_at, end_reason, input_tokens, output_tokens,
		       cwd, title, last_activity_at, profile_name
		FROM sessions
		WHERE COALESCE(archived, 0) = 0
		  AND COALESCE(last_activity_at, ended_at, started_at, 0) >= ?
		ORDER BY COALESCE(last_activity_at, ended_at, started_at, 0) DESC
		LIMIT ?
	`, sinceSec, limit)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []map[string]any{}, nil
	}

	activeLeases := map[string]bool{}
	if lrows, err := queryMaps(db,
		"SELECT conversation_id FROM session_turn_leases WHERE expires_at > ?", nowSec); err == nil {
		for _, lr := range lrows {
			if pyTruthy(lr["conversation_id"]) {
				activeLeases[valStr(lr["conversation_id"])] = true
			}
		}
	}

	out := []map[string]any{}
	for _, row := range rows {
		sid := valStr(row["id"])
		cwd := valStr(orVal(row["cwd"], ""))
		source := valStr(orVal(row["source"], ""))
		project := baseName(cwd)
		if project == "" {
			project = source
		}
		startedMS := parseMS(row["started_at"])
		endedMS := parseMS(row["ended_at"])
		lastActMS := parseMS(row["last_activity_at"])
		updatedMS := maxInt64Vals(lastActMS, endedMS, startedMS)

		s := freshSession("hermes", sid)
		s["cwd"] = cwd
		s["project"] = project
		titleVal := orVal(row["title"], orVal(row["display_name"], project))
		s["title"] = clipText(titleVal, titleMax)
		s["model"] = valStr(orVal(row["model"], ""))
		s["started"] = startedMS
		s["updated"] = updatedMS
		s["touched"] = updatedMS
		if pyTruthy(row["parent_session_id"]) {
			s["subagent"] = true
			s["parent"] = valStr(row["parent_session_id"])
		}
		prof := valStr(orVal(row["profile_name"], ""))
		if prof != "" && prof != "default" {
			s["profile"] = prof
		}

		if mcfg := parseJSONObj(row["model_config"]); mcfg != nil {
			if anchor := asMap(mcfg["_usage_anchor"]); anchor != nil {
				pt := sqlInt(anchor["prompt_tokens"])
				ct := sqlInt(anchor["completion_tokens"])
				if pt+ct > 0 {
					s["context"] = pt + ct
					if pt+ct > 200000 {
						s["contextWindow"] = int64(1000000)
					} else {
						s["contextWindow"] = int64(200000)
					}
				}
			}
		}

		tRows, tErr := queryMaps(db,
			"SELECT COUNT(*) AS c, COALESCE(SUM(token_count), 0) AS tok FROM messages WHERE session_id = ? AND timestamp >= ?",
			sid, dayStartSec)
		uTodayRows, uTodayErr := queryMaps(db,
			"SELECT COUNT(*) AS c FROM messages WHERE session_id = ? AND role = 'user' AND timestamp >= ?",
			sid, dayStartSec)
		uAllRows, uAllErr := queryMaps(db,
			"SELECT COUNT(*) AS c FROM messages WHERE session_id = ? AND role = 'user'",
			sid)
		if tErr == nil && uTodayErr == nil && uAllErr == nil && len(tRows) > 0 {
			if len(uTodayRows) > 0 {
				s["turnsToday"] = int(sqlInt(uTodayRows[0]["c"]))
			}
			if len(uAllRows) > 0 {
				s["turns"] = int(sqlInt(uAllRows[0]["c"]))
			}
			msgToks := sqlInt(tRows[0]["tok"])
			if msgToks > 0 {
				s["tokensToday"] = msgToks
			} else if startedMS >= dayStartMS(nowMS) {
				s["tokensToday"] = sqlInt(row["input_tokens"]) + sqlInt(row["output_tokens"])
			}
		}

		tr := newSessionTracker(s)
		savedTurns := int(mapIntVal(s, "turns"))
		msgs, err := queryMaps(db, `
			SELECT role, content, tool_call_id, tool_calls, tool_name, timestamp, finish_reason
			FROM messages
			WHERE session_id = ?
			ORDER BY id DESC
			LIMIT ?
		`, sid, msgWindow)
		if err != nil {
			return nil, err
		}
		reverseMaps(msgs)

		for _, m := range msgs {
			role := valStr(m["role"])
			ts := parseMS(m["timestamp"])
			content := m["content"]
			switch role {
			case "user":
				q := realPrompt(content)
				if q != "" {
					s["query"] = clipText(q, queryMax)
					if mapStrVal(s, "title") == "" {
						s["title"] = clipText(q, titleMax)
					}
					s["phase"] = "thinking"
					s["reply"] = ""
					s["error"] = ""
					setPending(s, nil)
					tr.message("user", q, ts, "", false)
					tr.touch(ts)
				}
			case "assistant":
				txt := ""
				if pyTruthy(content) {
					txt = strings.TrimSpace(valStr(content))
				}
				if txt != "" {
					s["reply"] = clipText(txt, textMax)
					tr.message("assistant", txt, ts, "", false)
				}
				tcalls := hermesToolCalls(m["tool_calls"])
				for _, tc := range tcalls {
					tr.called(tc.id, tc.name, tc.args, ts)
				}
				finish := strings.ToLower(valStr(orVal(m["finish_reason"], "")))
				if finish == "stop" || finish == "length" {
					s["phase"] = "done"
					setPending(s, nil)
				} else if finish == "interrupted" {
					s["phase"] = "aborted"
					setPending(s, nil)
				} else if len(tcalls) == 0 && !isPhaseBusy(getPhase(s)) {
					s["phase"] = "thinking"
				}
				tr.touch(ts)
			case "tool":
				tr.answered(m["tool_call_id"], ts)
			}
		}

		if savedTurns > int(mapIntVal(s, "turns")) {
			s["turns"] = savedTurns
		}

		endReason := strings.ToLower(valStr(orVal(row["end_reason"], "")))
		if endedMS != 0 {
			if isPhaseBusy(getPhase(s)) || getPhase(s) == "thinking" {
				switch endReason {
				case "ws_orphan_reap", "startup_orphan_reap", "acp_disconnect", "interrupted":
					s["phase"] = "aborted"
				default:
					s["phase"] = "done"
				}
				setPending(s, nil)
			}
		} else if activeLeases[sid] {
			if getPhase(s) == "" || getPhase(s) == "done" {
				s["phase"] = "thinking"
			}
		} else if getPhase(s) == "" {
			s["phase"] = "done"
		}

		s["touched"] = maxInt64Vals(mapIntVal(s, "updated"), updatedMS)
		s["updated"] = maxInt64Vals(mapIntVal(s, "updated"), updatedMS)
		s["key"] = "hermes|" + sid
		s["path"] = path
		out = append(out, s)
	}
	return out, nil
}

type sqlCacheEntry struct {
	sig   string
	items []map[string]any
}

type sqliteScanner struct {
	customCindy  []string
	hasCustomC   bool
	customHermes []string
	hasCustomH   bool
	cache        map[string]sqlCacheEntry
	mu           sync.Mutex
}

func newSqliteScanner() *sqliteScanner {
	return &sqliteScanner{cache: map[string]sqlCacheEntry{}}
}

func dbSignature(path string, nowMS int64) (string, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	_, _, dbCtime, _ := statTimes(st)
	_ = dbCtime
	walMtime, walSize := int64(0), int64(0)
	if wst, err := os.Stat(path + "-wal"); err == nil {
		walMtime = wst.ModTime().UnixMilli()
		walSize = wst.Size()
	}
	return fmt.Sprintf("%s|%d|%d|%d|%d|%s", path, st.Size(), st.ModTime().UnixMilli(), walSize, walMtime, dayKey(nowMS)), true
}

func (ss *sqliteScanner) scan(sinceMS, nowMS int64, limit int) []map[string]any {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	results := []map[string]any{}
	cPaths := cindyDBPaths()
	if ss.hasCustomC {
		cPaths = ss.customCindy
	}
	hPaths := hermesDBPaths()
	if ss.hasCustomH {
		hPaths = ss.customHermes
	}
	type job struct {
		kind string
		path string
	}
	jobs := []job{}
	for _, p := range cPaths {
		jobs = append(jobs, job{"cindy", p})
	}
	for _, p := range hPaths {
		jobs = append(jobs, job{"hermes", p})
	}
	liveKeys := map[string]bool{}

	for _, j := range jobs {
		sig, ok := dbSignature(j.path, nowMS)
		if !ok {
			continue
		}
		cacheKey := j.kind + ":" + j.path
		liveKeys[cacheKey] = true
		fullSig := fmt.Sprintf("%s|%d|%d", sig, sinceMS/60_000, limit)
		cached, hasCached := ss.cache[cacheKey]
		if hasCached && cached.sig == fullSig {
			results = append(results, cached.items...)
			continue
		}
		var items []map[string]any
		var err error
		if j.kind == "cindy" {
			items, err = scanCindyDB(j.path, sinceMS, nowMS, limit)
		} else {
			items, err = scanHermesDB(j.path, sinceMS, nowMS, limit)
		}
		if err != nil {
			if hasCached {
				results = append(results, cached.items...)
			}
			continue
		}
		ss.cache[cacheKey] = sqlCacheEntry{sig: fullSig, items: items}
		results = append(results, items...)
	}
	for k := range ss.cache {
		if !liveKeys[k] {
			delete(ss.cache, k)
		}
	}
	return results
}
