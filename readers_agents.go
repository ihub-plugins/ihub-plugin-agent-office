package main

import (
	"encoding/json"
	"strings"
)

func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

func orVal(a, b any) any {
	if pyTruthy(a) {
		return a
	}
	return b
}

func pyEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if isFiniteNum(a) && isFiniteNum(b) {
		return numFloat(a) == numFloat(b)
	}
	return valStr(a) == valStr(b)
}

func orString(a, b any) string {
	if pyTruthy(a) {
		return valStr(a)
	}
	return valStr(b)
}

// ---- Claude Code (and compatible formats: Qoder, WorkBuddy, CodeBuddy) -----

func claudeProcessor(tr *sessionTracker, subagent bool) func(map[string]any) {
	s := tr.s
	if subagent {
		s["subagent"] = true
	}
	type usagePair struct {
		ts     int64
		tokens float64
	}
	responseUsage := map[string]usagePair{}

	return func(d map[string]any) {
		ts := parseMS(d["timestamp"])
		if pyTruthy(d["sessionId"]) && mapStrVal(s, "id") == "" {
			s["id"] = valStr(d["sessionId"])
		}
		if pyTruthy(d["cwd"]) {
			setCwd(s, d["cwd"])
		}
		if d["type"] == "custom-title" && pyTruthy(d["customTitle"]) {
			s["title"] = clipText(d["customTitle"], titleMax)
			tr.named = true
		} else if d["type"] == "ai-title" && pyTruthy(d["aiTitle"]) && !tr.named {
			s["title"] = clipText(d["aiTitle"], titleMax)
		}
		if pyTruthy(d["isSidechain"]) && s["subagent"] != true {
			return
		}
		m := asMap(d["message"])
		if m == nil {
			return
		}
		if d["type"] == "user" && m["role"] == "user" {
			content := m["content"]
			if list, ok := content.([]any); ok {
				results := 0
				for _, item := range list {
					if b := asMap(item); b != nil && b["type"] == "tool_result" {
						tr.answered(b["tool_use_id"], ts)
						results++
					}
				}
				if results > 0 {
					return
				}
				txt := textOf(content)
				if interruptedRe.MatchString(strings.TrimSpace(txt)) {
					s["phase"] = "aborted"
					setPending(s, nil)
					tr.touch(ts)
					return
				}
				if !pyTruthy(d["isMeta"]) {
					tr.prompted(txt, ts)
				}
			} else if !pyTruthy(d["isMeta"]) {
				if interruptedRe.MatchString(strings.TrimSpace(valStr(content))) {
					s["phase"] = "aborted"
					setPending(s, nil)
					tr.touch(ts)
					return
				}
				tr.prompted(content, ts)
			}
			return
		}
		if d["type"] == "assistant" && m["role"] == "assistant" {
			model := m["model"]
			if pyTruthy(model) && model != "<synthetic>" {
				s["model"] = valStr(model)
			}
			if u := asMap(m["usage"]); u != nil {
				num := func(k string) float64 {
					if isFiniteNum(u[k]) {
						return numFloat(u[k])
					}
					return 0
				}
				prompt := num("input_tokens") + num("cache_creation_input_tokens") + num("cache_read_input_tokens")
				out := num("output_tokens")
				if prompt+out > 0 {
					ctx := int64(prompt + out)
					s["context"] = ctx
					if ctx > 200000 {
						s["contextWindow"] = int64(1000000)
					} else {
						s["contextWindow"] = int64(200000)
					}
				}
				tokens := num("input_tokens") + num("cache_creation_input_tokens") + out
				if msgID := m["id"]; msgID != nil {
					key := valStr(msgID)
					if old, ok := responseUsage[key]; ok {
						tr.adjustTokens(old.ts, -old.tokens)
					}
					responseUsage[key] = usagePair{ts, tokens}
					tr.addTokens(ts, tokens)
				} else {
					tr.addTokens(ts, tokens)
				}
			}
			blocks, _ := m["content"].([]any)
			txt := joinAssistantTexts(blocks)
			if txt != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}
			hasToolUse := false
			for _, item := range blocks {
				if b := asMap(item); b != nil && b["type"] == "tool_use" {
					hasToolUse = true
					tr.called(b["id"], b["name"], b["input"], ts)
				}
			}
			if pyTruthy(d["isApiErrorMessage"]) {
				s["phase"] = "error"
				s["error"] = clipText(txt, 160)
				setPending(s, nil)
			} else if m["stop_reason"] == "end_turn" || m["stop_reason"] == "stop_sequence" {
				s["phase"] = "done"
				setPending(s, nil)
			} else if !hasToolUse && getPhase(s) != "tool" {
				s["phase"] = "thinking"
			}
			tr.touch(ts)
		}
	}
}

