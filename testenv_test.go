package main

import (
	"os"
	"path/filepath"
	"testing"
)

func setupTestEnv(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cfg := filepath.Join(root, "ihubcfg")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("IHUB_CONFIG_DIR", cfg)
	for _, k := range []string{
		"IHUB_SETTINGS_FILE", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "DSH_HOME", "PI_CODING_AGENT_DIR",
		"OMP_HOME", "KIMI_CODE_HOME", "GROK_HOME", "COPILOT_HOME", "ANTIGRAVITY_HOME", "CINDY_HOME", "HERMES_HOME",
	} {
		t.Setenv(k, "")
	}
	return root
}
