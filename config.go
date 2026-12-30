package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	kit "ihub-plugin-agent-office/kit"
)

const configName = "agent-office.json"

var defaultOptions = map[string]any{
	"mode":             "office",
	"dim":              "3d",
	"scene":            "office",
	"quality":          "medium",
	"demo":             false,
	"showDone":         true,
	"hideAfter":        "6h",
	"text":             true,
	"remote":           false,
	"agents":           []string{},
	"showSub":          true,
	"showIdle":         true,
	"side":             false,
	"sideV":            2,
	"lang":             "auto",
	"cleared":          map[string]any{},
	"approvalAfterSec": 90,
}

func configPath() string {
	if explicit := strings.TrimSpace(os.Getenv("IHUB_SETTINGS_FILE")); explicit != "" {
		return expandHomePath(explicit)
	}
	return pluginDataPath(configName)
}

func expandHomePath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func copyOptions(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func loadOptions() map[string]any {
	merged := copyOptions(defaultOptions)
	raw, err := os.ReadFile(configPath())
	if err != nil {
		return merged
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		merged["text"] = false
		return merged
	}
	for k := range defaultOptions {
		if v, ok := doc[k]; ok {
			merged[k] = v
		}
	}
	return merged
}

func inSet(v any, allowed ...string) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, a := range allowed {
		if s == a {
			return true
		}
	}
	return false
}

func isJSONNumber(v any) bool {
	switch n := v.(type) {
	case float64:
		return true
	case int:
		return true
	case int64:
		return true
	default:
		_ = n
		return false
	}
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func saveOptions(patch map[string]any) map[string]any {
	current := loadOptions()
	for key, value := range patch {
		switch key {
		case "demo", "showDone", "text", "remote", "showSub", "showIdle", "side":
			if b, ok := value.(bool); ok {
				current[key] = b
			}
		case "mode":
			if inSet(value, "office", "list") {
				current[key] = value
			}
		case "dim":
			if inSet(value, "2d", "iso", "3d") {
				current[key] = value
			}
		case "scene":
			if inSet(value, "office", "station", "cafe", "castle", "pirate", "graveyard") {
				current[key] = value
			}
		case "quality":
			if inSet(value, "low", "medium", "high") {
				current[key] = value
			}
		case "hideAfter":
			if inSet(value, "1h", "6h", "24h", "never") {
				current[key] = value
			}
		case "agents":
			if list, ok := value.([]any); ok {
				out := []string{}
				for _, item := range list {
					if s, ok := item.(string); ok {
						out = append(out, s)
					}
				}
				current[key] = out
			}
		case "cleared":
			if m, ok := value.(map[string]any); ok {
				out := map[string]any{}
				for k, v := range m {
					if isJSONNumber(v) {
						out[k] = v
					}
				}
				current[key] = out
			}
		case "lang":
			if s, ok := value.(string); ok {
				current[key] = s
			}
		case "sideV", "approvalAfterSec":
			if isJSONNumber(value) {
				current[key] = toInt(value)
			}
		}
	}
	raw, err := json.MarshalIndent(current, "", "  ")
	if err == nil {
		_ = kit.WriteFileAtomic(configPath(), append(raw, '\n'), 0o644)
	}
	return current
}

var themeLineRe = regexp.MustCompile(`(?i)^\s*theme\s*:\s*["']?(dark|light)["']?\s*(?:#.*)?$`)

func hostTheme() string {
	raw, err := os.ReadFile(filepath.Join(kit.ConfigRoot(), "ihub.yaml"))
	if err != nil {
		return "dark"
	}
	for _, line := range strings.Split(string(raw), "\n") {
		m := themeLineRe.FindStringSubmatch(line)
		if m != nil {
			return strings.ToLower(m[1])
		}
	}
	return "dark"
}

func pluginDataPath(fileName string) string {
	dir := strings.TrimSpace(os.Getenv("IHUB_DATA_DIR"))
	if dir == "" {
		dir = filepath.Join(kit.ConfigRoot(), "data", "agent-office")
	}
	target := filepath.Join(dir, fileName)
	if _, err := os.Stat(target); os.IsNotExist(err) {
		legacy := filepath.Join(kit.ConfigRoot(), fileName)
		if fi, lerr := os.Stat(legacy); lerr == nil && !fi.IsDir() {
			if os.MkdirAll(filepath.Dir(target), 0o755) == nil {
				_ = os.Rename(legacy, target)
			}
		}
	}
	return target
}