// ---- Codex -----------------------------------------------------------------

func codexProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	return func(d map[string]any) {
		ts := parseMS(d["timestamp"])
		p := asMap(d["payload"])
		if p == nil {
			p = map[string]any{}
		}
		dtype := d["type"]
		if dtype == "session_meta" {
			s["id"] = valStr(orVal(p["id"], orVal(p["session_id"], s["id"])))
			if pyTruthy(p["cwd"]) {
				setCwd(s, p["cwd"])
			}
			touchTS := parseMS(p["timestamp"])
			if touchTS == 0 {
				touchTS = ts
			}
			tr.touch(touchTS)
			return
		}
		if dtype == "turn_context" && pyTruthy(p["cwd"]) {
			setCwd(s, p["cwd"])
			if pyTruthy(p["model"]) {
				s["model"] = valStr(p["model"])
			}
		}
		if dtype == "event_msg" {
			switch valStr(p["type"]) {
			case "thread_settings_applied":
				if tsObj := asMap(p["thread_settings"]); tsObj != nil && pyTruthy(tsObj["model"]) {
					s["model"] = valStr(tsObj["model"])
				}
			case "thread_name_updated":
				if pyTruthy(p["thread_name"]) {
					s["title"] = clipText(p["thread_name"], titleMax)
				}
			case "task_started":
				s["phase"] = "thinking"
				setPending(s, nil)
				s["error"] = ""
				tr.touch(ts)
			case "user_message":
				tr.prompted(p["message"], ts)
			case "item_completed":
				item := asMap(p["item"])
				if item != nil && item["type"] == "UserMessage" {
					tr.prompted(textOf(item["content"]), ts)
				}
			case "exec_approval_request", "apply_patch_approval_request", "request_permissions":
				s["phase"] = "approval"
				if pyTruthy(p["command"]) {
					s["stepName"] = "shell"
					s["step"] = toolLine("shell", map[string]any{"command": p["command"]})
				} else {
					if p["type"] == "apply_patch_approval_request" {
						s["stepName"] = "apply_patch"
					} else {
						s["stepName"] = "request_permissions"
					}
					s["step"] = s["stepName"]
				}
				tr.touch(ts)
			case "request_user_input":
				s["phase"] = "ask"
				tr.touch(ts)
			case "token_count":
				info := asMap(p["info"])
				last := asMap(info["last_token_usage"])
				if last != nil {
					num := func(k string) float64 {
						if isFiniteNum(last[k]) {
							return numFloat(last[k])
						}
						return 0
					}
					s["context"] = int64(num("input_tokens") + num("output_tokens"))
					if win := info["model_context_window"]; isFiniteNum(win) && numFloat(win) > 0 {
						s["contextWindow"] = int64(numFloat(win))
					}
					tr.addTokens(ts, num("input_tokens")-num("cached_input_tokens")+num("output_tokens"))
				}
			case "agent_message":
				if pyTruthy(p["message"]) {
					s["reply"] = clipText(p["message"], textMax)
					tr.message("assistant", p["message"], ts, "", false)
				}
				tr.touch(ts)
			case "task_complete":
				s["phase"] = "done"
				setPending(s, nil)
				doneTS := parseMS(p["completed_at"])
				if doneTS == 0 {
					doneTS = ts
				}
				if pyTruthy(p["last_agent_message"]) {
					s["reply"] = clipText(p["last_agent_message"], textMax)
					tr.message("assistant", p["last_agent_message"], doneTS, "", false)
				}
				tr.touch(doneTS)
			case "turn_aborted":
				s["phase"] = "aborted"
				setPending(s, nil)
				doneTS := parseMS(p["completed_at"])
				if doneTS == 0 {
					doneTS = ts
				}
				tr.touch(doneTS)
			case "error":
				s["phase"] = "error"
				s["error"] = clipText(p["message"], 160)
				setPending(s, nil)
				tr.touch(ts)
			}
			return
		}
		if dtype == "response_item" {
			switch valStr(p["type"]) {
			case "function_call":
				tr.called(p["call_id"], p["name"], p["arguments"], ts)
			case "custom_tool_call":
				tr.called(p["call_id"], p["name"], p["input"], ts)
			case "local_shell_call":
				action := asMap(p["action"])
				tr.called(p["call_id"], "shell", map[string]any{"command": action["command"]}, ts)
			case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
				tr.answered(p["call_id"], ts)
			case "message":
				if p["role"] == "assistant" {
					txt := strings.TrimSpace(textOf(p["content"]))
					if txt != "" {
						s["reply"] = clipText(txt, textMax)
						tr.message("assistant", txt, ts, "", false)
					}
				}
				tr.touch(ts)
			case "reasoning":
				if ph := getPhase(s); ph != "tool" && ph != "approval" {
					if ph != "done" {
						s["phase"] = "thinking"
					}
				}
				tr.touch(ts)
			}
		}
	}
}

