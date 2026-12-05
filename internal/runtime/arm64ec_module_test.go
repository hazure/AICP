package runtime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSyntheticPEForArchTest(t *testing.T, path string, machine uint16) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	buf := make([]byte, 0x100)
	buf[0] = 'M'
	buf[1] = 'Z'
	buf[0x3C] = 0x80
	buf[0x80] = 'P'
	buf[0x81] = 'E'
	buf[0x84] = byte(machine & 0xFF)
	buf[0x85] = byte(machine >> 8)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("write synthetic PE %s: %v", path, err)
	}
}

func writeSyntheticELF64ForArchTest(t *testing.T, path string, eMachine uint16) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	hdr := make([]byte, 64)
	hdr[0] = 0x7f
	hdr[1] = 'E'
	hdr[2] = 'L'
	hdr[3] = 'F'
	hdr[4] = 2 // ELFCLASS64
	hdr[5] = 1 // ELFDATA2LSB
	hdr[18] = byte(eMachine & 0xFF)
	hdr[19] = byte(eMachine >> 8)
	if err := os.WriteFile(path, hdr, 0o755); err != nil {
		t.Fatalf("write synthetic ELF %s: %v", path, err)
	}
}

func TestMountBox64AndARM64ECDLLsFromBox64AndWineFallback(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	prefixDir := filepath.Join(tmp, "prefix")
	box64Dir := filepath.Join(tmp, "box64")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, box64Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("MZ-wowbox64"), 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(box64Dir, "libarm64ecfex.dll"), []byte("MZ-libarm64ecfex"), 0o644); err != nil {
		t.Fatalf("write libarm64ecfex.dll: %v", err)
	}

	rep, err := MountBox64DLLs(box64Dir, prefixDir, wineDir)
	if err != nil {
		t.Fatalf("MountBox64DLLs failed: %v", err)
	}
	if rep.CopiedCount != 4 || len(rep.MountedDLLs) != 2 {
		t.Fatalf("expected 4 copies (system32+aarch64-windows for 2 DLLs), got %+v", rep)
	}
	if rep.WowBox64Sha8 == "" || rep.Arm64ecFexSha8 == "" {
		t.Fatalf("expected both WowBox64Sha8 and Arm64ecFexSha8 populated, got %+v", rep)
	}
	for _, want := range []string{
		filepath.Join(prefixDir, "drive_c", "windows", "system32", "libarm64ecfex.dll"),
		filepath.Join(wineDir, "lib", "wine", "aarch64-windows", "libarm64ecfex.dll"),
	} {
		if info, statErr := os.Stat(want); statErr != nil || info.Size() == 0 {
			t.Fatalf("expected mounted %s, err=%v", want, statErr)
		}
	}

	// Second call must be idempotent.
	rep2, err := MountBox64DLLs(box64Dir, prefixDir, wineDir)
	if err != nil {
		t.Fatalf("MountBox64DLLs second call failed: %v", err)
	}
	if rep2.CopiedCount != 0 || rep2.SkippedCount != 4 {
		t.Fatalf("expected idempotent second mount, got %+v", rep2)
	}

	// Fallback: libarm64ecfex.dll only in wineRuntimeDir/lib/wine/aarch64-windows (absent from box64Dir).
	prefix2 := filepath.Join(tmp, "prefix2")
	emptyBox64 := filepath.Join(tmp, "empty_box64")
	if err := os.MkdirAll(emptyBox64, 0o755); err != nil {
		t.Fatalf("mkdir empty_box64: %v", err)
	}
	repFallback, err := MountBox64DLLs(emptyBox64, prefix2, wineDir)
	if err != nil {
		t.Fatalf("fallback MountBox64DLLs failed: %v", err)
	}
	if repFallback.CopiedCount != 1 || repFallback.Arm64ecFexSha8 == "" {
		t.Fatalf("expected fallback copy to system32 only (no self-copy), got %+v", repFallback)
	}
	if !hasSystem32ARM64ECModule(prefix2) {
		t.Fatalf("expected libarm64ecfex.dll mounted into prefix2 system32 via wineRuntimeDir fallback")
	}
}

