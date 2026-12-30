package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	kit "ihub-plugin-agent-office/kit"
)

//go:embed panel
var panelFS embed.FS

var globalScanner = newScanner()

var allowedAssets = map[string]bool{
	"style.css":       true,
	"ihub-bridge.js":  true,
	"agents.js":       true,
	"model.js":        true,
	"icons.js":        true,
	"scene.js":        true,
	"three.min.js":    true,
	"scene3d.js":      true,
	"app.js":          true,
	"icon.svg":        true,
}

var assetTypes = map[string]string{
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".woff2": "font/woff2",
	".html":  "text/html; charset=utf-8",
}

var agentNames = map[string]string{
	"antigravity": "Antigravity",
	"cindy":       "Cindy",
	"hermes":      "Hermes",
	"claude":      "Claude Code",
	"codex":       "Codex",
	"dsh":         "DSH",
	"gemini":      "Gemini CLI",
	"qwen":        "Qwen Code",
	"kimi":        "Kimi Code",
	"grok":        "Grok",
	"copilot":     "Copilot",
	"pi":          "Pi",
	"omp":         "omp",
	"qoder":       "Qoder",
	"qoder-cn":    "Qoder",
	"workbuddy":   "WorkBuddy",
	"codebuddy":   "CodeBuddy",
}

func agentLabel(id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return ""
	}
	if v, ok := agentNames[key]; ok {
		return v
	}
	r := []rune(key)
	if len(r) == 0 {
		return ""
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

func classifySessions(sessions []map[string]any, nowMs int64) (need, work, done int) {
	for _, s := range sessions {
		phase := mapStrVal(s, "phase")
		if phase == "" {
			phase = "done"
		}
		switch phase {
		case "approval", "ask", "error":
			need++
		case "thinking", "tool":
			updated := mapIntVal(s, "updated")
			if t := mapIntVal(s, "touched"); t > updated {
				updated = t
			}
			if updated != 0 && nowMs-updated > 20*60*1000 {
				done++
			} else {
				work++
			}
		default:
			done++
		}
	}
	return
}

func firstNonEmpty(vals ...any) string {
	for _, v := range vals {
		if pyTruthy(v) {
			return valStr(v)
		}
	}
	return ""
}

func getSnapshot(hours float64, private bool, maxSessions int) map[string]any {
	opts := loadOptions()
	textOpt, isBool := opts["text"].(bool)
	showText := !private && (!isBool || textOpt)
	days := math.Max(1.0/24.0, hours/24.0)
	return globalScanner.snapshot(showText, time.Now().UnixMilli(), days, maxSessions)
}

func buildCells(locale string) []kit.Cell {
	nowMs := time.Now().UnixMilli()
	snap := getSnapshot(24.0, false, 40)
	sessions, _ := snap["sessions"].([]map[string]any)
	need, work, done := classifySessions(sessions, nowMs)

	summary := tr(locale, "tile.empty", nil)
	if len(sessions) > 0 {
		summary = tr(locale, "tile.summary", map[string]any{"need": need, "work": work, "done": done})
	}

	detail := []kit.DetailItem{}
	for i, s := range sessions {
		if i >= 4 {
			break
		}
		phase := mapStrVal(s, "phase")
		if phase == "" {
			phase = "done"
		}
		title := firstNonEmpty(s["title"], s["project"], s["session"])
		detail = append(detail, kit.DetailItem{
			Text: tr(locale, "tile.detail.row", map[string]any{
				"agent": agentLabel(mapStrVal(s, "agent")), "phase": phase, "title": clipPlain(title, 48),
			}),
		})
	}

	heroItems := []map[string]any{}
	for i, s := range sessions {
		if i >= 3 {
			break
		}
		phase := mapStrVal(s, "phase")
		if phase == "" {
			phase = "done"
		}
		bucket := "done"
		if phase == "approval" || phase == "ask" || phase == "error" {
			bucket = "need"
		} else if phase == "thinking" || phase == "tool" {
			bucket = "work"
		}
		title := firstNonEmpty(s["title"], s["project"], s["session"])
		heroItems = append(heroItems, map[string]any{
			"agent":  agentLabel(mapStrVal(s, "agent")),
			"bucket": bucket,
			"title":  clipPlain(title, 42),
		})
	}

	return []kit.Cell{{
		ID:         "agent-office.live",
		Title:      tr(locale, "tile.title", nil),
		Status:     "ok",
		Summary:    clipPlain(summary, 80),
		Href:       "/?tool=agent-office",
		Zone:       "status",
		Order:      55,
		StaleAfter: 60,
		Source:     "agent-office:live",
		UpdatedAt:  time.Now().Unix(),
		Detail:     detail,
		Blocks: []kit.Block{
			{Label: tr(locale, "tile.block.need", nil), Value: strconv.Itoa(need)},
			{Label: tr(locale, "tile.block.work", nil), Value: strconv.Itoa(work)},
			{Label: tr(locale, "tile.block.done", nil), Value: strconv.Itoa(done)},
		},
		Embed: &kit.CellEmbed{
			HTML: heroHTML,
			Data: map[string]any{
				"need":  need,
				"work":  work,
				"done":  done,
				"items": heroItems,
				"labels": map[string]string{
					"need":  tr(locale, "hero.need", nil),
					"work":  tr(locale, "hero.work", nil),
					"done":  tr(locale, "hero.done", nil),
					"quiet": tr(locale, "hero.quiet", nil),
				},
			},
		},
	}}
}

func writeToolError(w http.ResponseWriter, locale, key string, vars map[string]any) {
	kit.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": tr(locale, key, vars)})
}

func decodeObjectBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return nil, false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return nil, false
	}
	return m, true
}

