package config_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/config"
)

func TestLoadMergesDefaultsFileAndEnv(t *testing.T) {
	ctx := context.Background()
	cfgPath := filepath.Join(t.TempDir(), "aicp.json")
	raw := `{
  "gamesRoot": "Z:\\Games",
  "disabledModules": ["mod.one"]
}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	env := map[string]string{
		"AIC_GAME_DIR":          "/tmp/fallback",
		"AICP_GAME_DIR":         "/tmp/override",
		"AICP_DISABLED_MODULES": "mod.alpha, mod.beta",
	}

	cfg, warnings, err := config.Load(ctx, config.LoadOptions{
		ConfigPath: cfgPath,
		LookupEnv: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected zero warnings, got %v", warnings)
	}
	if cfg.GamesRoot != `Z:\Games` {
		t.Fatalf("expected GamesRoot from file, got %q", cfg.GamesRoot)
	}
	if cfg.GameDir != "/tmp/override" {
		t.Fatalf("expected AICP_GAME_DIR override, got %q", cfg.GameDir)
	}
	if len(cfg.DisabledModules) != 2 || cfg.DisabledModules[0] != "mod.alpha" || cfg.DisabledModules[1] != "mod.beta" {
		t.Fatalf("unexpected DisabledModules: %v", cfg.DisabledModules)
	}
}

func TestLoadExplicitMissingFileErrors(t *testing.T) {
	_, _, err := config.Load(context.Background(), config.LoadOptions{
		ConfigPath: filepath.Join(t.TempDir(), "missing.json"),
	})
	if err == nil {
		t.Fatalf("expected error for explicitly missing config file")
	}
}