// ---- DeepSeek Harness (DSH) ------------------------------------------------

func dshProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	return func(d map[string]any) {
		ts := parseMS(orVal(d["time"], d["createdAt"]))
		x := asMap(d["data"])
		if x == nil {
			x = map[string]any{}
		}
		switch valStr(d["type"]) {
		case "session":
			if pyTruthy(d["id"]) {
				s["id"] = valStr(d["id"])
			}
			if pyTruthy(d["cwd"]) {
				setCwd(s, d["cwd"])
			}
			tr.touch(parseMS(d["createdAt"]))
		case "session/title":
			if pyTruthy(x["title"]) {
				s["title"] = clipText(x["title"], titleMax)
			}
		case "working-directory/change":
			cwd := orVal(x["cwd"], x["to"])
			if pyTruthy(cwd) {
				setCwd(s, cwd)
			}
		case "model/selection":
			if pyTruthy(x["model"]) {
				s["model"] = valStr(x["model"])
			}
		case "user/message":
			if src := asMap(x["source"]); src != nil && src["kind"] == "user" {
				tr.prompted(textOf(x["content"]), ts)
			}
		case "turn/start":
			s["phase"] = "thinking"
			setPending(s, nil)
			s["error"] = ""
			tr.touch(ts)
		case "tool/call":
			tr.called(x["callId"], x["name"], x["arguments"], ts)
		case "approval/asked":
			s["phase"] = "approval"
			tr.touch(ts)
		case "approval/decided":
			if getPhase(s) == "approval" {
				if len(getPending(s)) > 0 {
					s["phase"] = "tool"
				} else {
					s["phase"] = "thinking"
				}
			}
			tr.touch(ts)
		case "tool/result":
			msg := asMap(x["message"])
			src := asMap(msg["source"])
			callID := orVal(msg["toolCallId"], src["callId"])
			tr.answered(callID, ts)
		case "assistant/message":
			msg := asMap(x["message"])
			txt := ""
			if c, ok := msg["content"].([]any); ok {
				parts := []string{}
				for _, item := range c {
					if b := asMap(item); b != nil && b["type"] == "text" {
						parts = append(parts, valStr(b["text"]))
					}
				}
				txt = strings.TrimSpace(strings.Join(parts, "\n"))
			}
			if txt != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}
			tr.touch(ts)
		case "turn/end":
			reason := asMap(x["reason"])
			kind := valStr(reason["kind"])
			setPending(s, nil)
			if kind == "aborted" {
				s["phase"] = "aborted"
			} else if kind == "error" {
				s["phase"] = "error"
				errObj := asMap(reason["error"])
				s["error"] = clipText(errObj["message"], 160)
			} else {
				s["phase"] = "done"
			}
			tr.touch(ts)
		}
	}
}

// ---- Gemini CLI / Qwen Code ------------------------------------------------

func geminiProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	seenTools := map[string]bool{}
	return func(m map[string]any) {
		ts := parseMS(m["timestamp"])
		mtype := m["type"]
		if mtype == "user" {
			content := m["content"]
			txt := ""
			if st, ok := content.(string); ok {
				txt = st
			} else {
				txt = textOf(content)
			}
			c := content
			if !pyTruthy(c) {
				c = ""
			}
			rawJSON := ""
			if b, err := marshalNoEscape(c); err == nil {
				rawJSON = string(b)
			}
			if !strings.Contains(rawJSON, "functionResponse") {
				tr.prompted(txt, ts)
			}
			return
		}
		if mtype == "gemini" || mtype == "model" || mtype == "assistant" {
			if pyTruthy(m["model"]) {
				s["model"] = valStr(m["model"])
			}
			content := m["content"]
			txt := ""
			if st, ok := content.(string); ok {
				txt = st
			} else {
				txt = textOf(content)
			}
			if strings.TrimSpace(txt) != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}
			calls, _ := m["toolCalls"].([]any)
			setPending(s, nil)
			s["phase"] = "thinking"
			for _, item := range calls {
				c := asMap(item)
				if c == nil {
					continue
				}
				st := strings.ToLower(valStr(c["status"]))
				cname := c["name"]
				if pyTruthy(cname) {
					s["stepName"] = valStr(cname)
					key := valStr(orVal(c["id"], cname))
					if !seenTools[key] {
						seenTools[key] = true
						tr.message("tool", valStr(cname), ts, valStr(cname), false)
					}
				}
				switch st {
				case "awaiting_approval":
					s["phase"] = "approval"
					s["step"] = toolLine(cname, c["args"])
				case "scheduled", "executing", "validating":
					pending := getPending(s)
					pending = append(pending, map[string]any{
						"id": c["id"], "name": cname, "line": toolLine(cname, c["args"]), "at": ts,
					})
					setPending(s, pending)
					s["step"] = toolLine(cname, c["args"])
				default:
					if pyTruthy(cname) {
						s["step"] = toolLine(cname, c["args"])
					}
				}
			}
			if getPhase(s) != "approval" {
				if len(getPending(s)) > 0 {
					s["phase"] = "tool"
				} else if len(calls) > 0 {
					s["phase"] = "thinking"
				} else {
					s["phase"] = "done"
				}
			}
			tr.touch(ts)
			return
		}
		if mtype == "error" {
			s["phase"] = "error"
			s["error"] = clipText(m["content"], 160)
			tr.touch(ts)
		} else if mtype == "info" && cancelRe.MatchString(valStr(m["content"])) {
			s["phase"] = "aborted"
			tr.touch(ts)
		}
	}
}

