package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	regContent := "WINE REGISTRY Version 2\r\n\r\n[Software\\\\Microsoft\\\\Wow64\\\\x86]\r\n@=\"legacy_wow64.dll\"\r\n"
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

func TestDepsManifestPinnedConcreteVersionsNoLatest(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "configs", "deps_manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read deps_manifest.json: %v", err)
	}
	var doc struct {
		Dependencies []struct {
			ID                 string            `json:"id"`
			Version            string            `json:"version"`
			ExpectedFileHashes map[string]string `json:"expectedFileHashes"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse deps_manifest.json: %v", err)
	}
	for _, dep := range doc.Dependencies {
		v := strings.TrimSpace(dep.Version)
		if v == "" || strings.Contains(strings.ToLower(v), "latest") {
			t.Fatalf("dependency %q must use a concrete pinned version, got %q", dep.ID, dep.Version)
		}
		if dep.ID == "box64" && dep.ExpectedFileHashes["wowbox64.dll"] == "" {
			t.Fatalf("box64 entry missing expectedFileHashes.wowbox64.dll")
		}
		if dep.ID == "dxvk" && dep.ExpectedFileHashes["d3d11.dll"] == "" {
			t.Fatalf("dxvk entry missing expectedFileHashes.d3d11.dll")
		}
	}
}

func TestSupervisorBlocksLaunchOnComponentHashMismatchAndPromptsReinstall(t *testing.T) {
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
	goodPayload := []byte("MZ-wowbox64-clean")
	goodSum := sha256.Sum256(goodPayload)
	goodHex := hex.EncodeToString(goodSum[:])

	sidecarPath := filepath.Join(box64Dir, "component_hashes.json")
	if err := os.WriteFile(sidecarPath, []byte(`{"version":"hangover-11.16","hashes":{"wowbox64.dll":"`+goodHex+`"}}`), 0o644); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), goodPayload, 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	runner := &fakeCommandRunner{}
	sup := NewSupervisor(runner, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))

	res, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "verify-pass",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err != nil {
		t.Fatalf("expected Launch to pass with matching hash, got %v", err)
	}
	if res.ComponentVerify == nil || res.ComponentVerify.VerifiedCount != 1 {
		t.Fatalf("expected VerifiedCount=1, got %+v", res.ComponentVerify)
	}

	// Corrupt wowbox64.dll and verify Launch is strictly blocked before starting any process.
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("CORRUPTED"), 0o644); err != nil {
		t.Fatalf("corrupt wowbox64.dll: %v", err)
	}
	stderrBuf.Reset()
	runnerAfter := &fakeCommandRunner{}
	supAfter := NewSupervisor(runnerAfter, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))
	_, err = supAfter.Launch(context.Background(), SessionConfig{
		SessionID:      "verify-fail",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err == nil {
		t.Fatalf("expected corrupted wowbox64.dll to block Launch")
	}
	var verifyErr *ComponentVerifyError
	if !errors.As(err, &verifyErr) {
		t.Fatalf("expected *ComponentVerifyError, got %T: %v", err, err)
	}
	if !strings.Contains(verifyErr.Error(), "卸载") || !strings.Contains(verifyErr.Error(), "重新安装") {
		t.Fatalf("expected uninstall+reinstall prompt in error message, got %q", verifyErr.Error())
	}
	if len(runnerAfter.commands) != 0 {
		t.Fatalf("expected zero processes started when component hash verification fails, got %d", len(runnerAfter.commands))
	}
	if stdoutBuf.Len() != 0 {
		t.Fatalf("expected pure stdout (0 raw bytes), got %q", stdoutBuf.String())
	}
	if !strings.Contains(stderrBuf.String(), "[VERIFY][BLOCKED]") {
		t.Fatalf("expected [VERIFY][BLOCKED] log on stderr, got:\n%s", stderrBuf.String())
	}
}

func TestBuildAndWriteComponentLayoutDescriptor(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "configs", "deps_manifest.json")
	desc, err := BuildComponentLayoutDescriptor(manifestPath)
	if err != nil {
		t.Fatalf("BuildComponentLayoutDescriptor failed: %v", err)
	}
	if desc.ComponentID != "aicp" || desc.Translator != TranslatorBox64 {
		t.Fatalf("unexpected layout identity: %+v", desc)
	}
	if strings.Contains(strings.ToLower(desc.Version), "latest") || desc.Version == "" {
		t.Fatalf("layout version must be concrete, got %q", desc.Version)
	}
	if !desc.HashPolicy.VerifyOnLaunch || !desc.HashPolicy.RequireLayoutFile {
		t.Fatalf("expected VerifyOnLaunch and RequireLayoutFile enabled: %+v", desc.HashPolicy)
	}
	if len(desc.Home.Actions) < 4 || len(desc.Settings.Groups) < 2 {
		t.Fatalf("expected declarative home actions and settings groups, got actions=%d groups=%d", len(desc.Home.Actions), len(desc.Settings.Groups))
	}

	outPath := filepath.Join(t.TempDir(), "rooms", "aicp", "layout.json")
	if err := WriteComponentLayoutAtomic(outPath, desc); err != nil {
		t.Fatalf("WriteComponentLayoutAtomic failed: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read written layout.json: %v", err)
	}
	var decoded ComponentLayoutDescriptor
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal written layout.json: %v", err)
	}
	if decoded.ComponentID != "aicp" || len(decoded.Components) != len(desc.Components) {
		t.Fatalf("roundtrip mismatch: %+v", decoded)
	}
	if decoded.ComponentRole != RoleNonVisualEngine || decoded.LayerBoundary == nil || decoded.LayerBoundary.VisualHostRole != RoleVisualHostUi {
		t.Fatalf("expected explicit visual/non-visual layer separation, got role=%q boundary=%+v", decoded.ComponentRole, decoded.LayerBoundary)
	}
	if len(decoded.Dependencies) < 2 {
		t.Fatalf("expected concrete runtime dependencies in descriptor, got %+v", decoded.Dependencies)
	}
	for _, dep := range decoded.Dependencies {
		if strings.EqualFold(dep.Version, "latest") || strings.TrimSpace(dep.Version) == "" {
			t.Fatalf("dependency %q must use concrete version, got %q", dep.ID, dep.Version)
		}
	}

	fakeBin := filepath.Join(t.TempDir(), "libaicr.so")
	if err := os.WriteFile(fakeBin, []byte("ELF-aicr-stub"), 0o755); err != nil {
		t.Fatalf("write stub binary: %v", err)
	}
	bundleDir := filepath.Join(t.TempDir(), "aicp_bundle")
	bundled, err := WriteEngineComponentBundle(bundleDir, fakeBin, manifestPath)
	if err != nil {
		t.Fatalf("WriteEngineComponentBundle failed: %v", err)
	}
	if bundled.ComponentRole != RoleNonVisualEngine {
		t.Fatalf("unexpected bundle role: %q", bundled.ComponentRole)
	}
	for _, expected := range []string{"layout.json", "libaicr.so", "SHA256SUMS.txt"} {
		if _, statErr := os.Stat(filepath.Join(bundleDir, expected)); statErr != nil {
			t.Fatalf("missing staged file %s: %v", expected, statErr)
		}
	}

	// Verify single unified AICP package staging (engine + layout.json + deps/* + SHA256SUMS.txt)
	srcWine := filepath.Join(t.TempDir(), "src_wine")
	if err := os.MkdirAll(filepath.Join(srcWine, "bin"), 0o755); err != nil {
		t.Fatalf("mkdir src_wine: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcWine, "bin", "wine"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write stub wine: %v", err)
	}
	srcBox64 := filepath.Join(t.TempDir(), "src_box64")
	if err := os.MkdirAll(srcBox64, 0o755); err != nil {
		t.Fatalf("mkdir src_box64: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcBox64, "wowbox64.dll"), []byte("MZ-box64"), 0o644); err != nil {
		t.Fatalf("write stub wowbox64: %v", err)
	}
	unifiedDir := filepath.Join(t.TempDir(), "aicp_unified")
	unifiedDesc, err := WriteUnifiedAicpBundle(UnifiedBundleOptions{
		OutDir:           unifiedDir,
		BinaryPath:       fakeBin,
		DepsManifestPath: manifestPath,
		SubdirSources: map[string]string{
			"bionic_wine": srcWine,
			"box64":       srcBox64,
		},
	})
	if err != nil {
		t.Fatalf("WriteUnifiedAicpBundle failed: %v", err)
	}
	if unifiedDesc.PackageMode != PackageModeUnified {
		t.Fatalf("expected packageMode=%q, got %q", PackageModeUnified, unifiedDesc.PackageMode)
	}
	for _, rel := range []string{"layout.json", "libaicr.so", "SHA256SUMS.txt", filepath.Join("deps", "bionic_wine", "bin", "wine"), filepath.Join("deps", "box64", "wowbox64.dll")} {
		if _, statErr := os.Stat(filepath.Join(unifiedDir, rel)); statErr != nil {
			t.Fatalf("missing unified bundle file %s: %v", rel, statErr)
		}
	}
}