var safeSessionRe = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

var guiApps = map[string]string{
	"antigravity": "Antigravity",
	"cursor":      "Cursor",
	"zed":         "Zed",
	"trae":        "Trae",
	"kiro":        "Kiro",
	"windsurf":    "Windsurf",
}

var cliResumeArgs = map[string][]string{
	"claude":     {"claude", "--resume"},
	"codex":      {"codex", "resume"},
	"opencode":   {"opencode", "--session"},
	"gemini":     {"gemini", "--resume"},
	"qwen":       {"qwen", "--resume"},
	"pi":         {"pi", "--session"},
	"copilot":    {"copilot", "--resume"},
	"kimi":       {"kimi", "--session"},
	"grok":       {"grok", "--resume"},
	"omp":        {"omp", "--resume"},
	"dsh":        {"dsh", "--resume"},
	"hermes":     {"hermes", "--resume"},
	"qoder":      {"qoder", "--resume"},
	"qoder-cn":   {"qoder-cn", "--resume"},
	"workbuddy":  {"workbuddy", "--resume"},
	"codebuddy":  {"codebuddy", "--resume"},
}

// startDetached is overridable in tests so unit tests never launch real GUI apps or terminals.
var startDetached = func(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("empty command")
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func openURLOrApp(args []string, agent string) error {
	if err := startDetached(args); err != nil {
		return &openError{reason: err.Error()}
	}
	return nil
}

type openError struct{ reason string }

func (e *openError) Error() string { return e.reason }

func openInTerminal(command, agent string) error {
	if runtime.GOOS == "darwin" {
		escaped := strings.ReplaceAll(strings.ReplaceAll(command, `\`, `\\`), `"`, `\"`)
		script := "tell application \"Terminal\"\nactivate\ndo script \"" + escaped + "\"\nend tell"
		return openURLOrApp([]string{"osascript", "-e", script}, agent)
	}
	return errUnsupportedOpen
}

var errUnsupportedOpen = fmt.Errorf("open unsupported")

func hasMacApp(appName string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	if st, err := os.Stat(filepathJoinClean("/Applications", appName+".app")); err == nil && st.IsDir() {
		return true
	}
	home, _ := os.UserHomeDir()
	if st, err := os.Stat(filepathJoinClean(home, "Applications", appName+".app")); err == nil && st.IsDir() {
		return true
	}
	return false
}

func filepathJoinClean(elem ...string) string {
	return strings.TrimRight(strings.Join(elem, "/"), "/")
}

var shlexSafeRe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shlexQuote(s string) string {
	if s == "" {
		return "''"
	}
	if shlexSafeRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func handleOpen(w http.ResponseWriter, r *http.Request) {
	locale := kit.Locale(r)
	body, ok := decodeObjectBody(w, r)
	if !ok {
		writeToolError(w, locale, "err.open_bad_payload", nil)
		return
	}
	agent := strings.ToLower(strings.TrimSpace(mapStrVal(body, "agent")))
	session := strings.TrimSpace(mapStrVal(body, "session"))
	cwd := strings.TrimSpace(mapStrVal(body, "cwd"))
	if agent == "" {
		writeToolError(w, locale, "err.open_bad_payload", nil)
		return
	}
	validSession := ""
	if session != "" && safeSessionRe.MatchString(session) {
		validSession = session
	}
	validCWD := ""
	if cwd != "" {
		if st, err := os.Stat(cwd); err == nil && st.IsDir() {
			validCWD = cwd
		}
	}

	writeOpenErr := func(err error) {
		if err == errUnsupportedOpen || err == nil {
			writeToolError(w, locale, "err.open_unsupported", map[string]any{"agent": agent})
			return
		}
		writeToolError(w, locale, "err.open_failed", map[string]any{"agent": agent, "reason": err.Error()})
	}

	if agent == "cindy" {
		if validSession != "" {
			u := "cindy://session/" + validSession
			if runtime.GOOS == "darwin" {
				err := openURLOrApp([]string{"open", u}, agent)
				if err != nil {
					writeOpenErr(err)
					return
				}
			} else {
				err := openURLOrApp([]string{"xdg-open", u}, agent)
				if err != nil {
					writeOpenErr(err)
					return
				}
			}
			kit.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "method": "deeplink", "target": u})
			return
		}
		if hasMacApp("Cindy") {
			if err := openURLOrApp([]string{"open", "-a", "Cindy"}, agent); err != nil {
				writeOpenErr(err)
				return
			}
			kit.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "method": "app", "target": "Cindy"})
			return
		}
		writeToolError(w, locale, "err.open_unsupported", map[string]any{"agent": agent})
		return
	}

	if agent == "hermes" && hasMacApp("Hermes") {
		if err := openURLOrApp([]string{"open", "-a", "Hermes"}, agent); err != nil {
			writeOpenErr(err)
			return
		}
		kit.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "method": "app", "target": "Hermes"})
		return
	}

	if appName, ok := guiApps[agent]; ok && runtime.GOOS == "darwin" {
		cmd := []string{"open", "-a", appName}
		if validCWD != "" {
			cmd = append(cmd, validCWD)
		}
		if err := openURLOrApp(cmd, agent); err != nil {
			writeOpenErr(err)
			return
		}
		kit.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "method": "app", "target": appName})
		return
	}

	if baseCmd, ok := cliResumeArgs[agent]; ok {
		base := append([]string(nil), baseCmd...)
		sid := validSession
		if agent == "dsh" && strings.HasPrefix(sid, "session-") {
			sid = sid[len("session-"):]
		}
		parts := []string{base[0]}
		if sid != "" {
			parts = append(parts, base[1:]...)
			parts = append(parts, sid)
		}
		quoted := make([]string, len(parts))
		for i, p := range parts {
			quoted[i] = shlexQuote(p)
		}
		shellCmd := strings.Join(quoted, " ")
		if validCWD != "" {
			shellCmd = "cd " + shlexQuote(validCWD) + " && " + shellCmd
		}
		if err := openInTerminal(shellCmd, agent); err != nil {
			writeOpenErr(err)
			return
		}
		kit.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "method": "terminal", "target": shellCmd})
		return
	}

	writeToolError(w, locale, "err.open_unsupported", map[string]any{"agent": agent})
}

