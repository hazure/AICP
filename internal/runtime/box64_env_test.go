package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDepsManifestContainsOptionalTolerantBox64Entry(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "configs", "deps_manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read deps_manifest.json: %v", err)
	}
	var doc struct {
		Dependencies []struct {
			ID              string   `json:"id"`
			Required        bool     `json:"required"`
			Tolerant        bool     `json:"tolerant"`
			ArchiveName     string   `json:"archiveName"`
			SHA256          string   `json:"sha256"`
			SizeBytes       int64    `json:"sizeBytes"`
			ExpectedOutputs []string `json:"expectedOutputs"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse deps_manifest.json: %v", err)
	}
	for _, dep := range doc.Dependencies {
		if dep.ID == "box64" {
			if dep.Required {
				t.Fatalf("expected box64 required=false")
			}
			if !dep.Tolerant {
				t.Fatalf("expected box64 tolerant=true")
			}
			if dep.ArchiveName != "hangover_11.16_dlls.tar" {
				t.Fatalf("unexpected box64 archiveName: %q", dep.ArchiveName)
			}
			if dep.SHA256 == "" || dep.SizeBytes <= 0 {
				t.Fatalf("expected populated sha256 and sizeBytes for box64, got %+v", dep)
			}
			if len(dep.ExpectedOutputs) == 0 || dep.ExpectedOutputs[0] != "wowbox64.dll" {
				t.Fatalf("expected wowbox64.dll in expectedOutputs, got %v", dep.ExpectedOutputs)
			}
			return
		}
	}
	t.Fatalf("box64 entry missing from configs/deps_manifest.json")
}

func TestBuildBox64EnvInjectsDefaultsOverridesAndStripsLegacyEnv(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "wine")
	prefixDir := filepath.Join(tmp, "prefix")
	box64Dir := filepath.Join(tmp, "box64")
	for _, d := range []string{
		filepath.Join(wineDir, "bin"),
		filepath.Join(box64Dir, "bin"),
		filepath.Join(box64Dir, "lib"),
		prefixDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	built, err := BuildBox64Env(Box64EnvOptions{
		Session: SessionConfig{
			SessionID:      "box64-env-test",
			Translator:     TranslatorBox64,
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			Box64Dir:       box64Dir,
			ExtraEnv: map[string]string{
				"BOX64_LOG":             "2",
				"BOX64_LD_LIBRARY_PATH": "/vendor/box64/lib:/tmp/proot/lib",
			},
		},
		BaseEnv: map[string]string{
			"PROOT_TMP_DIR": "/tmp/proot",
			"DISPLAY":       ":0",
			"LD_PRELOAD":    "/tmp/evil.so",
			"BOX64_DYNAREC": "1",
		},
		Box64Overrides: map[string]string{
			"BOX64_DYNAREC_FASTNAN": "0",
		},
	})
	if err != nil {
		t.Fatalf("BuildBox64Env failed: %v", err)
	}

	if !built.DisplayCleared {
		t.Fatalf("expected DISPLAY cleared")
	}
	if _, hasDisplay := built.EnvMap["DISPLAY"]; hasDisplay {
		t.Fatalf("DISPLAY must not remain in EnvMap")
	}
	if _, hasProot := built.EnvMap["PROOT_TMP_DIR"]; hasProot {
		t.Fatalf("PROOT_TMP_DIR must be stripped")
	}
	if got := built.EnvMap["HODLL"]; got != "wowbox64.dll" {
		t.Fatalf("expected HODLL=wowbox64.dll, got %q", got)
	}
	if got := built.EnvMap["BOX64_LOG"]; got != "2" {
		t.Fatalf("expected ExtraEnv BOX64_LOG=2 override, got %q", got)
	}
	if got := built.EnvMap["BOX64_NOBANNER"]; got != "1" {
		t.Fatalf("expected default BOX64_NOBANNER=1, got %q", got)
	}
	if got := built.EnvMap["BOX64_DYNAREC_FASTNAN"]; got != "0" {
		t.Fatalf("expected Box64Overrides BOX64_DYNAREC_FASTNAN=0, got %q", got)
	}
	ldPath := built.EnvMap["BOX64_LD_LIBRARY_PATH"]
	if !strings.Contains(ldPath, filepath.Join(box64Dir, "lib")) || !strings.Contains(ldPath, "/vendor/box64/lib") {
		t.Fatalf("unexpected BOX64_LD_LIBRARY_PATH=%q", ldPath)
	}
	if strings.Contains(ldPath, "proot") {
		t.Fatalf("legacy proot path leaked into BOX64_LD_LIBRARY_PATH=%q", ldPath)
	}
}

func TestMountBox64DLLsEnsureRegistryAndPrepareLaunch(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "wine")
	prefixDir := filepath.Join(tmp, "prefix")
	box64Dir := filepath.Join(tmp, "box64")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, box64Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	dllPayload := []byte("MZ-wowbox64-stub-payload")
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), dllPayload, 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}
	regContent := "WINE REGISTRY Version 2\r\n\r\n[Software\\\\Microsoft\\\\Wow64\\\\x86]\r\n@=\"libwow64fex.dll\"\r\n"
	if err := os.WriteFile(filepath.Join(prefixDir, "system.reg"), []byte(regContent), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}

	prep, err := PrepareBox64Launch(Box64EnvOptions{
		Session: SessionConfig{
			SessionID:      "box64-prep",
			Translator:     TranslatorBox64,
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			Box64Dir:       box64Dir,
		},
	})
	if err != nil {
		t.Fatalf("PrepareBox64Launch failed: %v", err)
	}
	if prep.Mount.CopiedCount != 2 || len(prep.Mount.MountedDLLs) != 1 || prep.Mount.MountedDLLs[0] != "wowbox64.dll" {
		t.Fatalf("unexpected mount report: %+v", prep.Mount)
	}
	if !prep.RegistryChanged {
		t.Fatalf("expected EnsureBox64Registry to update x86 Wow64 entry")
	}
	regAfter, err := os.ReadFile(filepath.Join(prefixDir, "system.reg"))
	if err != nil {
		t.Fatalf("read updated system.reg: %v", err)
	}
	if !strings.Contains(string(regAfter), `@="wowbox64.dll"`) || !strings.Contains(string(regAfter), "\r\n") {
		t.Fatalf("unexpected system.reg content:\n%s", string(regAfter))
	}

	// Second call must be idempotent (0 copies, 0 registry changes).
	prep2, err := PrepareBox64Launch(Box64EnvOptions{
		Session: SessionConfig{
			SessionID:      "box64-prep-2",
			Translator:     TranslatorBox64,
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			Box64Dir:       box64Dir,
		},
	})
	if err != nil {
		t.Fatalf("idempotent PrepareBox64Launch failed: %v", err)
	}
	if prep2.Mount.CopiedCount != 0 || prep2.Mount.SkippedCount != 2 || prep2.RegistryChanged {
		t.Fatalf("expected idempotent second prep, got %+v", prep2)
	}
}

func TestSupervisorLaunchBox64ModePureJSONStdout(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "wine")
	prefixDir := filepath.Join(tmp, "prefix")
	gameDir := filepath.Join(tmp, "game")
	box64Dir := filepath.Join(tmp, "box64")
	exePath := filepath.Join(gameDir, "stub.exe")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, gameDir, box64Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	for _, f := range []string{
		filepath.Join(prefixDir, ".update-timestamp"),
		filepath.Join(prefixDir, "system.reg"),
		exePath,
	} {
		if err := os.WriteFile(f, []byte("ok\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("MZ-box64"), 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	emitter := NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true)
	runner := &fakeCommandRunner{}
	probe := fakeProbe{files: map[string]bool{}}
	sup := NewSupervisor(runner, probe, NewRegistry(), emitter)

	res, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "box64-sup-launch",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	if res.Translator != TranslatorBox64 {
		t.Fatalf("expected translator=%q, got %q", TranslatorBox64, res.Translator)
	}
	if res.Box64 == nil || len(res.Box64.MountedDLLs) != 1 || res.Box64.MountedDLLs[0] != "wowbox64.dll" {
		t.Fatalf("expected box64 mount report in LaunchResult, got %+v", res.Box64)
	}
	if stdoutBuf.Len() != 0 {
		t.Fatalf("expected Supervisor.Launch not to write raw logs to stdout in --json mode, got %q", stdoutBuf.String())
	}
	if !strings.Contains(stderrBuf.String(), "[BOX64] mountedDlls=wowbox64.dll") {
		t.Fatalf("expected [BOX64] log on stderr, got:\n%s", stderrBuf.String())
	}
}