func TestEnsureARM64ECRegistryAppendUpdateAndIdempotent(t *testing.T) {
	prefix := t.TempDir()
	regPath := filepath.Join(prefix, "system.reg")
	initial := "WINE REGISTRY Version 2\r\n;; All keys relative to \\\\Machine\r\n\r\n[Software\\\\Microsoft\\\\Wow64\\\\x86]\r\n@=\"wowbox64.dll\"\r\n"
	if err := os.WriteFile(regPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}

	changed, err := EnsureARM64ECRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureARM64ECRegistry append failed: %v", err)
	}
	if !changed {
		t.Fatalf("expected EnsureARM64ECRegistry to append amd64 section")
	}
	raw, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read system.reg: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, `[Software\\Microsoft\\Wow64\\amd64]`) || !strings.Contains(content, `@="libarm64ecfex.dll"`) {
		t.Fatalf("expected amd64 section with libarm64ecfex.dll, got:\n%s", content)
	}
	if !strings.Contains(content, `@="wowbox64.dll"`) || !strings.Contains(content, "\r\n") {
		t.Fatalf("expected existing x86 section and CRLF preserved, got:\n%s", content)
	}

	changed2, err := EnsureARM64ECRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureARM64ECRegistry idempotent call failed: %v", err)
	}
	if changed2 {
		t.Fatalf("expected second EnsureARM64ECRegistry call to be idempotent")
	}

	// Overwrite stale/broken amd64 entry.
	stale := "WINE REGISTRY Version 2\n\n[Software\\\\Microsoft\\\\Wow64\\\\amd64] 1753725033\n#time=1dbffe81de08d0e\n@=\"broken_amd64.dll\"\n"
	if err := os.WriteFile(regPath, []byte(stale), 0o644); err != nil {
		t.Fatalf("write stale system.reg: %v", err)
	}
	changed3, err := EnsureARM64ECRegistry(prefix)
	if err != nil || !changed3 {
		t.Fatalf("expected stale amd64 entry to be repaired, changed=%v err=%v", changed3, err)
	}
	repaired, _ := os.ReadFile(regPath)
	if !strings.Contains(string(repaired), `@="libarm64ecfex.dll"`) || strings.Contains(string(repaired), "broken_amd64.dll") {
		t.Fatalf("unexpected repaired system.reg:\n%s", string(repaired))
	}
}

func TestPrepareRuntimeExecutablesDetectsARM64ECAndX86_64(t *testing.T) {
	tmp := t.TempDir()

	armWine := filepath.Join(tmp, "arm64ec_wine")
	writeSyntheticELF64ForArchTest(t, filepath.Join(armWine, "bin", "wine"), 0x00b7) // EM_AARCH64
	writeSyntheticPEForArchTest(t, filepath.Join(armWine, "lib", "wine", "aarch64-windows", "ntdll.dll"), 0xaa64)
	armPrep := PrepareRuntimeExecutables(SessionConfig{WineRuntimeDir: armWine})
	if !armPrep.WineIsARM64EC || armPrep.WineIsX86_64 {
		t.Fatalf("expected WineIsARM64EC=true, WineIsX86_64=false, got %+v", armPrep)
	}

	x86Wine := filepath.Join(tmp, "x86_wine")
	writeSyntheticELF64ForArchTest(t, filepath.Join(x86Wine, "bin", "wine"), 0x003e) // EM_X86_64
	if err := os.MkdirAll(filepath.Join(x86Wine, "lib", "wine", "x86_64-unix"), 0o755); err != nil {
		t.Fatalf("mkdir x86_64-unix: %v", err)
	}
	x86Prep := PrepareRuntimeExecutables(SessionConfig{WineRuntimeDir: x86Wine})
	if !x86Prep.WineIsX86_64 || x86Prep.WineIsARM64EC {
		t.Fatalf("expected WineIsX86_64=true, WineIsARM64EC=false, got %+v", x86Prep)
	}
}

