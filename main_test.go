package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	kit "ihub-plugin-agent-office/kit"
)

func doJSON(h http.Handler, method, target string, body any, headers ...string) (*httptest.ResponseRecorder, map[string]any) {
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec, m
}

func TestHTTPSnapshotOptionsAssetsAndSettings(t *testing.T) {
	_ = setupTestEnv(t)
	h := NewHandler()

	rec, body := doJSON(h, "GET", "/api/settings", nil, "X-IHub-Locale", "zh-CN")
	if rec.Code != 200 || body["ok"] != true || body["settings"].(map[string]any)["ui_language"] != "zh-CN" {
		t.Fatalf("settings mismatch: %d %v", rec.Code, body)
	}

	// Options POST then GET roundtrip.
	rec, saved := doJSON(h, "POST", "/api/agent-office/options", map[string]any{"scene": "pirate", "text": true}, "X-IHub-Locale", "en")
	if rec.Code != 200 || saved["ok"] != true {
		t.Fatalf("options save failed: %d %v", rec.Code, saved)
	}
	_, got := doJSON(h, "GET", "/api/agent-office/options", nil)
	if got["options"].(map[string]any)["scene"] != "pirate" || got["theme"] != "dark" {
		t.Fatalf("options get mismatch: %v", got)
	}
	rec, _ = doJSON(h, "POST", "/api/agent-office/options", nil)
	if rec.Code != 400 {
		t.Fatalf("expected 400 for non-object body, got %d", rec.Code)
	}
	req := httptest.NewRequest("POST", "/api/agent-office/options", strings.NewReader(`[1,2]`))
	recArr := httptest.NewRecorder()
	h.ServeHTTP(recArr, req)
	if recArr.Code != 400 {
		t.Fatalf("expected 400 for array body, got %d", recArr.Code)
	}

	for _, u := range []string{
		"/api/agent-office/snapshot?hours=0",
		"/api/agent-office/snapshot?hours=721",
		"/api/agent-office/snapshot?hours=abc",
		"/api/agent-office/snapshot?max_sessions=201",
		"/api/agent-office/snapshot?max_sessions=0",
		"/api/agent-office/snapshot?private=maybe",
	} {
		if rec, _ := doJSON(h, "GET", u, nil); rec.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d", u, rec.Code)
		}
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("IHUB_CONFIG_DIR"), "ihub.yaml"), []byte("theme: light\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, snap := doJSON(h, "GET", "/api/agent-office/snapshot?hours=48&private=False&max_sessions=40", nil)
	if rec.Code != 200 || snap["theme"] != "light" || snap["v"].(float64) != 2 || snap["text"] != true {
		t.Fatalf("snapshot response mismatch: %d %v", rec.Code, snap)
	}
	if _, ok := snap["sessions"].([]any); !ok {
		t.Fatalf("sessions must be array: %T", snap["sessions"])
	}
	// private=true forces text=false even when options text=true.
	_, priv := doJSON(h, "GET", "/api/agent-office/snapshot?private=true", nil)
	if priv["text"] != false {
		t.Fatalf("private snapshot must have text=false: %v", priv)
	}

	// Assets and icons allowlist and traversal protection.
	recA := httptest.NewRecorder()
	h.ServeHTTP(recA, httptest.NewRequest("GET", "/api/agent-office/assets/app.js", nil))
	if recA.Code != 200 || recA.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || recA.Body.Len() < 1000 {
		t.Fatalf("asset serve failed: %d %s", recA.Code, recA.Header().Get("Content-Type"))
	}
	if recA.Header().Get("Content-Security-Policy") != "" {
		// CSP is applied by host static server; API-served JS just has correct MIME.
	}
	for _, badPath := range []string{
		"/api/agent-office/assets/secret.txt",
		"/api/agent-office/assets/index.html",
		"/api/agent-office/assets/..%2Fgo.mod",
		"/api/agent-office/icons/..%2F..%2Fgo.mod",
	} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest("GET", badPath, nil))
		if r.Code != 404 {
			t.Fatalf("expected 404 for %s, got %d", badPath, r.Code)
		}
	}
	recI := httptest.NewRecorder()
	h.ServeHTTP(recI, httptest.NewRequest("GET", "/api/agent-office/icons/cindy.png", nil))
	if recI.Code != 200 || recI.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("icon serve failed: %d", recI.Code)
	}
}

