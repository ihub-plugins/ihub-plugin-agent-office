package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestIDOfAndParentOf(t *testing.T) {
	pi := &sourceSpec{Kind: "pi"}
	if got := idOf(pi, "/x/sessions/2026-10-27T12-12-11-896Z_01a17d46-74f8.jsonl"); got != "01a17d46-74f8" {
		t.Fatalf("pi idOf: %s", got)
	}
	codex := &sourceSpec{Kind: "codex"}
	if got := idOf(codex, "/x/rollout-2026-12-30T01-00-00-123e4567-e89b-42d3-a456-426614174000_2.jsonl"); got != "123e4567-e89b-42d3-a456-426614174000" {
		t.Fatalf("codex idOf: %s", got)
	}
	kimi := &sourceSpec{Kind: "kimi"}
	if got := idOf(kimi, "/k/sessions/ws1/s1/agents/main/wire.jsonl"); got != "s1" {
		t.Fatalf("kimi main idOf: %s", got)
	}
	subPath := "/k/sessions/ws1/s1/agents/agent1/wire.jsonl"
	if got := idOf(kimi, subPath); got != "s1/agent1" {
		t.Fatalf("kimi child idOf: %s", got)
	}
	if got := parentOf(kimi, subPath, "s1/agent1"); got != "s1" {
		t.Fatalf("kimi parentOf: %s", got)
	}
	agy := &sourceSpec{Kind: "antigravity"}
	if got := idOf(agy, "/b/brain/conv-9/.system_generated/logs/transcript.jsonl"); got != "conv-9" {
		t.Fatalf("agy idOf: %s", got)
	}
	claudeSub := &sourceSpec{Kind: "claude", Subagent: true}
	if got := parentOf(claudeSub, "/c/projects/p/12345/subagents/agent-a.jsonl", "agent-a"); got != "12345" {
		t.Fatalf("claude sub parentOf: %s", got)
	}
}

