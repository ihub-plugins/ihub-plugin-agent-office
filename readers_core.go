package main

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	textMax        = 280
	queryMax       = 200
	titleMax       = 48
	messagesMax    = 8
	messageTextMax = 500
)

var (
	wsRe          = regexp.MustCompile(`\s+`)
	askToolsRe    = regexp.MustCompile(`(?i)^(?:askuserquestion|ask_?user(?:_?question)?|request_?user_?input|ask_?followup_?question|ask_?human|ask_?question|exitplanmode|exit_plan_mode|user_?input|ask_user_question)$`)
	userReqRe     = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	execCmdRe     = regexp.MustCompile(`exec_command\(\{\s*cmd:\s*"((?:[^"\\]|\\.)*)"`)
	interruptedRe = regexp.MustCompile(`^\[Request interrupted`)
	caveatRe      = regexp.MustCompile(`^Caveat: The messages below`)
	cancelRe      = regexp.MustCompile(`(?i)cancel`)
)

func isSpaceRune(r rune) bool { return unicode.IsSpace(r) }

func collapseWS(s string) string {
	return wsRe.ReplaceAllString(s, " ")
}

func clipText(value any, limit int) string {
	text := strings.TrimSpace(collapseWS(valStr(value)))
	r := []rune(text)
	if len(r) > limit {
		prefix := string(r[:limit-1])
		prefix = strings.TrimRightFunc(prefix, unicode.IsSpace)
		return prefix + "…"
	}
	return text
}

func valStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return strconv.FormatFloat(x, 'g', -1, 64)
		}
		if math.Trunc(x) == x {
			return strconv.FormatFloat(x, 'f', 0, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case float32:
		return valStr(float64(x))
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return string(x)
	default:
		b, err := marshalNoEscape(x)
		if err == nil {
			return string(b)
		}
		return ""
	}
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n"), err
}

func isFiniteNum(v any) bool {
	switch x := v.(type) {
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		f := float64(x)
		return !math.IsNaN(f) && !math.IsInf(f, 0)
	case int, int64, int32:
		return true
	default:
		return false
	}
}

func numFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	default:
		return 0
	}
}

func mapGet(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func mapStrVal(m map[string]any, key string) string {
	v := mapGet(m, key)
	if v == nil {
		return ""
	}
	return valStr(v)
}

func mapIntVal(m map[string]any, key string) int64 {
	v := mapGet(m, key)
	if isFiniteNum(v) {
		return int64(numFloat(v))
	}
	return 0
}

func strOr(first, fallback any) string {
	if first == nil {
		return valStr(fallback)
	}
	if s, ok := first.(string); ok && s == "" {
		return valStr(fallback)
	}
	if b, ok := first.(bool); ok && !b {
		return valStr(fallback)
	}
	return valStr(first)
}

func parseArgs(args any) map[string]any {
	if m := asMap(args); m != nil {
		return m
	}
	if s, ok := args.(string); ok {
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) == nil && m != nil {
			return m
		}
		return map[string]any{"input": args}
	}
	return map[string]any{}
}

func toolLine(name any, args any) string {
	parsed := parseArgs(args)
	var cmd any
	if raw := parsed["command"]; raw != nil {
		if list, ok := raw.([]any); ok {
			parts := make([]string, 0, len(list))
			for _, x := range list {
				parts = append(parts, valStr(x))
			}
			cmd = strings.Join(parts, " ")
		} else {
			cmd = raw
		}
	} else {
		cmd = parsed["cmd"]
	}

	var what any
	for _, candidate := range []any{
		cmd,
		parsed["file_path"],
		parsed["path"],
		parsed["filePath"],
		parsed["pattern"],
		parsed["query"],
		parsed["url"],
		parsed["description"],
		parsed["title"],
		parsed["prompt"],
		parsed["code"],
		parsed["input"],
	} {
		if candidate != nil {
			what = candidate
			break
		}
	}
	if what == nil {
		what = ""
	}
	whatStr, ok := what.(string)
	if !ok {
		if b, err := marshalNoEscape(what); err == nil {
			whatStr = string(b)
		} else {
			whatStr = valStr(what)
		}
	}
	if match := execCmdRe.FindStringSubmatch(whatStr); match != nil {
		whatStr = strings.ReplaceAll(match[1], `\"`, `"`)
	}
	short := clipText(whatStr, 90)
	if short != "" {
		return valStr(name) + " · " + short
	}
	return valStr(name)
}

