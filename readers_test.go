package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestClipTextToolLineAndParseMS(t *testing.T) {
	if got := clipText("  hello\n\t  world  ", 50); got != "hello world" {
		t.Fatalf("clip ws: %q", got)
	}
	if got := clipText("abcdefghij", 5); got != "abcd…" {
		t.Fatalf("clip ellipsis: %q", got)
	}
	if got := toolLine("Bash", map[string]any{"command": []any{"npm", "test"}}); got != "Bash · npm test" {
		t.Fatalf("list command: %s", got)
	}
	// Empty command string is not None in Python so it wins over file_path.
	if got := toolLine("Read", map[string]any{"command": "", "file_path": "a.go"}); got != "Read" {
		t.Fatalf("empty cmd precedence: %s", got)
	}
	if got := toolLine("exec", "exec_command({ cmd: \"echo \\\"hi\\\"\" })"); !strings.HasPrefix(got, "exec · ") {
		t.Fatalf("exec regex: %s", got)
	}
	if got := parseMS(float64(1798600000.5)); got != 1798600000500 {
		t.Fatalf("seconds to ms: %d", got)
	}
	if got := parseMS(int64(1798600000500)); got != 1798600000500 {
		t.Fatalf("ms passthrough: %d", got)
	}
	if got := parseMS("2026-12-30T01:00:00Z"); got != 1798592400000 {
		t.Fatalf("iso ms: %d", got)
	}
	if realPrompt("<system-reminder>no</system-reminder>") != "" || realPrompt("# AGENTS.md\nx") != "" || realPrompt("ok") != "ok" {
		t.Fatal("realPrompt filter mismatch")
	}
}