func TestCursorFramingAndExtendedTail(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	// Complete JSON object at EOF without trailing newline is speculatively committed.
	part1 := `{"type":"session","id":"pretty1"`
	if err := os.WriteFile(p, []byte(part1), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	cur := newCursor()
	lines, err := readAppended(statInfo(p, st), cur)
	if err != nil || len(lines) != 0 {
		t.Fatalf("incomplete json without newline should yield nothing: %v %v", lines, err)
	}
	part2 := `}`
	_ = os.WriteFile(p, append([]byte(part1), []byte(part2)...), 0o644)
	st, _ = os.Stat(p)
	lines, err = readAppended(statInfo(p, st), cur)
	if err != nil || len(lines) != 1 || !cur.committedTail {
		t.Fatalf("expected committed tail: lines=%d tail=%v err=%v", len(lines), cur.committedTail, err)
	}
	fh, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = fh.WriteString(" trailing")
	_ = fh.Close()
	st, _ = os.Stat(p)
	_, err = readAppended(statInfo(p, st), cur)
	if !errors.Is(err, errExtTail) {
		t.Fatalf("expected errExtTail, got %v", err)
	}

	// Newline-terminated segments are yielded per line; JSON filtering happens in the reader.
	cur2 := newCursor()
	p2 := filepath.Join(dir, "s2.jsonl")
	_ = os.WriteFile(p2, []byte("not json\n[1,2]\n{\"ok\":1\n}"), 0o644)
	st, _ = os.Stat(p2)
	lines, err = readAppended(statInfo(p2, st), cur2)
	if err != nil || len(lines) != 3 || lines[0] != "not json" {
		t.Fatalf("unexpected newline segment lines: %#v err=%v", lines, err)
	}
	r, _ := newSessionReader("pi", "pi", "x", false, nil, nil, 1798600000000)
	sess := r.updateItems(lines, nil, false, nil, false, 1798600000000)
	_ = sess // non-JSON segments ignored by parseJSONRecords
}

func TestScannerIncrementalZstdGeminiAndTruncateWitness(t *testing.T) {
	_ = setupTestEnv(t)
	root := t.TempDir()
	now := time.Now().UnixMilli()

	// 1) Regular JSONL with source-specific mtime.
	piDir := filepath.Join(root, "pi")
	_ = os.MkdirAll(filepath.Join(piDir, "proj-slug"), 0o755)
	piPath := filepath.Join(piDir, "proj-slug", "s1.jsonl")
	writePi := func(extra string) {
		data := `{"type":"session","id":"p-real","cwd":"/work/proj","timestamp":` + intToStr(now-60000) + `}` + "\n" + extra
		if err := os.WriteFile(piPath, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePi(`{"type":"message","timestamp":` + intToStr(now-50000) + `,"message":{"role":"user","content":"hello world"}}` + "\n")

	// 2) Zstd DSH file at depth 2.
	dshDir := filepath.Join(root, "dsh", "ws", "sess-d1")
	_ = os.MkdirAll(dshDir, 0o755)
	dshPath := filepath.Join(dshDir, "session.v4.jsonl.zstd")
	dshText := `{"type":"session","id":"d1","cwd":"/work/dsh","createdAt":"2026-12-30T01:00:00Z"}` + "\n" +
		`{"type":"user/message","data":{"source":{"kind":"user"},"content":"debug dsh"},"time":` + intToStr(now-40000) + `}` + "\n"
	compressZ := func(s string) {
		var buf bytes.Buffer
		w, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(s))
		_ = w.Close()
		if err := os.WriteFile(dshPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compressZ(dshText)

	// 3) Gemini whole JSON document.
	gemDir := filepath.Join(root, "gem")
	_ = os.MkdirAll(filepath.Join(gemDir, "ws", "sub"), 0o755)
	gemPath := filepath.Join(gemDir, "ws", "sub", "session-g1.json")
	gemDoc := `{"sessionId":"gem-1","startTime":"2026-12-30T01:00:00Z","messages":[{"type":"user","content":"gem prompt","timestamp":"2026-12-30T01:00:01Z"}]}`
	if err := os.WriteFile(gemPath, []byte(gemDoc), 0o644); err != nil {
		t.Fatal(err)
	}

	srcs := []sourceSpec{
		{Agent: "pi", Kind: "pi", Root: piDir, Depth: 1, Match: isJSONLName},
		{Agent: "dsh", Kind: "dsh", Root: filepath.Join(root, "dsh"), Depth: 2, Match: func(n, _ string) bool { return n == "session.v4.jsonl.zstd" }},
		{Agent: "gemini", Kind: "gemini", Root: gemDir, Depth: 2, Match: func(n, _ string) bool { return strings.HasSuffix(n, ".json") }},
	}
	sc := newScanner()
	sc.customSources = srcs
	sc.hasCustom = true
	sc.includeSQLite = false

	snap := sc.snapshot(true, now, 2.0, 40)
	sessions := snap["sessions"].([]map[string]any)
	if len(sessions) != 3 {
		t.Fatalf("expected 3 sessions, got %d", len(sessions))
	}
	byAgent := map[string]map[string]any{}
	for _, s := range sessions {
		byAgent[mapStrVal(s, "agent")] = s
	}
	if byAgent["pi"]["session"] != "p-real" || byAgent["pi"]["title"] != "hello world" {
		t.Fatalf("pi session: %+v", byAgent["pi"])
	}
	if byAgent["dsh"]["title"] != "debug dsh" || byAgent["dsh"]["session"] != "d1" {
		t.Fatalf("dsh session mismatch: %+v", byAgent["dsh"])
	}
	if byAgent["gemini"]["query"] != "gem prompt" || byAgent["gemini"]["session"] != "gem-1" {
		t.Fatalf("gemini session: %+v", byAgent["gemini"])
	}

	// Zstd throttle: rewrite compressed file with new content but same/mostly-same size within throttle window.
	dshText2 := strings.ReplaceAll(dshText, "debug dsh", "debug dsh2")
	compressZ(dshText2)
	snap2 := sc.snapshot(true, now+100, 2.0, 40)
	for _, s := range snap2["sessions"].([]map[string]any) {
		if mapStrVal(s, "agent") == "dsh" && mapStrVal(s, "title") == "debug dsh2" {
			t.Fatal("zstd should be throttled within zstd_every window when size change detected")
		}
	}
	// Disable throttle and re-read.
	sc.zstdEveryMS = 0
	snap3 := sc.snapshot(true, now+200, 2.0, 40)
	foundDsh2 := false
	for _, s := range snap3["sessions"].([]map[string]any) {
		if mapStrVal(s, "agent") == "dsh" && mapStrVal(s, "title") == "debug dsh2" {
			foundDsh2 = true
		}
	}
	if !foundDsh2 {
		t.Fatal("zstd new content not decoded after throttle disabled")
	}

	// Incremental append + private=true hides prompt/title text but keeps project and stepName.
	fh, _ := os.OpenFile(piPath, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = fh.WriteString(`{"type":"message","timestamp":` + intToStr(now-10000) + `,"message":{"role":"assistant","content":[{"type":"toolCall","id":"tc","name":"bash","arguments":{"command":"go test"}}]}}` + "\n")
	_ = fh.Close()
	priv := sc.snapshot(false, now+300, 2.0, 40)
	for _, s := range priv["sessions"].([]map[string]any) {
		if mapStrVal(s, "agent") == "pi" {
			if s["query"] != "" || s["title"] != "proj" || mapStrVal(s, "step") != "bash" {
				t.Fatalf("private snapshot leak/field mismatch: %+v", s)
			}
		}
	}

	// Truncate-and-regrow with different prefix must rebuild instead of appending at offset.
	writePi(`{"type":"message","timestamp":` + intToStr(now-5000) + `,"message":{"role":"user","content":"brand new after truncate with longer padding content to ensure size exceeds previous offset"}}` + "\n")
	snap4 := sc.snapshot(true, now+400, 2.0, 40)
	for _, s := range snap4["sessions"].([]map[string]any) {
		if mapStrVal(s, "agent") == "pi" {
			if mapStrVal(s, "title") != "brand new after truncate with longer padding content to ensure size exceeds previous offset" && !strings.HasPrefix(mapStrVal(s, "title"), "brand new after truncate") {
				t.Fatalf("truncate-and-regrow failed: %+v", s)
			}
		}
	}
}

func TestScannerProcessOrphanAndSidecarsAndCodexIndex(t *testing.T) {
	_ = setupTestEnv(t)
	root := t.TempDir()
	now := time.Now().UnixMilli()

	// Claude-family source with live pid dir.
	projDir := filepath.Join(root, "claude-proj")
	liveDir := filepath.Join(root, "claude-live")
	_ = os.MkdirAll(filepath.Join(projDir, "proj-a"), 0o755)
	_ = os.MkdirAll(liveDir, 0o755)
	p := filepath.Join(projDir, "proj-a", "sess-gone.jsonl")
	logLine := `{"type":"user","sessionId":"sess-gone","cwd":"/tmp/goneproj","timestamp":` + intToStr(now-30000) + `,"message":{"role":"user","content":"still running?"}}` + "\n"
	_ = os.WriteFile(p, []byte(logLine), 0o644)
	old := time.UnixMilli(now - 20_000)
	_ = os.Chtimes(p, old, old)

	// PID file with dead PID marks pid file set valid and session absent from running set.
	pidJSON := `{"pid": 99999991, "sessionId": "other-session", "pidDomain": "` + runtime.GOOS + `"}`
	_ = os.WriteFile(filepath.Join(liveDir, "99999991.json"), []byte(pidJSON), 0o644)

	// Kimi source with meta state.json.
	kdir := filepath.Join(root, "kimi", "sessions", "ws", "ks1", "agents", "main")
	_ = os.MkdirAll(kdir, 0o755)
	kwire := filepath.Join(kdir, "wire.jsonl")
	_ = os.WriteFile(kwire, []byte(`{"type":"turn.prompt","input":"hi","time":`+intToStr(now-5000)+`}`+"\n"), 0o644)
	kmetaDir := filepath.Dir(filepath.Dir(filepath.Dir(kwire)))
	_ = os.WriteFile(filepath.Join(kmetaDir, "state.json"), []byte(`{"title":"Initial Meta","cwd":"/tmp/km"}`), 0o644)

	// Codex source with session_index.jsonl title.
	codexHome := filepath.Join(root, "codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	cxDir := filepath.Join(codexHome, "sessions", "2026", "12", "30")
	_ = os.MkdirAll(cxDir, 0o755)
	cxUUID := "123e4567-e89b-42d3-a456-426614174000"
	_ = os.WriteFile(filepath.Join(cxDir, "rollout-2026-12-30T01-00-00-"+cxUUID+".jsonl"),
		[]byte(`{"type":"session_meta","timestamp":"2026-12-30T01:00:00Z","payload":{"id":"`+cxUUID+`","cwd":"/tmp/cx"}}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"),
		[]byte(`{"id":"`+cxUUID+`","thread_name":"Indexed Thread Title"}`+"\n"), 0o644)

	srcs := []sourceSpec{
		{Agent: "claude", Kind: "claude", Root: projDir, Depth: 1, Live: liveDir, Match: isJSONLName},
		{Agent: "kimi", Kind: "kimi", Root: filepath.Join(root, "kimi", "sessions"), Depth: 4, Match: func(n, _ string) bool { return n == "wire.jsonl" },
			Meta: func(path string) string {
				return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(path))), "state.json")
			}},
		{Agent: "codex", Kind: "codex", Root: filepath.Join(codexHome, "sessions"), Depth: 3,
			Match: func(n, _ string) bool { return strings.HasPrefix(n, "rollout-") && strings.HasSuffix(n, ".jsonl") }},
	}
	sc := newScanner()
	sc.customSources = srcs
	sc.hasCustom = true
	sc.includeSQLite = false

	snap := sc.snapshot(true, now, 2.0, 40)
	got := map[string]map[string]any{}
	for _, s := range snap["sessions"].([]map[string]any) {
		got[mapStrVal(s, "agent")] = s
	}
	if got["claude"]["phase"] != "aborted" {
		t.Fatalf("expected orphaned claude session aborted, got %v", got["claude"])
	}
	if got["kimi"]["title"] != "Initial Meta" || got["kimi"]["cwd"] != "/tmp/km" {
		t.Fatalf("kimi meta not applied: %+v", got["kimi"])
	}
	if got["codex"]["title"] != "Indexed Thread Title" {
		t.Fatalf("codex index title not applied: %+v", got["codex"])
	}

	// Sidecar metadata-only update (wire.jsonl unchanged) must refresh title.
	_ = os.WriteFile(filepath.Join(kmetaDir, "state.json"), []byte(`{"title":"Updated Meta","cwd":"/tmp/km"}`), 0o644)
	snap2 := sc.snapshot(true, now+100, 2.0, 40)
	for _, s := range snap2["sessions"].([]map[string]any) {
		if mapStrVal(s, "agent") == "kimi" && mapStrVal(s, "title") != "Updated Meta" {
			t.Fatalf("kimi meta update not picked up: %v", s["title"])
		}
	}
}
