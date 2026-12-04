package config_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/config"
)

func TestRuntimeEnvDefaultsContainNoHardcodedHostPaths(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Runtime.DepsRoot != "deps" {
		t.Fatalf("expected default DepsRoot=deps, got %q", cfg.Runtime.DepsRoot)
	}
	if cfg.Runtime.Box64Dir != "" {
		t.Fatalf("expected unset default Box64Dir, got %q", cfg.Runtime.Box64Dir)
	}
	env, err := cfg.BuildRuntimeEnv(config.BuildEnvOptions{})
	if err != nil {
		t.Fatalf("BuildRuntimeEnv defaults failed: %v", err)
	}
	for _, kv := range env {
		lower := strings.ToLower(kv)
		for _, forbidden := range []string{"/data/", "/home/", "/storage/", `c:\`, `z:\`} {
			if strings.Contains(lower, forbidden) {
				t.Fatalf("default runtime env %q contains hardcoded host path fragment %q", kv, forbidden)
			}
		}
	}
}

func TestRuntimeEnvConfigMergeEnvOverridesAndTemplates(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "runtime.json")
	raw := `{
  "runtime": {
    "baseDir": "",
    "depsRoot": "deps",
    "box64Dir": "${DEPS_ROOT}/box64",
    "box64Dynarec": false,
    "winePrefix": "${DEPS_ROOT}/bionic_wine/prefix",
    "wineDllOverrides": "d3d11=n",
    "env": {
      "BOX64_LOG": "0",
      "DXVK_HUD": "compiler",
      "DXVK_STATE_CACHE_PATH": "${DXVK_DIR}/cache",
      "DXVK_LOG_PATH": "none"
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	envOverrides := map[string]string{
		"AICP_RUNTIME_BASE_DIR": tmpDir,
		"BOX64_DYNAREC":         "1",
		"WINEDLLOVERRIDES":      "d3d11,dxgi=n,b",
		"BOX64_LOG":             "1",
	}

	cfg, warnings, err := config.Load(ctx, config.LoadOptions{
		ConfigPath: cfgPath,
		LookupEnv: func(k string) (string, bool) {
			v, ok := envOverrides[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected zero warnings, got %v", warnings)
	}

	built, err := cfg.BuildRuntimeEnv(config.BuildEnvOptions{
		IncludeBaseEnv: []string{"PATH=/usr/bin", "DXVK_HUD=old"},
	})
	if err != nil {
		t.Fatalf("BuildRuntimeEnv failed: %v", err)
	}

	wantBox64 := filepath.Join(tmpDir, "deps", "box64")
	wantPrefix := filepath.Join(tmpDir, "deps", "bionic_wine", "prefix")
	wantDXVKCache := filepath.Join(tmpDir, "deps", "dxvk", "cache")

	expected := []string{
		"BOX64_DIR=" + wantBox64,
		"BOX64_DYNAREC=1",
		"BOX64_LOG=1",
		"DXVK_HUD=compiler",
		"DXVK_LOG_PATH=none",
		"DXVK_STATE_CACHE_PATH=" + wantDXVKCache,
		"PATH=/usr/bin",
		"WINEDLLOVERRIDES=d3d11,dxgi=n,b",
		"WINEPREFIX=" + wantPrefix,
	}
	for _, want := range expected {
		if !slices.Contains(built, want) {
			t.Fatalf("missing expected env %q in built env: %v", want, built)
		}
	}
	// Ensure stale IncludeBaseEnv value was cleanly replaced rather than duplicated.
	if slices.Contains(built, "DXVK_HUD=old") {
		t.Fatalf("expected DXVK_HUD=old to be deduplicated/replaced, got %v", built)
	}
}

func TestRuntimeEnvWineBaseResolutionAndTraversalDefense(t *testing.T) {
	bTrue := true
	rc := config.RuntimeEnvConfig{
		BaseDir:          `Z:\opt\aicl`,
		DepsRoot:         "deps",
		Box64Dir:         `${DEPS_ROOT}/box64`,
		Box64Dynarec:     &bTrue,
		WineDLLOverrides: "d3d11,dxgi=n,b",
	}
	env, err := rc.BuildEnv()
	if err != nil {
		t.Fatalf("BuildEnv with Wine BaseDir failed: %v", err)
	}
	if !slices.Contains(env, `BOX64_DIR=Z:\opt\aicl\deps\box64`) {
		t.Fatalf("unexpected Wine BOX64_DIR resolution: %v", env)
	}
	if !slices.Contains(env, "BOX64_DYNAREC=1") {
		t.Fatalf("expected BOX64_DYNAREC=1 in %v", env)
	}

	bad := config.RuntimeEnvConfig{
		BaseDir:  `/tmp/base`,
		DepsRoot: "deps",
		Box64Dir: `../outside-escape`,
	}
	if _, err := bad.BuildEnv(); err == nil {
		t.Fatalf("expected relative path traversal in Box64Dir to be rejected")
	}

	unknownVar := config.RuntimeEnvConfig{
		DepsRoot: "deps",
		Box64Dir: `${NO_SUCH_VAR}/box64`,
	}
	if _, err := unknownVar.BuildEnv(); err == nil {
		t.Fatalf("expected unknown template variable error")
	}
}

func TestRuntimeEnvReadinessAndMissingBox64Validation(t *testing.T) {
	base := t.TempDir()
	rc := config.RuntimeEnvConfig{
		BaseDir:  base,
		DepsRoot: "deps",
	}

	if _, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true}); !errors.Is(err, config.ErrMissingBox64Dir) {
		t.Fatalf("expected ErrMissingBox64Dir, got %v", err)
	}

	rc.Box64Dir = "${DEPS_ROOT}/box64"
	report, err := rc.ValidateReadiness(config.BuildEnvOptions{})
	if err != nil {
		t.Fatalf("ValidateReadiness unexpected error: %v", err)
	}
	if report.Ready || !slices.Contains(report.Missing, "BOX64_DIR") {
		t.Fatalf("expected report.Ready=false with BOX64_DIR missing, got %+v", report)
	}
	if _, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true}); !errors.Is(err, config.ErrBox64DirNotFound) {
		t.Fatalf("expected ErrBox64DirNotFound, got %v", err)
	}

	// Create BOX64_DIR directory and re-validate.
	box64Path := filepath.Join(base, "deps", "box64")
	if err := os.MkdirAll(box64Path, 0o755); err != nil {
		t.Fatalf("MkdirAll box64: %v", err)
	}
	report, err = rc.ValidateReadiness(config.BuildEnvOptions{})
	if err != nil {
		t.Fatalf("ValidateReadiness after creating box64 failed: %v", err)
	}
	if slices.Contains(report.Missing, "BOX64_DIR") {
		t.Fatalf("expected BOX64_DIR present in readiness report: %+v", report)
	}

	env, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true})
	if err != nil {
		t.Fatalf("expected ValidatePaths=true to succeed once BOX64_DIR exists, got %v", err)
	}
	if !slices.Contains(env, "BOX64_DIR="+box64Path) {
		t.Fatalf("expected resolved BOX64_DIR in %v", env)
	}
}