func servePanelFile(w http.ResponseWriter, r *http.Request, subDir, name string, allowlist map[string]bool) {
	locale := kit.Locale(r)
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") ||
		(allowlist != nil && !allowlist[name]) {
		kit.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": tr(locale, "err.not_found", map[string]any{"name": name})})
		return
	}
	full := path.Join("panel", subDir, name)
	raw, err := panelFS.ReadFile(full)
	if err != nil {
		kit.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": tr(locale, "err.not_found", map[string]any{"name": name})})
		return
	}
	ext := strings.ToLower(path.Ext(name))
	ctype := assetTypes[ext]
	if ctype == "" {
		switch ext {
		case ".json":
			ctype = "application/json"
		case ".gif":
			ctype = "image/gif"
		default:
			ctype = "application/octet-stream"
		}
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

var errParamHours = fmt.Errorf("err.bad_param_hours")
var errParamMaxSessions = fmt.Errorf("err.bad_param_max_sessions")
var errParamPrivate = fmt.Errorf("err.bad_param_private")

func parseQueryParams(r *http.Request, defMax int) (hours float64, private bool, maxSessions int, err error) {
	hours = 48.0
	maxSessions = defMax
	q := r.URL.Query()
	if raw := q.Get("hours"); raw != "" {
		v, perr := strconv.ParseFloat(raw, 64)
		if perr != nil || v < 1 || v > 720 || math.IsNaN(v) {
			return 0, false, 0, errParamHours
		}
		hours = v
	}
	if raw := q.Get("private"); raw != "" {
		v := strings.ToLower(strings.TrimSpace(raw))
		switch v {
		case "1", "true", "t", "yes", "y", "on":
			private = true
		case "0", "false", "f", "no", "n", "off":
			private = false
		default:
			return 0, false, 0, errParamPrivate
		}
	}
	if raw := q.Get("max_sessions"); raw != "" {
		v, perr := strconv.Atoi(raw)
		if perr != nil || v < 1 || v > 200 {
			return 0, false, 0, errParamMaxSessions
		}
		maxSessions = v
	}
	return
}

func NewHandler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		kit.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"settings": map[string]any{"ui_language": kit.Locale(r)},
		})
	})

	mux.HandleFunc("GET /tile/cells", func(w http.ResponseWriter, r *http.Request) {
		kit.WriteJSON(w, http.StatusOK, map[string]any{"cells": buildCells(kit.Locale(r))})
	})

	mux.HandleFunc("GET /api/agent-office/snapshot", func(w http.ResponseWriter, r *http.Request) {
		hours, private, maxSessions, err := parseQueryParams(r, 40)
		if err != nil {
			kit.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": tr(kit.Locale(r), err.Error(), nil)})
			return
		}
		snap := getSnapshot(hours, private, maxSessions)
		snap["theme"] = hostTheme()
		kit.WriteJSON(w, http.StatusOK, snap)
	})

	mux.HandleFunc("GET /api/agent-office/options", func(w http.ResponseWriter, r *http.Request) {
		kit.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"options": loadOptions(),
			"theme":   hostTheme(),
			"path":    configPath(),
		})
	})

	mux.HandleFunc("POST /api/agent-office/options", func(w http.ResponseWriter, r *http.Request) {
		locale := kit.Locale(r)
		body, ok := decodeObjectBody(w, r)
		if !ok {
			writeToolError(w, locale, "err.bad_options", nil)
			return
		}
		kit.WriteJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"options": saveOptions(body),
			"path":    configPath(),
		})
	})

	mux.HandleFunc("POST /api/agent-office/open", handleOpen)

	mux.HandleFunc("GET /api/agent-office/assets/{name}", func(w http.ResponseWriter, r *http.Request) {
		servePanelFile(w, r, "", r.PathValue("name"), allowedAssets)
	})

	mux.HandleFunc("GET /api/agent-office/icons/{name}", func(w http.ResponseWriter, r *http.Request) {
		servePanelFile(w, r, "icons", r.PathValue("name"), nil)
	})

	return mux
}

