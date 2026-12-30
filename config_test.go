package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOptionsDefaultsCorruptAndSave(t *testing.T) {
	_ = setupTestEnv(t)

	def := loadOptions()
	if def["mode"] != "office" || def["text"] != true || def["approvalAfterSec"] != 90 || def["scene"] != "office" {
		t.Fatalf("unexpected defaults: %#v", def)
	}
	if _, err := os.Stat(configPath()); !os.IsNotExist(err) {
		t.Fatalf("config file must not exist initially: %v", err)
	}

	// Corrupt JSON fails closed on text privacy.
	if err := os.MkdirAll(filepath.Dir(configPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath(), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadOptions(); got["text"] != false {
		t.Fatalf("corrupt config must force text=false, got %v", got["text"])
	}
	if err := os.WriteFile(configPath(), []byte(`[1,2,3]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadOptions(); got["text"] != false {
		t.Fatalf("non-object config must force text=false, got %v", got["text"])
	}

	saved := saveOptions(map[string]any{
		"mode":             "list",
		"dim":              "iso",
		"scene":            "castle",
		"quality":          "low",
		"hideAfter":        "never",
		"text":             false,
		"demo":             true,
		"sideV":            3.9,
		"approvalAfterSec": 45.7,
		"lang":             "zh-CN",
		"agents":           []any{"claude", 123, "codex"},
		"cleared":          map[string]any{"claude|1": 123.5, "bad": "no", "b": true},
		"unknownKey":       "ignored",
	})
	if saved["mode"] != "list" || saved["dim"] != "iso" || saved["scene"] != "castle" || saved["quality"] != "low" {
		t.Fatalf("enum saves failed: %#v", saved)
	}
	if saved["sideV"] != 3 || saved["approvalAfterSec"] != 45 || saved["text"] != false {
		t.Fatalf("numeric/bool validation failed: %#v", saved)
	}
	agents := saved["agents"].([]string)
	if len(agents) != 2 || agents[0] != "claude" || agents[1] != "codex" {
		t.Fatalf("agents filter failed: %#v", agents)
	}
	cleared := saved["cleared"].(map[string]any)
	if len(cleared) != 1 || cleared["claude|1"] != 123.5 {
		t.Fatalf("cleared filter failed: %#v", cleared)
	}
	if _, ok := saved["unknownKey"]; ok {
		t.Fatal("unknown key persisted")
	}

	// Invalid values rejected, file persists across reload.
	bad := saveOptions(map[string]any{"mode": "bogus", "text": "not-bool", "sideV": true, "dim": 7})
	if bad["mode"] != "list" || bad["text"] != false || toInt(bad["sideV"]) != 3 {
		t.Fatalf("invalid patch values must be ignored: %#v", bad)
	}
	reloaded := loadOptions()
	if reloaded["scene"] != "castle" || toInt(reloaded["approvalAfterSec"]) != 45 {
		t.Fatalf("reload mismatch: %#v", reloaded)
	}

	// IHUB_SETTINGS_FILE parent wins over IHUB_CONFIG_DIR.
	altDir := filepath.Join(t.TempDir(), "altcfg")
	t.Setenv("IHUB_SETTINGS_FILE", filepath.Join(altDir, "ihub.yaml"))
	if filepath.Dir(configPath()) != altDir {
		t.Fatalf("IHUB_SETTINGS_FILE parent ignored: %s", configPath())
	}
}

func TestHostTheme(t *testing.T) {
	_ = setupTestEnv(t)
	if hostTheme() != "dark" {
		t.Fatal("default theme should be dark")
	}
	wall := filepath.Join(os.Getenv("IHUB_CONFIG_DIR"), "ihub.yaml")
	if err := os.WriteFile(wall, []byte("wall:\n  other: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Regex matches ^\s*theme: so top-level or indented theme both match Python regex.
	if err := os.WriteFile(wall, []byte("theme: 'light' # active\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hostTheme() != "light" {
		t.Fatalf("expected light, got %s", hostTheme())
	}
	if err := os.WriteFile(wall, []byte("theme: blue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hostTheme() != "dark" {
		t.Fatalf("non dark/light should fall back to dark, got %s", hostTheme())
	}
}
