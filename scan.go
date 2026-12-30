package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const (
	readChunk  = 64 * 1024
	guardBytes = 64
	zstdMax    = 8 * 1024 * 1024
	zstdEvery  = int64(4000)
	metaMax    = 256 * 1024
	usageMax   = 32 * 1024 * 1024
	goneAfter  = int64(10_000)
)

var (
	codexUUIDRe = regexp.MustCompile(`(?i)-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:_[^.]*)?\.jsonl$`)
	piPrefixRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T[^_]+_`)
	pidJSONRe   = regexp.MustCompile(`^\d+\.json$`)
	jsonlStemRe = regexp.MustCompile(`\.jsonl?$`)
	errExtTail  = errors.New("extended committed tail")
	errFileGrew = errors.New("session file changed while opening")
)

var midturnPhases = map[string]bool{"thinking": true, "tool": true, "approval": true, "ask": true}

func envTrim(key string) string { return strings.TrimSpace(os.Getenv(key)) }

func homeDir(parts ...string) string {
	base := envTrim("HOME")
	if base == "" {
		base, _ = os.UserHomeDir()
	}
	return filepath.Join(append([]string{base}, parts...)...)
}

func agentHome(envVar string, fallback ...string) string {
	if val := envTrim(envVar); val != "" {
		return expandHomePath(val)
	}
	return homeDir(fallback...)
}

type sourceSpec struct {
	Agent    string
	Kind     string
	Root     string
	Depth    int
	Match    func(name, path string) bool
	Subagent bool
	Profile  string
	Live     string
	Meta     func(path string) string
	Usage    func(path string) string
}

func isJSONLName(name, _ string) bool { return strings.HasSuffix(name, ".jsonl") }

func defaultSources() []sourceSpec {
	claude := agentHome("CLAUDE_CONFIG_DIR", ".claude")
	codex := agentHome("CODEX_HOME", ".codex")
	dsh := agentHome("DSH_HOME", ".dsh")
	pi := homeDir(".pi", "agent")
	if v := envTrim("PI_CODING_AGENT_DIR"); v != "" {
		pi = expandHomePath(v)
	}
	omp := agentHome("OMP_HOME", ".omp")
	kimi := agentHome("KIMI_CODE_HOME", ".kimi-code")
	grok := agentHome("GROK_HOME", ".grok")
	copilot := agentHome("COPILOT_HOME", ".copilot")
	qoder := homeDir(".qoder")
	qodercn := homeDir(".qoder-cn")
	workbuddy := homeDir(".workbuddy")
	codebuddy := homeDir(".codebuddy")
	antigravity := agentHome("ANTIGRAVITY_HOME", ".gemini", "antigravity")

	out := []sourceSpec{
		{Agent: "claude", Kind: "claude", Root: filepath.Join(claude, "projects"), Depth: 1, Match: isJSONLName, Live: filepath.Join(claude, "sessions")},
		{Agent: "claude", Kind: "claude", Root: filepath.Join(claude, "projects"), Depth: 3, Subagent: true,
			Match: func(n, p string) bool {
				return strings.HasSuffix(n, ".jsonl") && filepath.Base(filepath.Dir(p)) == "subagents"
			}},
		{Agent: "codex", Kind: "codex", Root: filepath.Join(codex, "sessions"), Depth: 3,
			Match: func(n, _ string) bool { return strings.HasPrefix(n, "rollout-") && strings.HasSuffix(n, ".jsonl") }},
		{Agent: "dsh", Kind: "dsh", Root: filepath.Join(dsh, "sessions"), Depth: 2,
			Match: func(n, _ string) bool { return n == "session.v4.jsonl.zstd" || n == "session.v4.jsonl" }},
		{Agent: "gemini", Kind: "gemini", Root: homeDir(".gemini", "tmp"), Depth: 2,
			Match: func(n, _ string) bool {
				return strings.HasPrefix(n, "session-") && (strings.HasSuffix(n, ".json") || strings.HasSuffix(n, ".jsonl"))
			}},
		{Agent: "qwen", Kind: "gemini", Root: homeDir(".qwen", "tmp"), Depth: 2,
			Match: func(n, _ string) bool {
				return strings.HasPrefix(n, "session-") && (strings.HasSuffix(n, ".json") || strings.HasSuffix(n, ".jsonl"))
			}},
		{Agent: "pi", Kind: "pi", Root: filepath.Join(pi, "sessions"), Depth: 1, Match: isJSONLName},
		{Agent: "omp", Kind: "pi", Root: filepath.Join(omp, "agent", "sessions"), Depth: 1, Match: isJSONLName},
	}

	if entries, err := os.ReadDir(filepath.Join(omp, "profiles")); err == nil {
		for _, entry := range entries {
			p := filepath.Join(filepath.Join(omp, "profiles"), entry.Name())
			st, err := os.Stat(p)
			if err != nil || !st.IsDir() {
				continue
			}
			profRoot := filepath.Join(p, "agent", "sessions")
			out = append(out, sourceSpec{
				Agent: "omp", Kind: "pi", Root: profRoot, Depth: 1, Match: isJSONLName, Profile: entry.Name(),
			})
		}
	}

	dir3 := func(p string) string { return filepath.Dir(filepath.Dir(filepath.Dir(p))) }
	out = append(out,
		sourceSpec{
			Agent: "kimi", Kind: "kimi", Root: filepath.Join(kimi, "sessions"), Depth: 4,
			Match: func(n, _ string) bool { return n == "wire.jsonl" },
			Meta:  func(p string) string { return filepath.Join(dir3(p), "state.json") },
		},
		sourceSpec{
			Agent: "grok", Kind: "grok", Root: filepath.Join(grok, "sessions"), Depth: 2,
			Match: func(n, _ string) bool { return n == "updates.jsonl" },
			Meta:  func(p string) string { return filepath.Join(filepath.Dir(p), "summary.json") },
			Usage: func(p string) string { return filepath.Join(filepath.Dir(p), "usage.json") },
		},
		sourceSpec{
			Agent: "copilot", Kind: "copilot", Root: filepath.Join(copilot, "session-state"), Depth: 1,
			Match: func(n, _ string) bool { return n == "events.jsonl" },
		},
		sourceSpec{
			Agent: "qoder", Kind: "claude", Root: filepath.Join(qoder, "projects"), Depth: 1, Match: isJSONLName,
			Live: filepath.Join(qoder, "sessions"),
		},
		sourceSpec{
			Agent: "qoder-cn", Kind: "claude", Root: filepath.Join(qodercn, "projects"), Depth: 1, Match: isJSONLName,
			Live: filepath.Join(qodercn, "sessions"),
		},
		sourceSpec{
			Agent: "workbuddy", Kind: "claude", Root: filepath.Join(workbuddy, "projects"), Depth: 1, Match: isJSONLName,
			Live: filepath.Join(workbuddy, "sessions"),
		},
		sourceSpec{
			Agent: "codebuddy", Kind: "claude", Root: filepath.Join(codebuddy, "projects"), Depth: 1, Match: isJSONLName,
			Live: filepath.Join(codebuddy, "sessions"),
		},
		sourceSpec{
			Agent: "antigravity", Kind: "antigravity", Root: filepath.Join(antigravity, "brain"), Depth: 3,
			Match: func(n, p string) bool { return n == "transcript.jsonl" && filepath.Base(filepath.Dir(p)) == "logs" },
		},
	)
	return out
}

type fileInfo struct {
	Path      string
	Size      int64
	Mtime     int64
	Ctime     int64
	Dev       int64
	Ino       int64
	Birthtime int64
	Src       *sourceSpec
}

func statFieldInt(v reflect.Value, name string) (int64, bool) {
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return 0, false
	}
	f := v.FieldByName(name)
	if !f.IsValid() {
		return 0, false
	}
	switch f.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return f.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(f.Uint()), true
	}
	return 0, false
}

func statTimes(st os.FileInfo) (dev, ino, ctime, birthtime int64) {
	ctime = st.ModTime().UnixMilli()
	sys := st.Sys()
	if sys == nil {
		return
	}
	v := reflect.ValueOf(sys)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if d, ok := statFieldInt(v, "Dev"); ok {
		dev = d
	}
	if in, ok := statFieldInt(v, "Ino"); ok {
		ino = in
	}
	for _, cname := range []string{"Ctimespec", "Ctim"} {
		if f := v.FieldByName(cname); f.IsValid() {
			if sec, ok := statFieldInt(f, "Sec"); ok {
				nsec, _ := statFieldInt(f, "Nsec")
				ctime = sec*1000 + nsec/1_000_000
			}
		}
	}
	if f := v.FieldByName("Birthtimespec"); f.IsValid() {
		if sec, ok := statFieldInt(f, "Sec"); ok {
			nsec, _ := statFieldInt(f, "Nsec")
			birthtime = sec*1000 + nsec/1_000_000
		}
	}
	return
}

func statInfo(path string, st os.FileInfo) fileInfo {
	dev, ino, ctime, birth := statTimes(st)
	return fileInfo{
		Path: path, Size: st.Size(), Mtime: st.ModTime().UnixMilli(), Ctime: ctime,
		Dev: dev, Ino: ino, Birthtime: birth,
	}
}

func walkFiles(root string, depth int, match func(string, string) bool, sinceMS int64, out *[]fileInfo) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if depth > 0 {
			if !entry.IsDir() {
				continue
			}
			walkFiles(path, depth-1, match, sinceMS, out)
		} else {
			st, err := os.Stat(path) // follows symlinks like entry.is_file(follow_symlinks=True)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			if !match(entry.Name(), path) {
				continue
			}
			if st.ModTime().UnixMilli() >= sinceMS {
				*out = append(*out, statInfo(path, st))
			}
		}
	}
}

type framingState struct {
	started  bool
	quoted   bool
	escape   bool
	depth    int
	complete bool
	invalid  bool
}

func framePart(state *framingState, text string) {
	for _, ch := range text {
		if state.invalid {
			return
		}
		if !state.started {
			if isSpaceRune(ch) {
				continue
			}
			state.started = true
			if ch != '{' {
				state.invalid = true
				return
			}
			state.depth = 1
		} else if state.complete {
			if !isSpaceRune(ch) {
				state.invalid = true
			}
		} else if state.quoted {
			if state.escape {
				state.escape = false
			} else if ch == '\\' {
				state.escape = true
			} else if ch == '"' {
				state.quoted = false
			}
		} else if ch == '"' {
			state.quoted = true
		} else if ch == '{' || ch == '[' {
			state.depth++
		} else if ch == '}' || ch == ']' {
			state.depth--
			if state.depth == 0 {
				state.complete = true
			}
		}
	}
}

type cursor struct {
	offset        int64
	leftover      []byte
	parts         []string
	framedParts   int
	frame         framingState
	committedTail bool
	prefix        []byte
	tail          []byte
}

func newCursor() *cursor { return &cursor{} }

func (c *cursor) decodeBlock(block []byte) string {
	data := append(c.leftover, block...)
	c.leftover = nil
	var sb strings.Builder
	for pos := 0; pos < len(data); {
		if !utf8.FullRune(data[pos:]) {
			c.leftover = append([]byte(nil), data[pos:]...)
			break
		}
		r, size := utf8.DecodeRune(data[pos:])
		sb.WriteRune(r)
		pos += size
	}
	return sb.String()
}

func appendWitnessMatches(f fileInfo, c *cursor) bool {
	fd, err := os.Open(f.Path)
	if err != nil {
		return false
	}
	defer fd.Close()
	st, err := fd.Stat()
	if err != nil {
		return false
	}
	si := statInfo(f.Path, st)
	if si.Dev != f.Dev || si.Ino != f.Ino || si.Size < c.offset {
		return false
	}
	if len(c.prefix) > 0 {
		got := make([]byte, len(c.prefix))
		n, err := fd.ReadAt(got, 0)
		if (err != nil && n != len(got)) || !bytes.Equal(got[:n], c.prefix) {
			return false
		}
	}
	if c.offset > int64(len(c.prefix)) && len(c.tail) > 0 {
		got := make([]byte, len(c.tail))
		n, err := fd.ReadAt(got, c.offset-int64(len(c.tail)))
		if (err != nil && n != len(got)) || !bytes.Equal(got[:n], c.tail) {
			return false
		}
	}
	return true
}

func readAppended(f fileInfo, c *cursor) ([]string, error) {
	fd, err := os.Open(f.Path)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	st, err := fd.Stat()
	if err != nil {
		return nil, err
	}
	si := statInfo(f.Path, st)
	if si.Dev != f.Dev || si.Ino != f.Ino || si.Size < c.offset {
		return nil, errFileGrew
	}

	lines := []string{}
	buf := make([]byte, readChunk)
	for c.offset < f.Size {
		toRead := int64(readChunk)
		if rem := f.Size - c.offset; rem < toRead {
			toRead = rem
		}
		n, _ := fd.ReadAt(buf[:toRead], c.offset)
		if n <= 0 {
			break
		}
		block := buf[:n]
		c.offset += int64(n)
		if len(c.prefix) < guardBytes {
			need := guardBytes - len(c.prefix)
			if need > len(block) {
				need = len(block)
			}
			c.prefix = append(c.prefix, block[:need]...)
		}
		if len(block) >= guardBytes {
			c.tail = append(c.tail[:0], block[len(block)-guardBytes:]...)
		} else {
			combined := append(append([]byte(nil), c.tail...), block...)
			if len(combined) > guardBytes {
				combined = combined[len(combined)-guardBytes:]
			}
			c.tail = combined
		}

		text := c.decodeBlock(block)
		start := 0
		for start < len(text) {
			rel := strings.IndexByte(text[start:], '\n')
			end := -1
			part := ""
			if rel >= 0 {
				end = start + rel
				part = text[start:end]
			} else {
				part = text[start:]
			}
			if c.committedTail {
				if strings.TrimSpace(part) != "" {
					return nil, errExtTail
				}
				if end >= 0 {
					c.committedTail = false
				}
			} else if end >= 0 {
				c.parts = append(c.parts, part)
				line := strings.Join(c.parts, "")
				c.parts = nil
				c.framedParts = 0
				c.frame = framingState{}
				lines = append(lines, line)
			} else if part != "" {
				c.parts = append(c.parts, part)
			}
			if end < 0 {
				break
			}
			start = end + 1
		}
	}

	for c.framedParts < len(c.parts) {
		framePart(&c.frame, c.parts[c.framedParts])
		c.framedParts++
	}
	fr := &c.frame
	if !c.committedTail && fr.complete && !fr.invalid && !fr.quoted {
		tailStr := strings.Join(c.parts, "")
		var rec map[string]any
		if err := json.Unmarshal([]byte(tailStr), &rec); err == nil && rec != nil {
			c.parts = nil
			c.framedParts = 0
			c.frame = framingState{}
			c.committedTail = true
			lines = append(lines, tailStr)
		} else {
			fr.invalid = true
		}
	}
	return lines, nil
}

func decompressZstd(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	zr, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return "", err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, 512<<20))
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(out), "\uFFFD"), nil
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

type pidEntry struct {
	mtime int64
	pid   int
	id    string
	here  bool
}

type procDirState struct {
	kept  bool
	files map[string]pidEntry
}

type processTracker struct {
	dirs map[string]*procDirState
}

func newProcessTracker() *processTracker { return &processTracker{dirs: map[string]*procDirState{}} }

// running returns (ids, valid). When valid is false, the caller treats liveness as unknown.
func (pt *processTracker) running(directory string) (map[string]bool, bool) {
	state := pt.dirs[directory]
	if state == nil {
		state = &procDirState{files: map[string]pidEntry{}}
		pt.dirs[directory] = state
	}
	names, err := os.ReadDir(directory)
	if err != nil {
		return nil, false
	}
	seen := map[string]bool{}
	platformName := runtime.GOOS
	if runtime.GOOS == "windows" {
		platformName = "win32"
	}
	for _, de := range names {
		name := de.Name()
		if !pidJSONRe.MatchString(name) {
			continue
		}
		seen[name] = true
		p := filepath.Join(directory, name)
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		mtime := st.ModTime().UnixMilli()
		entry, ok := state.files[name]
		if !ok || entry.mtime != mtime {
			raw, rerr := os.ReadFile(p)
			var data map[string]any
			if rerr != nil || json.Unmarshal(raw, &data) != nil || data == nil {
				delete(state.files, name)
				return nil, false
			}
			domain := valStr(data["pidDomain"])
			here := domain == "" || domain == platformName
			pid := 0
			if isFiniteNum(data["pid"]) {
				pid = int(numFloat(data["pid"]))
			} else if data["pid"] != nil {
				var n int
				_, _ = fmtSscanfInt(valStr(data["pid"]), &n)
				pid = n
			}
			entry = pidEntry{mtime: mtime, pid: pid, id: valStr(data["sessionId"]), here: here}
			state.files[name] = entry
		}
		if entry.id != "" && entry.pid > 0 {
			state.kept = true
		}
	}
	for name := range state.files {
		if !seen[name] {
			delete(state.files, name)
		}
	}
	if !state.kept {
		return nil, false
	}
	ids := map[string]bool{}
	for _, entry := range state.files {
		if entry.id != "" && (!entry.here || pidAlive(entry.pid)) {
			ids[entry.id] = true
		}
	}
	return ids, true
}

func fmtSscanfInt(s string, out *int) (int, error) {
	n := 0
	neg := false
	start := 0
	if strings.HasPrefix(s, "-") {
		neg = true
		start = 1
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			break
		}
		n = n*10 + int(s[i]-'0')
	}
	if neg {
		n = -n
	}
	*out = n
	return n, nil
}

func idOf(src *sourceSpec, path string) string {
	name := filepath.Base(path)
	switch src.Kind {
	case "dsh":
		return filepath.Base(filepath.Dir(path))
	case "codex":
		if m := codexUUIDRe.FindStringSubmatch(name); m != nil {
			return m[1]
		}
		return name
	case "grok", "copilot":
		return filepath.Base(filepath.Dir(path))
	case "kimi":
		child := filepath.Base(filepath.Dir(path))
		session := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
		if child == "main" {
			return session
		}
		return session + "/" + child
	case "antigravity":
		return filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	}
	stem := jsonlStemRe.ReplaceAllString(name, "")
	return piPrefixRe.ReplaceAllString(stem, "")
}

func parentOf(src *sourceSpec, path, sessionID string) string {
	if src.Kind == "claude" && src.Subagent {
		return filepath.Base(filepath.Dir(filepath.Dir(path)))
	}
	if strings.Contains(sessionID, "/") {
		return sessionID[:strings.LastIndex(sessionID, "/")]
	}
	return ""
}

func readMeta(src *sourceSpec, path, field string) any {
	var fn func(string) string
	if field == "usage" {
		fn = src.Usage
	} else {
		fn = src.Meta
	}
	if fn == nil {
		return nil
	}
	target := fn(path)
	st, err := os.Stat(target)
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	limit := int64(metaMax)
	if field == "usage" {
		limit = usageMax
	}
	if st.Size() > limit {
		return nil
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func sidecarsSig(src *sourceSpec, path string) string {
	parts := make([]string, 0, 2)
	for _, field := range []string{"meta", "usage"} {
		var fn func(string) string
		if field == "usage" {
			fn = src.Usage
		} else {
			fn = src.Meta
		}
		if fn == nil {
			parts = append(parts, "")
			continue
		}
		st, err := os.Stat(fn(path))
		if err != nil {
			parts = append(parts, "missing")
			continue
		}
		_, _, ctime, _ := statTimes(st)
		parts = append(parts, strings.TrimSpace(strings.Join([]string{
			intToStr(st.Size()), intToStr(st.ModTime().UnixMilli()), intToStr(ctime),
		}, ":")))
	}
	return strings.Join(parts, "|")
}

func intToStr(n int64) string {
	return strings.TrimSpace(string(intBytes(n)))
}

func intBytes(n int64) []byte {
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	u := uint64(n)
	if neg {
		u = uint64(-n)
	}
	for {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
		if u == 0 {
			break
		}
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return buf[i:]
}

func finishSession(s map[string]any, f fileInfo) map[string]any {
	src := f.Src
	if mapStrVal(s, "id") == "" {
		s["id"] = idOf(src, f.Path)
	}
	if src.Subagent {
		s["subagent"] = true
		if mapStrVal(s, "parent") == "" {
			s["parent"] = parentOf(src, f.Path, mapStrVal(s, "id"))
		}
	}
	if src.Kind == "kimi" && s["subagent"] == true && mapStrVal(s, "parent") == "" {
		s["parent"] = parentOf(src, f.Path, mapStrVal(s, "id"))
	}
	if src.Profile != "" {
		s["profile"] = src.Profile
	}
	if mapIntVal(s, "updated") == 0 {
		s["updated"] = f.Mtime
	}
	s["touched"] = f.Mtime
	s["key"] = mapStrVal(s, "agent") + "|" + mapStrVal(s, "id")
	s["path"] = f.Path
	return s
}

func fromFiles(s map[string]any, text bool) map[string]any {
	pendingSince := int64(0)
	if pending := getPending(s); len(pending) > 0 {
		pendingSince = mapIntVal(pending[0], "at")
	}
	project := mapStrVal(s, "project")
	title := project
	query, reply, errStr := "", "", ""
	if text {
		if t := mapStrVal(s, "title"); t != "" {
			title = t
		}
		query = mapStrVal(s, "query")
		reply = mapStrVal(s, "reply")
		errStr = mapStrVal(s, "error")
	}
	step := mapStrVal(s, "stepName")
	if text {
		step = mapStrVal(s, "step")
	}
	msgsOut := []map[string]any{}
	if text {
		msgs := getMessages(s)
		start := 0
		if len(msgs) > 8 {
			start = len(msgs) - 8
		}
		msgsOut = append(msgsOut, msgs[start:]...)
	}
	updated := mapIntVal(s, "updated")
	touched := mapIntVal(s, "touched")
	if touched > updated {
		updated = touched
	}
	phase := mapStrVal(s, "phase")
	if phase == "" {
		phase = "done"
	}
	return map[string]any{
		"key":           s["key"],
		"source":        "files",
		"agent":         s["agent"],
		"session":       s["id"],
		"cwd":           strOr(s["cwd"], ""),
		"project":       project,
		"title":         title,
		"query":         query,
		"model":         strOr(s["model"], ""),
		"started":       mapIntVal(s, "started"),
		"updated":       updated,
		"touched":       touched,
		"phase":         phase,
		"step":          step,
		"reply":         reply,
		"error":         errStr,
		"pendingSince":  pendingSince,
		"turns":         mapIntVal(s, "turns"),
		"subagent":      s["subagent"] == true,
		"parent":        strOr(s["parent"], ""),
		"profile":       strOr(s["profile"], ""),
		"messages":      msgsOut,
		"tokensToday":   mapIntVal(s, "tokensToday"),
		"turnsToday":    mapIntVal(s, "turnsToday"),
		"context":       mapIntVal(s, "context"),
		"contextWindow": mapIntVal(s, "contextWindow"),
	}
}

type fileCache struct {
	Size      int64
	Mtime     int64
	Ctime     int64
	Dev       int64
	Ino       int64
	Birthtime int64
	Metadata  string
	Session   map[string]any
	Reader    *sessionReader
	Cursor    *cursor
	DecodedAt int64
}

type codexTitleState struct {
	fileInfo
	HasCursor bool
	cursor    *cursor
	Titles    map[string]string
}

type Scanner struct {
	days          float64
	maxSessions   int
	zstdMaxBytes  int64
	zstdEveryMS   int64
	customSources []sourceSpec
	hasCustom     bool
	includeSQLite bool
	sqlite        *sqliteScanner
	files         map[string]*fileCache
	procs         *processTracker
	titleCache    *codexTitleState
	mu            sync.Mutex
}

func newScanner() *Scanner {
	return &Scanner{
		days:          2.0,
		maxSessions:   40,
		zstdMaxBytes:  zstdMax,
		zstdEveryMS:   zstdEvery,
		includeSQLite: true,
		sqlite:        newSqliteScanner(),
		files:         map[string]*fileCache{},
		procs:         newProcessTracker(),
	}
}

func (s *Scanner) readOne(f fileInfo, metadata string, was *fileCache, nowMs int64) (*fileCache, error) {
	src := f.Src
	sessionID := idOf(src, f.Path)
	sig := strings.Split(metadata, "|")
	var before []string
	if was != nil && was.Metadata != "" {
		before = strings.Split(was.Metadata, "|")
	}
	compressed := strings.HasSuffix(f.Path, ".zstd")
	document := src.Kind == "gemini" && strings.HasSuffix(f.Path, ".json")
	baseCache := func() *fileCache {
		return &fileCache{
			Size: f.Size, Mtime: f.Mtime, Ctime: f.Ctime, Dev: f.Dev, Ino: f.Ino, Birthtime: f.Birthtime,
			Metadata: metadata, DecodedAt: nowMs,
		}
	}
	if compressed || document {
		if compressed && f.Size > s.zstdMaxBytes {
			out := baseCache()
			if was != nil {
				out.Session = was.Session
			}
			return out, nil
		}
		var text string
		var err error
		if compressed {
			text, err = decompressZstd(f.Path)
		} else {
			var raw []byte
			raw, err = os.ReadFile(f.Path)
			text = strings.ToValidUTF8(string(raw), "\uFFFD")
		}
		if err != nil {
			return nil, err
		}
		sess, err := readWhole(src.Kind, src.Agent, sessionID, src.Subagent,
			readMeta(src, f.Path, "meta"), readMeta(src, f.Path, "usage"), text, nowMs)
		if err != nil {
			return nil, err
		}
		out := baseCache()
		out.Session = finishSession(sess, f)
		return out, nil
	}

	sameFile := was != nil && was.Dev == f.Dev && was.Ino == f.Ino && was.Birthtime == f.Birthtime
	rewritten := sameFile && f.Size == was.Size && (f.Mtime != was.Mtime || f.Ctime != was.Ctime)
	reusable := sameFile && was.Reader != nil && was.Cursor != nil && f.Size >= was.Cursor.offset && !rewritten &&
		(f.Size == was.Cursor.offset || appendWitnessMatches(f, was.Cursor))

	var reader *sessionReader
	var cur *cursor
	if reusable {
		reader = was.Reader
		cur = was.Cursor
	} else {
		var err error
		reader, err = newSessionReader(src.Kind, src.Agent, sessionID, src.Subagent, nil, nil, nowMs)
		if err != nil {
			return nil, err
		}
		cur = newCursor()
	}

	passMeta := !reusable || len(before) < 2 || sig[0] != before[0]
	passUsage := !reusable || len(before) < 2 || sig[1] != before[1]
	var metaVal, usageVal any
	if passMeta {
		metaVal = readMeta(src, f.Path, "meta")
	}
	if passUsage {
		usageVal = readMeta(src, f.Path, "usage")
	}

	lines, err := readAppended(f, cur)
	if errors.Is(err, errExtTail) {
		if !reusable {
			return nil, err
		}
		reader, err = newSessionReader(src.Kind, src.Agent, sessionID, src.Subagent, nil, nil, nowMs)
		if err != nil {
			return nil, err
		}
		cur = newCursor()
		lines, err = readAppended(f, cur)
		if err != nil {
			return nil, err
		}
		passMeta = true
		passUsage = true
		metaVal = readMeta(src, f.Path, "meta")
		usageVal = readMeta(src, f.Path, "usage")
	} else if err != nil {
		return nil, err
	}
	reader.updateItems(lines, metaVal, passMeta, usageVal, passUsage, nowMs)

	out := baseCache()
	out.Reader = reader
	out.Cursor = cur
	sessCopy := copyStringAnyMap(reader.session)
	out.Session = finishSession(sessCopy, f)
	return out, nil
}

func (s *Scanner) codexTitles(was *codexTitleState) *codexTitleState {
	codexDir := homeDir(".codex")
	if v := envTrim("CODEX_HOME"); v != "" {
		codexDir = expandHomePath(v)
	}
	path := filepath.Join(codexDir, "session_index.jsonl")
	st, err := os.Stat(path)
	if err != nil {
		return &codexTitleState{Titles: map[string]string{}}
	}
	f := statInfo(path, st)
	same := was != nil && was.Path == path && was.Dev == f.Dev && was.Ino == f.Ino && was.Birthtime == f.Birthtime
	if same && was.Size == f.Size && was.Mtime == f.Mtime && was.Ctime == f.Ctime {
		return was
	}
	reusable := same && was.HasCursor && f.Size > was.Size && f.Size >= was.cursor.offset && appendWitnessMatches(f, was.cursor)
	var state *codexTitleState
	if reusable {
		state = was
	} else {
		state = &codexTitleState{cursor: newCursor(), HasCursor: true, Titles: map[string]string{}}
	}
	consume := func() error {
		lines, err := readAppended(f, state.cursor)
		if err != nil {
			return err
		}
		parseJSONRecords(lines, func(d map[string]any) {
			if pyTruthy(d["id"]) && pyTruthy(d["thread_name"]) {
				state.Titles[valStr(d["id"])] = strings.TrimSpace(valStr(d["thread_name"]))
			}
		})
		return nil
	}
	if err := consume(); err != nil {
		if errors.Is(err, errExtTail) {
			if reusable {
				state = &codexTitleState{cursor: newCursor(), HasCursor: true, Titles: map[string]string{}}
				if err2 := consume(); err2 != nil {
					if was != nil {
						return was
					}
					return &codexTitleState{Titles: map[string]string{}}
				}
			} else {
				if was != nil {
					return was
				}
				return &codexTitleState{Titles: map[string]string{}}
			}
		} else {
			if was != nil {
				return was
			}
			return &codexTitleState{Titles: map[string]string{}}
		}
	}
	state.fileInfo = f
	state.HasCursor = true
	return state
}

func (s *Scanner) scan(nowMs int64, days float64, maxSessions int) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()

	windowDays := s.days
	if days >= 0 {
		windowDays = days
	}
	capN := s.maxSessions
	if maxSessions > 0 {
		capN = maxSessions
	}
	sinceMS := nowMs - int64(windowDays*86_400_000)
	srcs := defaultSources()
	if s.hasCustom {
		srcs = s.customSources
	}

	found := []fileInfo{}
	for i := range srcs {
		src := &srcs[i]
		if _, err := os.Stat(src.Root); err != nil {
			continue
		}
		start := len(found)
		walkFiles(src.Root, src.Depth, src.Match, sinceMS, &found)
		for j := start; j < len(found); j++ {
			found[j].Src = src
		}
	}

	sort.SliceStable(found, func(i, j int) bool {
		if found[i].Mtime != found[j].Mtime {
			return found[i].Mtime > found[j].Mtime
		}
		return found[i].Path < found[j].Path
	})
	keep := found
	if capN < len(keep) {
		keep = keep[:maxInt(capN, 0)]
	}
	livePaths := map[string]bool{}
	for _, f := range keep {
		livePaths[f.Path] = true
	}
	for p := range s.files {
		if !livePaths[p] {
			delete(s.files, p)
		}
	}

	out := []map[string]any{}
	type pidRun struct {
		ids   map[string]bool
		valid bool
	}
	runningCache := map[string]pidRun{}
	var titles map[string]string

	for _, f := range keep {
		c := s.files[f.Path]
		metadata := sidecarsSig(f.Src, f.Path)
		changed := c == nil || c.Size != f.Size || c.Mtime != f.Mtime || c.Ctime != f.Ctime ||
			c.Dev != f.Dev || c.Ino != f.Ino || c.Birthtime != f.Birthtime || c.Metadata != metadata ||
			(c.Cursor != nil && c.Cursor.offset < f.Size)
		if changed {
			isZstd := strings.HasSuffix(f.Path, ".zstd")
			if isZstd && c != nil && c.Session != nil && nowMs-c.DecodedAt < s.zstdEveryMS {
				if f.Mtime > mapIntVal(c.Session, "touched") {
					c.Session["touched"] = f.Mtime
				}
			} else {
				nc, err := s.readOne(f, metadata, c, nowMs)
				if err != nil {
					if c == nil || c.Session == nil {
						continue
					}
				} else {
					c = nc
					s.files[f.Path] = c
				}
			}
		}
		if c == nil || c.Session == nil {
			continue
		}
		var sess map[string]any
		if c.Reader != nil {
			c.Reader.finalizeUsage(nowMs)
			sess = finishSession(copyStringAnyMap(c.Reader.session), f)
		} else {
			sess = copyStringAnyMap(c.Session)
		}
		c.Session = sess

		if mapStrVal(sess, "agent") == "codex" {
			if titles == nil {
				s.titleCache = s.codexTitles(s.titleCache)
				titles = s.titleCache.Titles
			}
			if title := titles[mapStrVal(sess, "id")]; title != "" {
				r := []rune(title)
				if len(r) > 48 {
					title = string(r[:47]) + "…"
				}
				sess["title"] = title
			}
		}

		liveDir := f.Src.Live
		if liveDir != "" && midturnPhases[mapStrVal(sess, "phase")] && nowMs-f.Mtime >= goneAfter {
			pr, ok := runningCache[liveDir]
			if !ok {
				ids, valid := s.procs.running(liveDir)
				pr = pidRun{ids: ids, valid: valid}
				runningCache[liveDir] = pr
			}
			if pr.valid && !pr.ids[mapStrVal(sess, "id")] {
				ab := copyStringAnyMap(sess)
				ab["phase"] = "aborted"
				setPending(ab, nil)
				ab["gone"] = true
				out = append(out, ab)
				continue
			}
		}
		out = append(out, sess)
	}

	if s.includeSQLite && s.sqlite != nil {
		sqlSessions := s.sqlite.scan(sinceMS, nowMs, capN)
		if len(sqlSessions) > 0 {
			out = append(out, sqlSessions...)
			sort.SliceStable(out, func(i, j int) bool {
				ti := mapIntVal(out[i], "touched")
				if u := mapIntVal(out[i], "updated"); u > ti {
					ti = u
				}
				tj := mapIntVal(out[j], "touched")
				if u := mapIntVal(out[j], "updated"); u > tj {
					tj = u
				}
				return ti > tj
			})
			if len(out) > capN {
				out = out[:maxInt(capN, 0)]
			}
		}
	}
	return out
}

func (s *Scanner) snapshot(text bool, nowMs int64, days float64, maxSessions int) map[string]any {
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	sessions := []map[string]any{}
	seen := map[string]bool{}
	for _, raw := range s.scan(nowMs, days, maxSessions) {
		key := mapStrVal(raw, "key")
		if seen[key] {
			continue
		}
		seen[key] = true
		sessions = append(sessions, fromFiles(raw, text))
	}
	return map[string]any{
		"v":        2,
		"written":  nowMs,
		"text":     text,
		"sessions": sessions,
	}
}
