package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureWaylandDriverRegistryCreatesUpdatesAndIsIdempotent(t *testing.T) {
	prefix := t.TempDir()
	userReg := filepath.Join(prefix, "user.reg")

	// 1. Creates user.reg with WINE REGISTRY Version 2 header when absent.
	changed, err := EnsureWaylandDriverRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureWaylandDriverRegistry create failed: %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true on initial creation")
	}
	raw, err := os.ReadFile(userReg)
	if err != nil {
		t.Fatalf("read created user.reg: %v", err)
	}
	content := string(raw)
	if !strings.HasPrefix(content, "WINE REGISTRY Version 2") {
		t.Fatalf("expected WINE REGISTRY Version 2 header, got:\n%s", content)
	}
	if !strings.Contains(content, `[Software\\Wine\\Drivers]`) || !strings.Contains(content, `"Graphics"="wayland"`) {
		t.Fatalf("expected [Software\\\\Wine\\\\Drivers] Graphics=wayland, got:\n%s", content)
	}

	// 2. Idempotent on second call.
	changed, err = EnsureWaylandDriverRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureWaylandDriverRegistry idempotent call failed: %v", err)
	}
	if changed {
		t.Fatalf("expected changed=false when already configured")
	}

	// 3. Replaces existing Graphics=x11 in-place while preserving CRLF and sibling keys.
	existing := "WINE REGISTRY Version 2\r\n\r\n[Software\\\\Wine\\\\Drivers] 1700000000\r\n#time=1da000000000000\r\n\"Audio\"=\"alsa\"\r\n\"Graphics\"=\"x11\"\r\n\r\n[Software\\\\Other]\r\n\"Foo\"=\"Bar\"\r\n"
	if err := os.WriteFile(userReg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed user.reg: %v", err)
	}
	changed, err = EnsureWaylandDriverRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureWaylandDriverRegistry update failed: %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true when updating Graphics from x11 to wayland")
	}
	raw2, err := os.ReadFile(userReg)
	if err != nil {
		t.Fatalf("read updated user.reg: %v", err)
	}
	updated := string(raw2)
	if !strings.Contains(updated, "\r\n") {
		t.Fatalf("expected CRLF line endings to be preserved")
	}
	if strings.Contains(updated, `"Graphics"="x11"`) {
		t.Fatalf("expected old Graphics=x11 to be replaced, got:\n%s", updated)
	}
	if !strings.Contains(updated, `"Graphics"="wayland"`) || !strings.Contains(updated, `"Audio"="alsa"`) || !strings.Contains(updated, `"Foo"="Bar"`) {
		t.Fatalf("expected Graphics=wayland and sibling entries preserved, got:\n%s", updated)
	}
}

func TestBuildBionicEnvClearsDisplayAndIncludesExtraLibs(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix_bionic")
	selfDir := filepath.Join(root, "native_libs")
	extraDir := filepath.Join(root, "extra_libs")

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "wl-clear-display-test",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				"DISPLAY": ":99",
			},
		},
		GPU: GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
		BaseEnv: map[string]string{
			"DISPLAY": ":0",
		},
		XDGRuntimeDir:  filepath.Join(prefixDir, ".xdg_runtime"),
		WaylandDisplay: DefaultWaylandDisplayName,
		SelfLibDir:     selfDir,
		ExtraLibsDir:   extraDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}
	if !built.DisplayCleared {
		t.Fatalf("expected DisplayCleared=true")
	}
	if _, hasDisplay := built.EnvMap["DISPLAY"]; hasDisplay {
		t.Fatalf("expected DISPLAY to be completely removed, got %q", built.EnvMap["DISPLAY"])
	}
	for _, kv := range built.EnvSlice {
		if strings.HasPrefix(kv, "DISPLAY=") {
			t.Fatalf("expected DISPLAY to be absent from EnvSlice, found %q", kv)
		}
	}
	ldPath := built.EnvMap["LD_LIBRARY_PATH"]
	for _, want := range []string{filepath.Join(wineDir, "lib"), selfDir, extraDir} {
		if !strings.Contains(ldPath, want) {
			t.Fatalf("expected LD_LIBRARY_PATH %q to contain %q", ldPath, want)
		}
	}
}