func TestSupervisorARM64ECPreflightBlocksMissingLibarm64ecfexAndSucceedsWhenPresent(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	prefixDir := filepath.Join(tmp, "prefix")
	gameDir := filepath.Join(tmp, "game")
	box64Dir := filepath.Join(tmp, "box64")
	exePath := filepath.Join(gameDir, "AliceInCradle.exe")

	writeSyntheticELF64ForArchTest(t, filepath.Join(wineDir, "bin", "wine"), 0x00b7)
	writeSyntheticELF64ForArchTest(t, filepath.Join(wineDir, "bin", "wineserver"), 0x00b7)
	writeSyntheticPEForArchTest(t, filepath.Join(wineDir, "lib", "wine", "aarch64-windows", "ntdll.dll"), 0xaa64)
	if err := os.MkdirAll(filepath.Join(wineDir, "lib"), 0o755); err != nil {
		t.Fatalf("mkdir wine lib: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wineDir, "lib", "libfreetype.so"), []byte("ELF-ft"), 0o755); err != nil {
		t.Fatalf("write libfreetype.so: %v", err)
	}
	if err := os.MkdirAll(prefixDir, 0o755); err != nil {
		t.Fatalf("mkdir prefix: %v", err)
	}
	if err := os.MkdirAll(box64Dir, 0o755); err != nil {
		t.Fatalf("mkdir box64: %v", err)
	}
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("MZ-wowbox64"), 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, ".update-timestamp"), []byte("1\n"), 0o644); err != nil {
		t.Fatalf("write timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	writeSyntheticPEForArchTest(t, exePath, 0x8664)

	// 1. Missing libarm64ecfex.dll -> must fail fast with actionable error BEFORE spawning AliceInCradle.exe.
	var stdoutBuf, stderrBuf bytes.Buffer
	runnerMissing := &fakeCommandRunner{}
	supMissing := NewSupervisor(runnerMissing, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))
	_, err := supMissing.Launch(context.Background(), SessionConfig{
		SessionID:      "arm64ec-missing-fex",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err == nil {
		t.Fatalf("expected ARM64EC Wine + AMD64 AliceInCradle.exe without libarm64ecfex.dll to fail preflight")
	}
	if !strings.Contains(err.Error(), "libarm64ecfex.dll") || !strings.Contains(err.Error(), "c0000135") {
		t.Fatalf("expected actionable libarm64ecfex.dll / c0000135 error, got: %v", err)
	}
	for _, cmd := range runnerMissing.commands {
		for _, arg := range cmd.Args {
			if strings.Contains(arg, "AliceInCradle.exe") {
				t.Fatalf("game process must not be spawned when libarm64ecfex.dll is missing; got cmd=%+v", cmd)
			}
		}
	}

	// 2. Supply libarm64ecfex.dll in box64Dir -> mounts to system32, updates system.reg amd64, and launches cleanly.
	if err := os.WriteFile(filepath.Join(box64Dir, "libarm64ecfex.dll"), []byte("MZ-libarm64ecfex"), 0o644); err != nil {
		t.Fatalf("write libarm64ecfex.dll: %v", err)
	}
	stderrBuf.Reset()
	runnerOK := &fakeCommandRunner{}
	supOK := NewSupervisor(runnerOK, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))
	res, err := supOK.Launch(context.Background(), SessionConfig{
		SessionID:      "arm64ec-with-fex",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err != nil {
		t.Fatalf("expected Launch to succeed with libarm64ecfex.dll present, got: %v", err)
	}
	if res.Box64 == nil || res.Box64.Arm64ecFexSha8 == "" {
		t.Fatalf("expected Arm64ecFexSha8 in LaunchResult, got %+v", res.Box64)
	}
	if !hasSystem32ARM64ECModule(prefixDir) {
		t.Fatalf("expected libarm64ecfex.dll mounted into drive_c/windows/system32")
	}
	regContent, _ := os.ReadFile(filepath.Join(prefixDir, "system.reg"))
	if !strings.Contains(string(regContent), `[Software\\Microsoft\\Wow64\\amd64]`) ||
		!strings.Contains(string(regContent), `@="libarm64ecfex.dll"`) {
		t.Fatalf("expected Wow64\\amd64=libarm64ecfex.dll in system.reg, got:\n%s", string(regContent))
	}
}

func TestSupervisorPreflightBlocksMissingBox64ForX86_64AndPrefixArchMismatch(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "x86_wine")
	prefixDir := filepath.Join(tmp, "prefix")
	gameDir := filepath.Join(tmp, "game")
	box64Dir := filepath.Join(tmp, "box64")
	exePath := filepath.Join(gameDir, "AliceInCradle.exe")

	writeSyntheticELF64ForArchTest(t, filepath.Join(wineDir, "bin", "wine"), 0x003e)
	writeSyntheticELF64ForArchTest(t, filepath.Join(wineDir, "bin", "wineserver"), 0x003e)
	if err := os.MkdirAll(filepath.Join(wineDir, "lib", "wine", "x86_64-unix"), 0o755); err != nil {
		t.Fatalf("mkdir x86_64-unix: %v", err)
	}
	if err := os.MkdirAll(box64Dir, 0o755); err != nil {
		t.Fatalf("mkdir box64: %v", err)
	}
	if err := os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("MZ-wowbox64"), 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}
	writeSyntheticPEForArchTest(t, exePath, 0x8664)

	// Case 1: x86_64 Wine without native box64 binary -> fail fast before spawning anything.
	var stdoutBuf, stderrBuf bytes.Buffer
	runner1 := &fakeCommandRunner{}
	sup1 := NewSupervisor(runner1, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))
	_, err := sup1.Launch(context.Background(), SessionConfig{
		SessionID:      "x86-missing-box64",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err == nil || !strings.Contains(err.Error(), "box64") {
		t.Fatalf("expected missing native box64 preflight error, got: %v", err)
	}
	if len(runner1.commands) != 0 {
		t.Fatalf("expected 0 spawned commands when native box64 is missing, got %d", len(runner1.commands))
	}

	// Case 2: Supply native box64 binary, but prefix has stale ARM64 ntdll.dll -> fail fast with prefix reset guidance.
	writeSyntheticELF64ForArchTest(t, filepath.Join(box64Dir, "box64"), 0x00b7)
	writeSyntheticPEForArchTest(t, filepath.Join(prefixDir, "drive_c", "windows", "system32", "ntdll.dll"), 0xaa64)
	runner2 := &fakeCommandRunner{}
	sup2 := NewSupervisor(runner2, fakeProbe{files: map[string]bool{}}, NewRegistry(), NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true))
	_, err = sup2.Launch(context.Background(), SessionConfig{
		SessionID:      "x86-stale-arm64-prefix",
		Translator:     TranslatorBox64,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		Box64Dir:       box64Dir,
	}, map[string]string{"TMPDIR": tmp})
	if err == nil || !strings.Contains(err.Error(), "重置微 Windows 前缀") {
		t.Fatalf("expected prefix architecture mismatch error with reset prompt, got: %v", err)
	}
	if len(runner2.commands) != 0 {
		t.Fatalf("expected 0 spawned commands on prefix arch mismatch, got %d", len(runner2.commands))
	}
}