func parseJSONRecords(items []string, fn func(map[string]any)) {
	for _, raw := range items {
		line := strings.TrimLeftFunc(raw, unicode.IsSpace)
		if line == "" || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(line), &obj) == nil && obj != nil {
			fn(obj)
		}
	}
}

func parseMS(value any) int64 {
	if isFiniteNum(value) {
		num := numFloat(value)
		if num < 1e12 {
			return int64(num * 1000)
		}
		return int64(num)
	}
	if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
		raw := strings.TrimSpace(s)
		if strings.HasSuffix(raw, "Z") {
			raw = raw[:len(raw)-1] + "+00:00"
		}
		layoutsTZ := []string{
			time.RFC3339Nano,
			"2006-01-02T15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02T15:04Z07:00",
		}
		for _, layout := range layoutsTZ {
			if t, err := time.Parse(layout, raw); err == nil {
				return t.UnixMilli()
			}
		}
		layoutsLocal := []string{
			"2006-01-02T15:04:05.999999999",
			"2006-01-02 15:04:05.999999999",
			"2006-01-02T15:04",
			"2006-01-02 15:04",
			"2006-01-02",
		}
		for _, layout := range layoutsLocal {
			if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
				return t.UnixMilli()
			}
		}
	}
	return 0
}

func dayKey(tsMs int64) string {
	return time.UnixMilli(tsMs).In(time.Local).Format("2006-01-02")
}

func dayStartMS(nowMs int64) int64 {
	t := time.UnixMilli(nowMs).In(time.Local)
	start := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
	return start.UnixMilli()
}

func appendChunk(text string, chunk any, maxLen int) string {
	combined := text + valStr(chunk)
	combined = strings.TrimLeftFunc(collapseWS(combined), unicode.IsSpace)
	r := []rune(combined)
	if len(r) > maxLen+2 {
		return string(r[:maxLen+2])
	}
	return combined
}