func runCLI(args []string) (bool, int) {
	if len(args) == 0 || (args[0] != "status" && args[0] != "snapshot") {
		return false, 0
	}
	cmdName := args[0]
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	hours := fs.Float64("hours", 48.0, "hours window")
	private := fs.Bool("private", false, "hide text")
	defaultMax := 40.0
	if cmdName == "snapshot" {
		defaultMax = 200
	}
	maxSessions := fs.Int("max-sessions", int(defaultMax), "max sessions")
	jsonOut := fs.Bool("json", false, "json output")
	if err := fs.Parse(args[1:]); err != nil {
		return true, 2
	}
	locale := kit.ConfiguredLocale()
	scanner := newScanner()
	opts := loadOptions()
	textOpt, isBool := opts["text"].(bool)
	showText := !*private && (!isBool || textOpt)
	days := math.Max(1.0/24.0, *hours/24.0)
	snap := scanner.snapshot(showText, time.Now().UnixMilli(), days, *maxSessions)
	sessions, _ := snap["sessions"].([]map[string]any)
	if cmdName == "snapshot" || *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(snap)
		return true, 0
	}
	if len(sessions) == 0 {
		fmt.Println(tr(locale, "cli.empty", map[string]any{"hours": strconv.FormatFloat(*hours, 'g', -1, 64)}))
		return true, 0
	}
	need, work, done := classifySessions(sessions, mapIntVal(snap, "written"))
	fmt.Println(tr(locale, "cli.header", map[string]any{
		"count": len(sessions), "need": need, "work": work, "done": done,
	}))
	for _, s := range sessions {
		phase := mapStrVal(s, "phase")
		if phase == "" {
			phase = "done"
		}
		project := mapStrVal(s, "project")
		if project == "" {
			project = "-"
		}
		title := firstNonEmpty(s["title"], s["project"], s["session"])
		fmt.Println(tr(locale, "cli.row", map[string]any{
			"phase":   fmt.Sprintf("%-8s", phase),
			"agent":   fmt.Sprintf("%-12s", agentLabel(mapStrVal(s, "agent"))),
			"project": fmt.Sprintf("%-18s", project),
			"title":   clipPlain(title, 56),
		}))
	}
	return true, 0
}

func main() {
	if handled, code := runCLI(os.Args[1:]); handled {
		if code != 0 {
			os.Exit(code)
		}
		return
	}
	if err := kit.Run("agent-office", NewHandler()); err != nil {
		log.Fatal(err)
	}
}