func TestIncrementalEqualsWholeAcrossReaders(t *testing.T) {
	now := int64(1798606207831)
	type tc struct {
		kind, agent, sid string
		sub              bool
		meta, usage      any
		text             string
	}
	cases := []tc{
		{
			kind: "claude", agent: "claude", sid: "c1",
			text: strings.Join([]string{
				`{"type":"user","cwd":"/tmp/p","timestamp":"2026-12-30T01:00:00Z","message":{"role":"user","content":"hello"}}`,
				`{"type":"assistant","timestamp":"2026-12-30T01:00:01Z","message":{"id":"a1","role":"assistant","model":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
				`{"type":"user","timestamp":"2026-12-30T01:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1"}]}}`,
				`{"type":"assistant","timestamp":"2026-12-30T01:00:03Z","message":{"id":"a2","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}}`,
			}, "\n"),
		},
		{
			kind: "codex", agent: "codex", sid: "cx1",
			text: strings.Join([]string{
				`{"type":"session_meta","timestamp":"2026-12-30T01:00:00Z","payload":{"id":"cx1","cwd":"/tmp/c"}}`,
				`{"type":"event_msg","timestamp":"2026-12-30T01:00:01Z","payload":{"type":"user_message","message":"do"}}`,
				`{"type":"response_item","timestamp":"2026-12-30T01:00:02Z","payload":{"type":"function_call","call_id":"f1","name":"shell","arguments":"{\"command\":\"pwd\"}"}}`,
				`{"type":"event_msg","timestamp":"2026-12-30T01:00:03Z","payload":{"type":"request_user_input"}}`,
				`{"type":"response_item","timestamp":"2026-12-30T01:00:04Z","payload":{"type":"function_call_output","call_id":"f1","output":"ok"}}`,
			}, "\n"),
		},
		{
			kind: "kimi", agent: "kimi", sid: "k1/sub",
			meta: map[string]any{"title": "K 标题", "workDir": "/tmp/k"},
			text: strings.Join([]string{
				`{"type":"turn.prompt","input":[{"type":"text","text":"问个问题"}],"time":1798600001000}`,
				`{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"第一"}},"time":1798600001200}`,
				`{"type":"context.append_loop_event","event":{"type":"content.part","part":{"type":"text","text":"第二"}},"time":1798600001300}`,
				`{"type":"interaction.request","id":"r1","kind":"approval","time":1798600001400}`,
				`{"type":"context.append_loop_event","event":{"type":"tool.call","toolCallId":"tc1","name":"Bash","args":{"command":"ls"}},"time":1798600001500}`,
				`{"type":"interaction.resolved","id":"r1","time":1798600001600}`,
				`{"type":"context.append_loop_event","event":{"type":"tool.result","toolCallId":"tc1"},"time":1798600001700}`,
				`{"type":"usage.record","usage":{"inputTokens":100,"outputTokens":20},"time":1798600001800}`,
				`{"type":"turn.ended","reason":"completed","time":1798600002000}`,
			}, "\n"),
		},
		{
			kind: "grok", agent: "grok", sid: "g1",
			meta:  map[string]any{"info": map[string]any{"cwd": "/tmp/g"}, "generated_title": "GT"},
			usage: map[string]any{"turns": []any{map[string]any{"endedAt": float64(1798600004000), "inputTokens": 500.0, "cachedReadTokens": 100.0, "outputTokens": 50.0}}},
			text: strings.Join([]string{
				`{"timestamp":"2026-12-30T01:00:00Z","params":{"_meta":{"turnStartMs":1798600000000},"update":{"sessionUpdate":"user_message_chunk","content":{"text":"你"}}}}`,
				`{"timestamp":"2026-12-30T01:00:00Z","params":{"_meta":{"turnStartMs":1798600000000},"update":{"sessionUpdate":"user_message_chunk","content":{"text":"好"}}}}`,
				`{"timestamp":"2026-12-30T01:00:01Z","params":{"_meta":{"streamStartMs":1798600001000},"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"hi"}}}}`,
				`{"timestamp":"2026-12-30T01:00:01Z","params":{"_meta":{"streamStartMs":1798600001000},"update":{"sessionUpdate":"agent_message_chunk","content":{"text":" there"}}}}`,
				`{"timestamp":"2026-12-30T01:00:02Z","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"g-t1","title":"Bash"}}}`,
				`{"timestamp":"2026-12-30T01:00:03Z","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"g-t1","status":"completed"}}}`,
				`{"timestamp":"2026-12-30T01:00:04Z","params":{"update":{"sessionUpdate":"turn_completed","stop_reason":"end_turn"}}}`,
			}, "\n"),
		},
	}

	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			whole, err := readWhole(c.kind, c.agent, c.sid, c.sub, c.meta, c.usage, c.text, now)
			if err != nil {
				t.Fatal(err)
			}
			// Feed one line at a time through a single incremental SessionReader.
			r, err := newSessionReader(c.kind, c.agent, c.sid, c.sub, nil, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(c.text, "\n")
			var got map[string]any
			for i, line := range lines {
				hasMeta := i == 0
				hasUsage := i == 0 && c.kind == "grok"
				got = r.updateItems([]string{line}, c.meta, hasMeta, c.usage, hasUsage, now)
			}
			r.finalizeUsage(now)
			wb, _ := json.Marshal(whole)
			gb, _ := json.Marshal(got)
			if string(wb) != string(gb) {
				t.Fatalf("incremental != whole\nwhole: %s\ngot:   %s", wb, gb)
			}
			if c.kind == "kimi" {
				if got["phase"] != "done" || got["title"] != "K 标题" {
					t.Fatalf("kimi reconcile failed: %v", got)
				}
				msgs := getMessages(got)
				foundStream := false
				for _, m := range msgs {
					if m["role"] == "assistant" && m["text"] == "第一第二" {
						foundStream = true
					}
				}
				if !foundStream {
					t.Fatalf("kimi streamed assistant chunks not merged: %+v", msgs)
				}
			}
			if c.kind == "grok" && mapIntVal(got, "tokensToday") != 450 {
				t.Fatalf("grok usage tokensToday expected 450, got %d", mapIntVal(got, "tokensToday"))
			}
		})
	}
}

func TestReaderMessageCapAndSpecialAgents(t *testing.T) {
	// Copilot error and tool lifecycle.
	cop := `{"type":"session.start","timestamp":"2026-12-30T01:00:00Z","data":{"context":{"gitRoot":"/repo"},"selectedModel":"m"}}
{"type":"user.message","timestamp":"2026-12-30T01:00:01Z","data":{"content":{"text":"go"}}}
{"type":"tool.execution_start","timestamp":"2026-12-30T01:00:02Z","data":{"tool_name":"bash","callId":"t"}}
{"type":"tool.execution_error","timestamp":"2026-12-30T01:00:03Z","data":{"toolCallId":"t","message":"boom"}}`
	s, err := readWhole("copilot", "copilot", "id1", false, nil, nil, cop, 1798606207831)
	if err != nil || s["phase"] != "error" || s["error"] != "boom" || s["project"] != "repo" {
		t.Fatalf("copilot: %v %v", s, err)
	}

	// Message cap stays at 8.
	r, _ := newSessionReader("gemini", "gemini", "g", false, nil, nil, 1798606207831)
	for i := 0; i < 20; i++ {
		r.updateItems([]string{`{"type":"gemini","content":"reply ` + strconv.Itoa(i) + `","timestamp":"2026-12-30T01:00:00Z"}`}, nil, false, nil, false, 1798606207831)
	}
	if len(getMessages(r.session)) != messagesMax {
		t.Fatalf("expected %d messages, got %d", messagesMax, len(getMessages(r.session)))
	}
}