// ---- Pi / omp --------------------------------------------------------------

func piProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	return func(d map[string]any) {
		ts := parseMS(d["timestamp"])
		switch valStr(d["type"]) {
		case "session":
			if pyTruthy(d["id"]) {
				s["id"] = valStr(d["id"])
			}
			if pyTruthy(d["cwd"]) {
				setCwd(s, d["cwd"])
			}
			tr.touch(ts)
			return
		case "session_info":
			if pyTruthy(d["name"]) {
				s["title"] = clipText(d["name"], titleMax)
			}
		case "title_change":
			if pyTruthy(d["title"]) {
				s["title"] = clipText(d["title"], titleMax)
			}
		case "model_change":
			s["model"] = valStr(orVal(orVal(d["modelId"], d["model"]), s["model"]))
		}
		m := asMap(d["message"])
		if d["type"] != "message" || m == nil {
			return
		}
		switch valStr(m["role"]) {
		case "user":
			tr.prompted(textOf(m["content"]), ts)
		case "toolResult":
			tr.answered(m["toolCallId"], ts)
		case "assistant":
			if pyTruthy(m["model"]) {
				s["model"] = valStr(m["model"])
			}
			parts, _ := m["content"].([]any)
			txtParts := []string{}
			for _, item := range parts {
				if p := asMap(item); p != nil && p["type"] == "text" {
					txtParts = append(txtParts, valStr(p["text"]))
				}
			}
			txt := strings.TrimSpace(strings.Join(txtParts, "\n"))
			if txt != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}
			for _, item := range parts {
				if p := asMap(item); p != nil && p["type"] == "toolCall" {
					tr.called(p["id"], p["name"], p["arguments"], ts)
				}
			}
			switch valStr(m["stopReason"]) {
			case "stop", "length":
				s["phase"] = "done"
				setPending(s, nil)
			case "aborted":
				s["phase"] = "aborted"
				setPending(s, nil)
			case "error":
				s["phase"] = "error"
				s["error"] = clipText(m["errorMessage"], 160)
				setPending(s, nil)
			}
			tr.touch(ts)
		}
	}
}

// ---- GitHub Copilot CLI ----------------------------------------------------

