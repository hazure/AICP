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
	if cfg.Runtime.FEXRootFS != "" {
		t.Fatalf("expected unset default FEXRootFS, got %q", cfg.Runtime.FEXRootFS)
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
    "fexRootfs": "${DEPS_ROOT}/fex/wine-rootfs.sqsh",
    "fexX87ReducedPrecision": false,
    "winePrefix": "${DEPS_ROOT}/wine/prefix",
    "wineDllOverrides": "d3d11=n",
    "env": {
      "FEX_TSOENABLED": "0",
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
		"AICP_RUNTIME_BASE_DIR":   tmpDir,
		"FEX_X87REDUCEDPRECISION": "1",
		"WINEDLLOVERRIDES":        "d3d11,dxgi=n,b",
		"FEX_TSOENABLED":          "1",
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

	wantFEX := filepath.Join(tmpDir, "deps", "fex", "wine-rootfs.sqsh")
	wantPrefix := filepath.Join(tmpDir, "deps", "wine", "prefix")
	wantDXVKCache := filepath.Join(tmpDir, "deps", "dxvk", "cache")

	expected := []string{
		"DXVK_HUD=compiler",
		"DXVK_LOG_PATH=none",
		"DXVK_STATE_CACHE_PATH=" + wantDXVKCache,
		"FEX_ROOTFS=" + wantFEX,
		"FEX_TSOENABLED=1",
		"FEX_X87REDUCEDPRECISION=1",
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
		BaseDir:                `Z:\opt\aicl`,
		DepsRoot:               "deps",
		FEXRootFS:              `${DEPS_ROOT}/fex/wine-rootfs`,
		FEXX87ReducedPrecision: &bTrue,
		WineDLLOverrides:       "d3d11,dxgi=n,b",
	}
	env, err := rc.BuildEnv()
	if err != nil {
		t.Fatalf("BuildEnv with Wine BaseDir failed: %v", err)
	}
	if !slices.Contains(env, `FEX_ROOTFS=Z:\opt\aicl\deps\fex\wine-rootfs`) {
		t.Fatalf("unexpected Wine FEX_ROOTFS resolution: %v", env)
	}
	if !slices.Contains(env, "FEX_X87REDUCEDPRECISION=1") {
		t.Fatalf("expected FEX_X87REDUCEDPRECISION=1 in %v", env)
	}

	bad := config.RuntimeEnvConfig{
		BaseDir:   `/tmp/base`,
		DepsRoot:  "deps",
		FEXRootFS: `../outside-escape`,
	}
	if _, err := bad.BuildEnv(); err == nil {
		t.Fatalf("expected relative path traversal in FEXRootFS to be rejected")
	}

	unknownVar := config.RuntimeEnvConfig{
		DepsRoot:  "deps",
		FEXRootFS: `${NO_SUCH_VAR}/rootfs`,
	}
	if _, err := unknownVar.BuildEnv(); err == nil {
		t.Fatalf("expected unknown template variable error")
	}
}

func TestRuntimeEnvReadinessAndMissingRootFSValidation(t *testing.T) {
	base := t.TempDir()
	rc := config.RuntimeEnvConfig{
		BaseDir:  base,
		DepsRoot: "deps",
	}

	if _, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true}); !errors.Is(err, config.ErrMissingFEXRootFS) {
		t.Fatalf("expected ErrMissingFEXRootFS, got %v", err)
	}

	rc.FEXRootFS = "${DEPS_ROOT}/fex/rootfs.img"
	report, err := rc.ValidateReadiness(config.BuildEnvOptions{})
	if err != nil {
		t.Fatalf("ValidateReadiness unexpected error: %v", err)
	}
	if report.Ready || !slices.Contains(report.Missing, "FEX_ROOTFS") {
		t.Fatalf("expected report.Ready=false with FEX_ROOTFS missing, got %+v", report)
	}
	if _, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true}); !errors.Is(err, config.ErrFEXRootFSNotFound) {
		t.Fatalf("expected ErrFEXRootFSNotFound, got %v", err)
	}

	// Create FEX_ROOTFS file and re-validate.
	rootfsPath := filepath.Join(base, "deps", "fex", "rootfs.img")
	if err := os.MkdirAll(filepath.Dir(rootfsPath), 0o755); err != nil {
		t.Fatalf("MkdirAll rootfs: %v", err)
	}
	if err := os.WriteFile(rootfsPath, []byte("synthetic"), 0o644); err != nil {
		t.Fatalf("WriteFile rootfs: %v", err)
	}
	report, err = rc.ValidateReadiness(config.BuildEnvOptions{})
	if err != nil {
		t.Fatalf("ValidateReadiness after creating rootfs failed: %v", err)
	}
	if slices.Contains(report.Missing, "FEX_ROOTFS") {
		t.Fatalf("expected FEX_ROOTFS present in readiness report: %+v", report)
	}

	env, err := rc.BuildEnvWithOptions(config.BuildEnvOptions{ValidatePaths: true})
	if err != nil {
		t.Fatalf("expected ValidatePaths=true to succeed once FEX_ROOTFS exists, got %v", err)
	}
	if !slices.Contains(env, "FEX_ROOTFS="+rootfsPath) {
		t.Fatalf("expected resolved FEX_ROOTFS in %v", env)
	}
}