func textOf(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	list, ok := content.([]any)
	if !ok {
		return ""
	}
	parts := []string{}
	for _, item := range list {
		if s, ok := item.(string); ok {
			if s != "" {
				parts = append(parts, s)
			}
		} else if m := asMap(item); m != nil {
			switch m["type"] {
			case "text", "input_text", "output_text":
				txt := m["text"]
				if txt != nil && valStr(txt) != "" {
					parts = append(parts, valStr(txt))
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

func realPrompt(text any) string {
	s := strings.TrimSpace(valStr(text))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<") || strings.HasPrefix(s, "# AGENTS.md") || strings.HasPrefix(s, "# Files mentioned by the user") {
		return ""
	}
	if interruptedRe.MatchString(s) || caveatRe.MatchString(s) {
		return ""
	}
	return s
}

func baseName(path string) string {
	s := strings.TrimRight(path, "/\\")
	idx := strings.LastIndexAny(s, "/\\")
	return s[idx+1:]
}

func freshSession(agent, sessionID string) map[string]any {
	return map[string]any{
		"agent":         agent,
		"id":            sessionID,
		"cwd":           "",
		"project":       "",
		"title":         "",
		"query":         "",
		"model":         "",
		"started":       int64(0),
		"updated":       int64(0),
		"phase":         "",
		"step":          "",
		"stepName":      "",
		"reply":         "",
		"pending":       []map[string]any{},
		"error":         "",
		"turns":         0,
		"messages":      []map[string]any{},
		"tokensToday":   int64(0),
		"turnsToday":    int64(0),
		"context":       int64(0),
		"contextWindow": int64(0),
		"subagent":      false,
		"parent":        "",
		"profile":       "",
	}
}

func getPending(s map[string]any) []map[string]any {
	p, _ := s["pending"].([]map[string]any)
	if p == nil {
		return []map[string]any{}
	}
	return p
}

func setPending(s map[string]any, p []map[string]any) {
	if p == nil {
		p = []map[string]any{}
	}
	s["pending"] = p
}

func getMessages(s map[string]any) []map[string]any {
	m, _ := s["messages"].([]map[string]any)
	if m == nil {
		return []map[string]any{}
	}
	return m
}

func setMessages(s map[string]any, m []map[string]any) {
	if m == nil {
		m = []map[string]any{}
	}
	s["messages"] = m
}

func setPhase(s map[string]any, phase string) { s["phase"] = phase }
func getPhase(s map[string]any) string        { return mapStrVal(s, "phase") }

type dayBucket struct {
	turns  int
	tokens float64
}

type streamState struct {
	role string
	text string
	msg  map[string]any
}

type sessionTracker struct {
	s      map[string]any
	days   map[string]*dayBucket
	stream *streamState
	named  bool
}

func newSessionTracker(s map[string]any) *sessionTracker {
	return &sessionTracker{s: s, days: map[string]*dayBucket{}}
}

func (t *sessionTracker) bucket(ts int64) *dayBucket {
	if ts == 0 {
		return nil
	}
	key := dayKey(ts)
	b := t.days[key]
	if b == nil {
		b = &dayBucket{}
		t.days[key] = b
	}
	return b
}

func (t *sessionTracker) countTurn(ts int64) {
	if b := t.bucket(ts); b != nil {
		b.turns++
	}
}

func (t *sessionTracker) adjustTokens(ts int64, amount float64) {
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount == 0 {
		return
	}
	if b := t.bucket(ts); b != nil {
		b.tokens += amount
	}
}

func (t *sessionTracker) addTokens(ts int64, amount float64) {
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return
	}
	if b := t.bucket(ts); b != nil {
		b.tokens += amount
	}
}

func (t *sessionTracker) finalizeUsage(target map[string]any, nowMs int64) {
	if b := t.days[dayKey(nowMs)]; b != nil {
		target["tokensToday"] = int64(math.RoundToEven(b.tokens))
		target["turnsToday"] = b.turns
	} else {
		target["tokensToday"] = int64(0)
		target["turnsToday"] = 0
	}
}

func (t *sessionTracker) endStream() { t.stream = nil }

func (t *sessionTracker) streamMsg(role, chunk string, ts int64) {
	if t.stream == nil && chunk == "" {
		return
	}
	if t.stream == nil || t.stream.role != role {
		msg := map[string]any{"role": role, "text": "", "at": ts}
		msgs := append(getMessages(t.s), msg)
		for len(msgs) > messagesMax {
			msgs = msgs[1:]
		}
		setMessages(t.s, msgs)
		t.stream = &streamState{role: role, text: "", msg: msg}
	}
	t.stream.text = appendChunk(t.stream.text, chunk, messageTextMax)
	t.stream.msg["text"] = clipText(t.stream.text, messageTextMax)
}

func (t *sessionTracker) message(role string, text any, ts int64, name string, stream bool) {
	if text == nil || valStr(text) == "" {
		return
	}
	if stream {
		t.streamMsg(role, valStr(text), ts)
		return
	}
	t.endStream()
	m := map[string]any{"role": role, "text": clipText(text, messageTextMax), "at": ts}
	if name != "" {
		m["name"] = name
	}
	msgs := append(getMessages(t.s), m)
	for len(msgs) > messagesMax {
		msgs = msgs[1:]
	}
	setMessages(t.s, msgs)
}

func (t *sessionTracker) touch(ts int64) {
	if ts == 0 {
		return
	}
	started := mapIntVal(t.s, "started")
	updated := mapIntVal(t.s, "updated")
	if started == 0 || ts < started {
		t.s["started"] = ts
	}
	if ts > updated {
		t.s["updated"] = ts
	}
}

func (t *sessionTracker) prompted(text any, ts int64) bool {
	q := realPrompt(text)
	if q == "" {
		return false
	}
	t.s["query"] = clipText(q, queryMax)
	if mapStrVal(t.s, "title") == "" {
		t.s["title"] = clipText(q, titleMax)
	}
	t.s["turns"] = int(mapIntVal(t.s, "turns")) + 1
	t.countTurn(ts)
	t.s["phase"] = "thinking"
	t.s["reply"] = ""
	t.s["error"] = ""
	setPending(t.s, nil)
	t.message("user", q, ts, "", false)
	t.touch(ts)
	return true
}

func (t *sessionTracker) called(callID, name, args any, ts int64) {
	nameStr := "tool"
	if name != nil && valStr(name) != "" {
		nameStr = valStr(name)
	}
	line := toolLine(nameStr, args)
	id := line
	if callID != nil && valStr(callID) != "" {
		id = valStr(callID)
	}
	pending := append(getPending(t.s), map[string]any{
		"id": id, "name": nameStr, "line": line, "at": ts,
	})
	setPending(t.s, pending)
	t.s["step"] = line
	t.s["stepName"] = nameStr
	if askToolsRe.MatchString(nameStr) {
		t.s["phase"] = "ask"
	} else {
		t.s["phase"] = "tool"
	}
	t.message("tool", nameStr, ts, nameStr, false)
	t.touch(ts)
}

func (t *sessionTracker) answered(callID any, ts int64) {
	pending := getPending(t.s)
	target := ""
	if callID != nil {
		target = valStr(callID)
	}
	idx := -1
	for i, p := range pending {
		if mapStrVal(p, "id") == target {
			idx = i
			break
		}
	}
	if idx >= 0 {
		pending = append(pending[:idx], pending[idx+1:]...)
	} else if (callID == nil || valStr(callID) == "") && len(pending) > 0 {
		pending = pending[1:]
	}
	setPending(t.s, pending)
	ph := getPhase(t.s)
	if len(pending) == 0 && (ph == "tool" || ph == "approval" || ph == "ask") {
		t.s["phase"] = "thinking"
	}
	t.touch(ts)
}

func setCwd(s map[string]any, cwd any) {
	if cwd == nil || valStr(cwd) == "" {
		return
	}
	c := valStr(cwd)
	s["cwd"] = c
	s["project"] = baseName(c)
}

func copyStringAnyMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

type sessionReader struct {
	kind       string
	base       map[string]any
	session    map[string]any
	tracker    *sessionTracker
	hasSidecar bool
	metadata   any
	usage      any
	hasUsage   bool
	consume    func(map[string]any)
	usageDays  map[string][2]float64
}

func newSessionReader(kind, agent, sessionID string, subagent bool, meta, usage any, nowMs int64) (*sessionReader, error) {
	agentName := agent
	if agentName == "" {
		agentName = kind
	}
	base := freshSession(agentName, sessionID)
	tr := newSessionTracker(base)
	r := &sessionReader{
		kind:       kind,
		base:       base,
		tracker:    tr,
		hasSidecar: kind == "kimi" || kind == "grok",
		metadata:   meta,
		usageDays:  map[string][2]float64{},
	}
	if r.hasSidecar {
		r.session = freshSession(agentName, sessionID)
	} else {
		r.session = base
	}
	switch kind {
	case "claude":
		r.consume = claudeProcessor(tr, subagent)
	case "codex":
		r.consume = codexProcessor(tr)
	case "dsh":
		r.consume = dshProcessor(tr)
	case "gemini":
		r.consume = geminiProcessor(tr)
	case "pi":
		r.consume = piProcessor(tr)
	case "copilot":
		r.consume = copilotProcessor(tr)
	case "kimi":
		r.consume = kimiProcessor(tr)
	case "grok":
		r.consume = grokProcessor(tr)
	case "antigravity":
		r.consume = antigravityProcessor(tr)
	default:
		return nil, errUnknownReader(kind)
	}
	if kind == "grok" && usage != nil {
		r.refreshUsage(usage)
	}
	r.publish(nowMs)
	return r, nil
}

func errUnknownReader(kind string) error {
	return &readerError{"unknown session reader: " + kind}
}

type readerError struct{ msg string }

func (e *readerError) Error() string { return e.msg }

func (r *sessionReader) refreshUsage(usage any) {
	m := asMap(usage)
	turns := []any{}
	if m != nil {
		if list, ok := m["turns"].([]any); ok {
			turns = list
		}
	}
	nextDays := map[string][2]float64{}
	for _, item := range turns {
		turn := asMap(item)
		if turn == nil {
			continue
		}
		ts := parseMS(turn["endedAt"])
		if ts == 0 {
			continue
		}
		pos := func(k string) float64 {
			v := turn[k]
			if isFiniteNum(v) && numFloat(v) > 0 {
				return numFloat(v)
			}
			return 0
		}
		key := dayKey(ts)
		prev, ok := nextDays[key]
		if !ok {
			prev = [2]float64{float64(ts), 0}
		}
		added := math.Max(0, pos("inputTokens")-pos("cachedReadTokens")) + pos("outputTokens")
		nextDays[key] = [2]float64{prev[0], prev[1] + added}
	}
	for _, pair := range r.usageDays {
		r.tracker.adjustTokens(int64(pair[0]), -pair[1])
	}
	for _, pair := range nextDays {
		r.tracker.addTokens(int64(pair[0]), pair[1])
	}
	r.usageDays = nextDays
}

func (r *sessionReader) finalizeUsage(nowMs int64) {
	r.tracker.finalizeUsage(r.session, nowMs)
}

func (r *sessionReader) publish(nowMs int64) map[string]any {
	if r.hasSidecar {
		for k, v := range r.base {
			r.session[k] = v
		}
		setPending(r.session, append([]map[string]any(nil), getPending(r.base)...))
		setMessages(r.session, append([]map[string]any(nil), getMessages(r.base)...))
		refreshMetadata(r.session, r.kind, r.metadata)
	}
	r.tracker.finalizeUsage(r.session, nowMs)
	return r.session
}

func (r *sessionReader) updateItems(items []string, meta any, hasMeta bool, usage any, hasUsage bool, nowMs int64) map[string]any {
	if hasMeta {
		r.metadata = meta
	}
	parseJSONRecords(items, func(d map[string]any) {
		if r.kind == "gemini" {
			if d["sessionId"] != nil && mapStrVal(r.base, "id") == "" {
				r.base["id"] = valStr(d["sessionId"])
			}
			if d["startTime"] != nil {
				r.tracker.touch(parseMS(d["startTime"]))
			}
			if msgs, ok := d["messages"].([]any); ok {
				for _, m := range msgs {
					if mm := asMap(m); mm != nil {
						r.consume(mm)
					}
				}
			} else if d["type"] != nil {
				r.consume(d)
			}
			return
		}
		r.consume(d)
	})
	if r.kind == "grok" && hasUsage {
		r.refreshUsage(usage)
	}
	return r.publish(nowMs)
}

func (r *sessionReader) updateText(text string, nowMs int64) map[string]any {
	return r.updateItems(strings.Split(text, "\n"), nil, false, nil, false, nowMs)
}

func refreshMetadata(s map[string]any, kind string, meta any) {
	m := asMap(meta)
	if m == nil {
		return
	}
	if kind == "kimi" {
		cwd := m["cwd"]
		if s1, ok := cwd.(string); !ok || s1 == "" {
			cwd = m["workDir"]
		}
		if mapStrVal(s, "cwd") == "" {
			if cs, ok := cwd.(string); ok && cs != "" {
				setCwd(s, cs)
			}
		}
		title := m["title"]
		if ts, ok := title.(string); !ok || ts == "" {
			title = m["customTitle"]
		}
		if ts, ok := title.(string); ok && ts != "" {
			s["title"] = clipText(ts, titleMax)
		}
		model := m["model"]
		if ms, ok := model.(string); !ok || ms == "" {
			model = m["modelAlias"]
		}
		if mapStrVal(s, "model") == "" {
			if ms, ok := model.(string); ok && ms != "" {
				s["model"] = ms
			}
		}
		ts := parseMS(m["createdAt"])
		if ts != 0 {
			started := mapIntVal(s, "started")
			if started == 0 || ts < started {
				s["started"] = ts
			}
			if ts > mapIntVal(s, "updated") {
				s["updated"] = ts
			}
		}
	} else if kind == "grok" {
		info := asMap(m["info"])
		if cwd, ok := info["cwd"].(string); ok && cwd != "" && mapStrVal(s, "cwd") == "" {
			setCwd(s, cwd)
		}
		title := m["generated_title"]
		if title == nil || valStr(title) == "" {
			title = m["session_summary"]
		}
		if title == nil || valStr(title) == "" {
			title = m["title"]
		}
		if ts, ok := title.(string); ok && ts != "" {
			s["title"] = clipText(ts, titleMax)
		}
		if mapStrVal(s, "model") == "" {
			if cm, ok := m["current_model_id"].(string); ok && cm != "" {
				s["model"] = cm
			}
		}
		ts := parseMS(m["created_at"])
		if ts != 0 {
			started := mapIntVal(s, "started")
			if started == 0 || ts < started {
				s["started"] = ts
			}
			if ts > mapIntVal(s, "updated") {
				s["updated"] = ts
			}
		}
		if sk, ok := m["session_kind"].(string); ok {
			isSub := strings.HasPrefix(sk, "subagent")
			s["subagent"] = isSub
			if isSub && m["parent_session_id"] != nil && valStr(m["parent_session_id"]) != "" {
				s["parent"] = valStr(m["parent_session_id"])
			} else {
				s["parent"] = ""
			}
		}
	}
}

func joinAssistantTexts(list []any) string {
	parts := []string{}
	for _, item := range list {
		if b := asMap(item); b != nil && b["type"] == "text" {
			parts = append(parts, valStr(b["text"]))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func isPhaseBusy(ph string) bool {
	return ph == "tool" || ph == "approval" || ph == "ask"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