func extractCopilotText(value any, depth int) string {
	if value == nil || depth > 4 {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	if list, ok := value.([]any); ok {
		parts := make([]string, len(list))
		for i, v := range list {
			parts[i] = extractCopilotText(v, depth+1)
		}
		return strings.Join(parts, "\n")
	}
	if m := asMap(value); m != nil {
		if txt, ok := m["text"].(string); ok {
			return txt
		}
		if c, ok := m["content"].(string); ok {
			return c
		}
		if list, ok := m["content"].([]any); ok {
			return extractCopilotText(list, depth+1)
		}
		if msg, ok := m["message"].(string); ok {
			return msg
		}
	}
	return ""
}

func copilotProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	return func(d map[string]any) {
		data := asMap(d["data"])
		if data == nil {
			data = d
		}
		ts := parseMS(d["timestamp"])
		if ts == 0 {
			ts = parseMS(data["startTime"])
		}
		if ts == 0 {
			ts = parseMS(data["timestamp"])
		}
		switch valStr(d["type"]) {
		case "session.start":
			ctx := asMap(data["context"])
			if pyTruthy(ctx["cwd"]) {
				setCwd(s, ctx["cwd"])
			} else if pyTruthy(ctx["gitRoot"]) {
				setCwd(s, ctx["gitRoot"])
			}
			if pyTruthy(data["selectedModel"]) {
				s["model"] = valStr(data["selectedModel"])
			}
			t := parseMS(data["startTime"])
			if t == 0 {
				t = ts
			}
			tr.touch(t)
		case "user.message":
			raw := data["content"]
			if raw == nil {
				raw = data["transformedContent"]
			}
			if raw == nil {
				raw = data["prompt"]
			}
			tr.prompted(extractCopilotText(raw, 0), ts)
		case "assistant.message":
			raw := data["content"]
			if raw == nil {
				raw = data["message"]
			}
			txt := extractCopilotText(raw, 0)
			if txt != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}
			if pyTruthy(data["model"]) {
				s["model"] = valStr(data["model"])
			}
			ph := getPhase(s)
			if ph != "tool" && ph != "approval" && ph != "ask" {
				s["phase"] = "thinking"
			}
			tr.touch(ts)
		case "tool.execution_start":
			name := orVal(orVal(data["toolName"], data["tool_name"]), "tool")
			callID := orVal(orVal(data["toolCallId"], data["callId"]), data["id"])
			tr.called(callID, name, map[string]any{}, ts)
		case "tool.execution_complete":
			callID := orVal(orVal(data["toolCallId"], data["callId"]), data["id"])
			tr.answered(callID, ts)
			if pyTruthy(data["model"]) {
				s["model"] = valStr(data["model"])
			}
		case "tool.execution_error":
			s["phase"] = "error"
			errVal := data["message"]
			if !pyTruthy(errVal) {
				errVal = "Tool error"
			}
			s["error"] = clipText(errVal, 160)
			tr.touch(ts)
		case "session.end":
			s["phase"] = "done"
			setPending(s, nil)
			tr.touch(ts)
		case "session.error":
			s["phase"] = "error"
			s["error"] = clipText(orVal(data["message"], data["error"]), 160)
			tr.touch(ts)
		}
	}
}

// ---- Kimi Code -------------------------------------------------------------

func kimiProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	rawID := mapStrVal(s, "id")
	if strings.Contains(rawID, "/") {
		s["subagent"] = true
		idx := strings.LastIndex(rawID, "/")
		s["parent"] = rawID[:idx]
	}
	approvals := map[string]string{}
	approvalOrder := []string{}

	setApproval := func(id, kind string) {
		if _, exists := approvals[id]; !exists {
			approvalOrder = append(approvalOrder, id)
		}
		approvals[id] = kind
	}
	deleteApproval := func(id string) {
		if _, exists := approvals[id]; exists {
			delete(approvals, id)
			for i, k := range approvalOrder {
				if k == id {
					approvalOrder = append(approvalOrder[:i], approvalOrder[i+1:]...)
					break
				}
			}
		}
	}
	clearApprovals := func() {
		approvals = map[string]string{}
		approvalOrder = nil
	}
	syncPhase := func() {
		if len(approvals) > 0 {
			s["phase"] = approvals[approvalOrder[0]]
			return
		}
		if len(getPending(s)) > 0 {
			s["phase"] = "tool"
		} else {
			s["phase"] = "thinking"
		}
	}
	ended := func(reason any, ts int64, err any) {
		tr.endStream()
		setPending(s, nil)
		clearApprovals()
		k := strings.ToLower(valStr(reason))
		switch k {
		case "cancelled", "canceled", "aborted", "interrupted", "max-tokens", "max_tokens":
			s["phase"] = "aborted"
		case "error", "failed", "failure":
			s["phase"] = "error"
			errMsg := err
			if !pyTruthy(errMsg) {
				errMsg = "Turn failed"
			}
			s["error"] = clipText(errMsg, 160)
		default:
			s["phase"] = "done"
		}
		tr.touch(ts)
	}

	return func(d map[string]any) {
		ts := parseMS(d["time"])
		e := asMap(d["event"])
		if e == nil {
			e = map[string]any{}
		}
		switch valStr(d["type"]) {
		case "profile.bind":
			if pyTruthy(d["modelAlias"]) {
				s["model"] = valStr(d["modelAlias"])
			}
			if envDisc := asMap(d["environmentDisclosure"]); envDisc != nil && pyTruthy(envDisc["cwd"]) {
				setCwd(s, envDisc["cwd"])
			}
		case "turn.prompt":
			tr.endStream()
			setPending(s, nil)
			clearApprovals()
			if !tr.prompted(textOf(d["input"]), ts) {
				s["phase"] = "thinking"
				s["reply"] = ""
				tr.touch(ts)
			}
		case "agent.turn.started":
			tr.endStream()
			setPending(s, nil)
			clearApprovals()
			s["reply"] = ""
			s["phase"] = "thinking"
			s["error"] = ""
			tr.touch(ts)
		case "llm.request":
			if model := orVal(d["modelAlias"], d["model"]); pyTruthy(model) {
				s["model"] = valStr(model)
			}
			if !isPhaseBusy(getPhase(s)) {
				s["phase"] = "thinking"
			}
		case "interaction.request":
			reqID := valStr(d["id"])
			kind := "approval"
			stepName := "Approval"
			if d["kind"] == "question" {
				kind = "ask"
				stepName = "Question"
			}
			setApproval(reqID, kind)
			s["stepName"] = stepName
			s["step"] = stepName
			s["phase"] = kind
			tr.touch(ts)
		case "interaction.resolved":
			deleteApproval(valStr(d["id"]))
			syncPhase()
			tr.touch(ts)
		case "turn.cancel", "prompt.aborted":
			ended("cancelled", ts, nil)
		case "turn.ended", "agent.turn.ended":
			errVal := d["error"]
			if errObj := asMap(errVal); errObj != nil {
				errVal = errObj["message"]
			}
			reason := d["reason"]
			if d["type"] == "agent.turn.ended" {
				reason = d["outcome"]
			}
			ended(reason, ts, errVal)
		case "forked":
			tr.endStream()
			setPending(s, nil)
			clearApprovals()
			s["reply"] = ""
			s["query"] = ""
			s["phase"] = "thinking"
			tr.touch(ts)
		case "context.append_loop_event":
			switch valStr(e["type"]) {
			case "step.begin":
				s["reply"] = ""
				tr.endStream()
				syncPhase()
				tr.touch(ts)
			case "tool.call":
				tr.called(e["toolCallId"], e["name"], orVal(e["arguments"], e["args"]), ts)
				if len(approvals) > 0 {
					syncPhase()
				}
			case "tool.result":
				tr.answered(e["toolCallId"], ts)
				if len(approvals) > 0 {
					syncPhase()
				}
			case "content.part":
				part := asMap(e["part"])
				if part["type"] == "text" && pyTruthy(part["text"]) {
					tr.message("assistant", part["text"], ts, "", true)
					if tr.stream != nil {
						s["reply"] = clipText(tr.stream.text, textMax)
					}
					if !isPhaseBusy(getPhase(s)) {
						s["phase"] = "thinking"
					}
					tr.touch(ts)
				} else if part["type"] == "think" {
					if !isPhaseBusy(getPhase(s)) {
						s["phase"] = "thinking"
					}
				}
			}
		case "usage.record":
			dataObj := asMap(d["data"])
			u := orVal(orVal(d["usage"], dataObj["usage"]), e["usage"])
			if um := asMap(u); um != nil {
				num := func(k string) float64 {
					if isFiniteNum(um[k]) {
						return numFloat(um[k])
					}
					return 0
				}
				added := num("inputTokens") + num("outputTokens")
				if added == 0 {
					added = num("input_tokens") + num("output_tokens")
				}
				tr.addTokens(ts, added)
			}
		}
	}
}

// ---- Grok Build ------------------------------------------------------------

func grokProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	previous := ""
	userBuf := ""
	var userTurn any
	userPrompted := false
	var replyStream any
	replyBuf := ""

	completeTool := func(callID, title any) {
		target := valStr(callID)
		pending := getPending(s)
		for i, p := range pending {
			if mapStrVal(p, "id") == target {
				if pyTruthy(title) {
					p["name"] = valStr(title)
					p["line"] = valStr(title)
				}
				pending = append(pending[:i], pending[i+1:]...)
				break
			}
		}
		setPending(s, pending)
		if len(pending) == 0 && getPhase(s) == "tool" {
			s["phase"] = "thinking"
		}
	}

	return func(d map[string]any) {
		p := asMap(d["params"])
		if p == nil {
			p = map[string]any{}
		}
		e := asMap(p["update"])
		if e == nil {
			e = map[string]any{}
		}
		utype, _ := e["sessionUpdate"].(string)
		ts := parseMS(d["timestamp"])
		tm := asMap(p["_meta"])
		if tm == nil {
			tm = map[string]any{}
		}
		turnStart := tm["turnStartMs"]
		start := ts
		if isFiniteNum(turnStart) {
			start = int64(numFloat(turnStart))
		}

		switch utype {
		case "user_message_chunk":
			if previous != utype || (isFiniteNum(turnStart) && !pyEqual(turnStart, userTurn)) {
				tr.endStream()
				replyStream = nil
				replyBuf = ""
				userBuf = ""
				userPrompted = false
				userTurn = start
			}
			content := asMap(e["content"])
			userBuf = appendChunk(userBuf, content["text"], messageTextMax)
			if !userPrompted {
				userPrompted = tr.prompted(userBuf, start)
			}
			if userPrompted {
				s["query"] = clipText(userBuf, queryMax)
				if mapIntVal(s, "turns") == 1 {
					s["title"] = clipText(userBuf, titleMax)
				}
				msgs := getMessages(s)
				if len(msgs) > 0 && msgs[len(msgs)-1]["role"] == "user" {
					msgs[len(msgs)-1]["text"] = clipText(userBuf, messageTextMax)
				}
			}
			emeta := asMap(e["_meta"])
			modelID := orVal(emeta["modelId"], tm["modelId"])
			if pyTruthy(modelID) {
				s["model"] = valStr(modelID)
			}
			if !isPhaseBusy(getPhase(s)) {
				s["phase"] = "thinking"
			}
			tr.touch(start)
		case "agent_thought_chunk":
			if !isPhaseBusy(getPhase(s)) {
				s["phase"] = "thinking"
			}
			tr.touch(ts)
		case "agent_message_chunk":
			streamStart := tm["streamStartMs"]
			if (streamStart != nil && !pyEqual(streamStart, replyStream)) || (streamStart == nil && previous != utype) {
				replyStream = streamStart
				replyBuf = ""
				tr.endStream()
			}
			content := asMap(e["content"])
			chunkText := ""
			if content != nil && content["text"] != nil {
				chunkText = valStr(content["text"])
			}
			replyBuf = appendChunk(replyBuf, chunkText, textMax)
			if replyBuf != "" {
				s["reply"] = clipText(replyBuf, textMax)
			}
			tr.message("assistant", chunkText, ts, "", true)
			if !isPhaseBusy(getPhase(s)) {
				s["phase"] = "thinking"
			}
			tr.touch(ts)
		case "tool_call", "tool_call_update":
			callID := orVal(e["toolCallId"], e["id"])
			emeta := asMap(e["_meta"])
			xaiTool := asMap(emeta["x.ai/tool"])
			up := asMap(tm["updateParams"])
			title := orVal(orVal(e["title"], xaiTool["name"]), up["title"])
			status := strings.ToLower(valStr(orVal(e["status"], up["status"])))
			if status == "completed" || status == "complete" || status == "failed" {
				completeTool(callID, title)
			} else if pyTruthy(callID) {
				target := valStr(callID)
				pending := getPending(s)
				existing := -1
				for i, x := range pending {
					if mapStrVal(x, "id") == target {
						existing = i
						break
					}
				}
				if existing >= 0 {
					if pyTruthy(title) {
						pending[existing]["name"] = valStr(title)
						pending[existing]["line"] = valStr(title)
						s["stepName"] = valStr(title)
						s["step"] = valStr(title)
					}
				} else {
					toolName := title
					if !pyTruthy(toolName) {
						toolName = "Tool"
					}
					tr.called(callID, toolName, map[string]any{}, ts)
				}
				if getPhase(s) != "approval" && getPhase(s) != "ask" {
					s["phase"] = "tool"
				}
			}
			tr.touch(ts)
		case "turn_completed":
			setPending(s, nil)
			reason := strings.ToLower(valStr(e["stop_reason"]))
			switch reason {
			case "rate_limit":
				s["phase"] = "error"
				s["error"] = "Rate limited"
			case "max_tokens", "refusal", "cancelled", "canceled", "interrupted", "aborted":
				s["phase"] = "aborted"
			case "error", "failed":
				s["phase"] = "error"
				s["error"] = "Turn failed"
			default:
				s["phase"] = "done"
			}
			tr.touch(ts)
		case "retry_state":
			if !isPhaseBusy(getPhase(s)) {
				s["phase"] = "thinking"
			}
		}
		if utype != "" {
			previous = utype
		}
	}
}

// ---- Antigravity -----------------------------------------------------------

func cleanAgyArgs(args any) map[string]any {
	m := asMap(args)
	if m == nil {
		return parseArgs(args)
	}
	cleaned := make(map[string]any, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok && len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			var parsed any
			if json.Unmarshal([]byte(s), &parsed) == nil {
				v = parsed
			} else {
				v = s[1 : len(s)-1]
			}
		}
		cleaned[k] = v
	}
	return cleaned
}