func TestOpenRoutesSafeQuotingAndDispatch(t *testing.T) {
	_ = setupTestEnv(t)
	orig := startDetached
	defer func() { startDetached = orig }()
	var calls [][]string
	startDetached = func(args []string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	}
	h := NewHandler()

	// Cindy deep link.
	rec, res := doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": "CINDY", "session": "abc-123"})
	if rec.Code != 200 || res["method"] != "deeplink" || res["target"] != "cindy://session/abc-123" {
		t.Fatalf("cindy deeplink failed: %d %v", rec.Code, res)
	}
	if len(calls) != 1 || calls[0][0] != "open" {
		t.Fatalf("expected open invocation, got %v", calls)
	}

	// Unsafe session chars are dropped; without session only base binary name is used.
	calls = nil
	rec, res = doJSON(h, "POST", "/api/agent-office/open", map[string]any{
		"agent": "claude", "session": "evil; touch /tmp/pwn", "cwd": "/nonexistent",
	})
	if rec.Code != 200 || res["method"] != "terminal" || res["target"] != "claude" {
		t.Fatalf("unsafe session must be dropped: %v", res)
	}

	// Safe session + cwd with spaces and single quote -> shlex quoted.
	cwd := filepath.Join(t.TempDir(), "it's a dir")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	_, res = doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": "claude", "session": "s-1", "cwd": cwd})
	target := mapStrVal(res, "target")
	wantSuffix := "claude --resume s-1"
	if !strings.HasSuffix(target, wantSuffix) || !strings.HasPrefix(target, "cd '") || !strings.Contains(target, `'\''s a dir'`) {
		t.Fatalf("shell quoting mismatch: %s", target)
	}
	// osascript was invoked with escaped script.
	last := calls[len(calls)-1]
	if last[0] != "osascript" || !strings.Contains(last[2], `tell application "Terminal"`) {
		t.Fatalf("osascript args: %v", last)
	}

	// DSH session- prefix stripping.
	_, res = doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": "dsh", "session": "session-42"})
	if mapStrVal(res, "target") != "dsh --resume 42" {
		t.Fatalf("dsh strip failed: %v", res)
	}

	// GUI app launch.
	_, res = doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": "zed", "cwd": cwd})
	if res["method"] != "app" || res["target"] != "Zed" {
		t.Fatalf("gui app open failed: %v", res)
	}

	// Bad payload / unsupported agent.
	if rec, _ := doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": ""}); rec.Code != 400 {
		t.Fatalf("expected 400 for empty agent, got %d", rec.Code)
	}
	if rec, b := doJSON(h, "POST", "/api/agent-office/open", map[string]any{"agent": "unknown-agent"}); rec.Code != 400 || b["ok"] != false {
		t.Fatalf("expected 400 unsupported agent, got %d %v", rec.Code, b)
	}
}

func TestWallTileMatchesLegacyShape(t *testing.T) {
	_ = setupTestEnv(t)
	now := time.Now().UnixMilli()
	src := sourceSpec{
		Agent: "pi", Kind: "pi", Root: t.TempDir(), Depth: 0,
		Match: func(n, _ string) bool { return strings.HasSuffix(n, ".jsonl") },
	}
	sc := newScanner()
	sc.customSources = []sourceSpec{src}
	sc.hasCustom = true
	sc.includeSQLite = false

	// Write 5 sessions directly into scanner cache via files.
	for i := 0; i < 5; i++ {
		name := strings.Repeat("a", i+1) + ".jsonl"
		p := filepath.Join(src.Root, name)
		content := `{"type":"session","id":"sess-` + strconv.Itoa(i) + `","cwd":"/tmp/proj` + strconv.Itoa(i) + `","timestamp":` + intToStr(now-int64(i)*10000) + `}` + "\n" +
			`{"type":"message","timestamp":` + intToStr(now-int64(i)*10000) + `,"message":{"role":"user","content":"Task number ` + strconv.Itoa(i) + `"}}` + "\n"
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	origGlobal := globalScanner
	globalScanner = sc
	defer func() { globalScanner = origGlobal }()

	// First scan: all 5 phase thinking (from user prompt).
	snap := getSnapshot(24, false, 40)
	sessions := snap["sessions"].([]map[string]any)
	need, work, _ := classifySessions(sessions, now)
	if len(sessions) != 5 || work != 5 || need != 0 {
		t.Fatalf("unexpected sessions classify: %d need=%d work=%d", len(sessions), need, work)
	}

	h := NewHandler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/tile/cells", nil)
	req.Header.Set("X-IHub-Locale", "zh-CN")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var resp struct {
		Cells []kit.Cell `json:"cells"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Cells) != 1 {
		t.Fatalf("tile decode failed: %v", err)
	}
	c := resp.Cells[0]
	if c.ID != "agent-office.live" || c.Zone != "status" || c.Order != 55 || c.StaleAfter != 60 ||
		c.Source != "agent-office:live" || c.Href != "/?tool=agent-office" || c.Title != "Agent 办公室" {
		t.Fatalf("cell metadata mismatch: %+v", c)
	}
	if c.Summary != "0 等你 · 5 工作中 · 0 已完成" || len(c.Blocks) != 3 || len(c.Detail) != 4 {
		t.Fatalf("cell content mismatch: summary=%s detail=%d blocks=%+v", c.Summary, len(c.Detail), c.Blocks)
	}
	if c.Embed == nil || c.Embed.HTML != heroHTML || c.Embed.Data == nil {
		t.Fatal("embed missing")
	}
	if !strings.Contains(c.Embed.HTML, "<div class=\"counts\">") {
		t.Fatal("hero html not embedded from file")
	}
}
