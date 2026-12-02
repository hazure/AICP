package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMountDXVKSupportsX64AndX32Fallback(t *testing.T) {
	root := t.TempDir()
	dxvkDir := filepath.Join(root, "dxvk")
	prefixDir := filepath.Join(root, "prefix")

	x64Dir := filepath.Join(dxvkDir, "dxvk-3.2", "x64")
	x32Dir := filepath.Join(dxvkDir, "dxvk-3.2", "x32")
	if err := os.MkdirAll(x64Dir, 0o755); err != nil {
		t.Fatalf("mkdir x64: %v", err)
	}
	if err := os.MkdirAll(x32Dir, 0o755); err != nil {
		t.Fatalf("mkdir x32: %v", err)
	}
	if err := os.WriteFile(filepath.Join(x64Dir, "d3d11.dll"), []byte("x64-d3d11"), 0o644); err != nil {
		t.Fatalf("write x64 d3d11: %v", err)
	}
	if err := os.WriteFile(filepath.Join(x32Dir, "d3d11.dll"), []byte("x32-d3d11"), 0o644); err != nil {
		t.Fatalf("write x32 d3d11: %v", err)
	}

	report, err := MountDXVK(dxvkDir, prefixDir, []string{"d3d11.dll"})
	if err != nil {
		t.Fatalf("MountDXVK failed: %v", err)
	}
	if report.CopiedCount != 2 {
		t.Fatalf("expected 2 copied DLLs (x64+x32), got %+v", report)
	}
	got64, err := os.ReadFile(filepath.Join(prefixDir, "drive_c", "windows", "system32", "d3d11.dll"))
	if err != nil || string(got64) != "x64-d3d11" {
		t.Fatalf("unexpected system32 d3d11.dll: %q err=%v", string(got64), err)
	}
	got32, err := os.ReadFile(filepath.Join(prefixDir, "drive_c", "windows", "syswow64", "d3d11.dll"))
	if err != nil || string(got32) != "x32-d3d11" {
		t.Fatalf("unexpected syswow64 d3d11.dll: %q err=%v", string(got32), err)
	}
}

func TestBuildBionicEnvDefaultsAndMergesExtraPath(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			GameRootDir:    gameDir,
			ExtraEnv: map[string]string{
				"PATH": "/custom/bin",
			},
		},
		BaseEnv: map[string]string{
			"PATH": "/system/bin",
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}

	if built.EnvMap["HOME"] != prefixDir {
		t.Fatalf("expected default HOME=%s, got %q", prefixDir, built.EnvMap["HOME"])
	}
	if built.EnvMap["TMPDIR"] != filepath.Join(prefixDir, "tmp") {
		t.Fatalf("expected default TMPDIR, got %q", built.EnvMap["TMPDIR"])
	}
	if built.EnvMap["LANG"] != "C.UTF-8" || built.EnvMap["LC_ALL"] != "C.UTF-8" {
		t.Fatalf("expected UTF-8 locale defaults, got LANG=%q LC_ALL=%q", built.EnvMap["LANG"], built.EnvMap["LC_ALL"])
	}
	wineBinDir := filepath.Join(wineDir, "bin")
	if !strings.Contains(built.EnvMap["PATH"], wineBinDir) ||
		!strings.Contains(built.EnvMap["PATH"], "/custom/bin") ||
		!strings.Contains(built.EnvMap["PATH"], "/system/bin") {
		t.Fatalf("expected PATH to preserve wineBinDir + system + custom, got %q", built.EnvMap["PATH"])
	}
}