func antigravityProcessor(tr *sessionTracker) func(map[string]any) {
	s := tr.s
	return func(d map[string]any) {
		ts := parseMS(d["created_at"])
		dtype := valStr(d["type"])
		status := strings.ToUpper(valStr(d["status"]))

		switch dtype {
		case "USER_INPUT":
			raw := valStr(d["content"])
			text := raw
			if m := userReqRe.FindStringSubmatch(raw); m != nil {
				text = m[1]
			}
			tr.prompted(text, ts)
			return
		case "PLANNER_RESPONSE":
			if pyTruthy(d["model"]) {
				s["model"] = valStr(d["model"])
			}
			inTok := float64(0)
			if isFiniteNum(d["input_tokens"]) {
				inTok = numFloat(d["input_tokens"])
			}
			cacheTok := float64(0)
			if isFiniteNum(d["cache_read_tokens"]) {
				cacheTok = numFloat(d["cache_read_tokens"])
			}
			outTok := float64(0)
			if isFiniteNum(d["output_tokens"]) {
				outTok = numFloat(d["output_tokens"])
			}
			totalCtx := inTok + cacheTok + outTok
			if totalCtx > 0 {
				s["context"] = int64(totalCtx)
				s["contextWindow"] = int64(1000000)
			}
			tr.addTokens(ts, inTok+outTok)

			txt := strings.TrimSpace(valStr(d["content"]))
			if txt != "" {
				s["reply"] = clipText(txt, textMax)
				tr.message("assistant", txt, ts, "", false)
			}

			rawCalls, _ := d["tool_calls"].([]any)
			stepIdx := int64(0)
			if isFiniteNum(d["step_index"]) {
				stepIdx = int64(numFloat(d["step_index"]))
			}
			for idx, item := range rawCalls {
				tc := asMap(item)
				if tc == nil {
					continue
				}
				name := "tool"
				if pyTruthy(tc["name"]) {
					name = valStr(tc["name"])
				}
				args := cleanAgyArgs(tc["args"])
				if mapStrVal(s, "cwd") == "" {
					pArg := orVal(orVal(args["Path"], args["Cwd"]), args["path"])
					if pStr, ok := pArg.(string); ok && strings.HasPrefix(pStr, "/") && !strings.Contains(pStr, "/.gemini/antigravity/") {
						parts := []string{}
						for _, x := range strings.Split(pStr, "/") {
							if x != "" {
								parts = append(parts, x)
							}
						}
						if len(parts) >= 3 {
							parentDir := pStr
							if strings.Contains(parts[len(parts)-1], ".") {
								parentDir = pStr[:strings.LastIndex(pStr, "/")]
							}
							s["cwd"] = parentDir
							s["project"] = baseName(parentDir)
						}
					}
				}
				if name == "update_focus" || name == "update_steps" {
					continue
				}
				normArgs := map[string]any{
					"command":     orVal(args["CommandLine"], args["command"]),
					"path":        orVal(args["Path"], args["path"]),
					"query":       orVal(args["query"], args["Prompt"]),
					"description": orVal(args["toolSummary"], args["Description"]),
				}
				tr.called(valStr(stepIdx)+":"+valStr(idx), name, normArgs, ts)
			}

			if status == "ERROR" {
				s["phase"] = "error"
				errMsg := txt
				if errMsg == "" {
					errMsg = "Planner error"
				}
				s["error"] = clipText(errMsg, 160)
				setPending(s, nil)
			} else if len(rawCalls) > 0 {
				if len(getPending(s)) == 0 {
					s["phase"] = "thinking"
				}
			} else if status == "DONE" {
				s["phase"] = "done"
				setPending(s, nil)
			} else {
				s["phase"] = "thinking"
			}
			tr.touch(ts)
			return
		case "GENERIC":
			if status == "DONE" || status == "ERROR" {
				tr.answered(nil, ts)
			} else {
				tr.touch(ts)
			}
			return
		case "ERROR_MESSAGE":
			s["phase"] = "error"
			s["error"] = clipText(d["content"], 160)
			setPending(s, nil)
			tr.touch(ts)
		}
	}
}

func readWhole(kind, agent, sessionID string, subagent bool, meta, usage any, text string, nowMs int64) (map[string]any, error) {
	sid := sessionID
	items := strings.Split(text, "\n")
	if kind == "gemini" {
		var doc map[string]any
		if json.Unmarshal([]byte(text), &doc) == nil && doc != nil {
			if _, ok := doc["messages"].([]any); ok {
				if id := doc["sessionId"]; id != nil && valStr(id) != "" {
					sid = valStr(id)
				}
				b, _ := json.Marshal(doc)
				items = []string{string(b)}
			}
		}
		if items == nil {
			items = strings.Split(text, "\n")
		}
	}
	r, err := newSessionReader(kind, agent, sid, subagent, meta, usage, nowMs)
	if err != nil {
		return nil, err
	}
	return r.updateItems(items, meta, kind == "kimi", usage, kind == "grok", nowMs), nil
}
