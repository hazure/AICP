package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnsureWinePrefixLayoutRepairsProotFakeFileAndBrokenSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	prefix := t.TempDir()
	dosdevices := filepath.Join(prefix, "dosdevices")
	if err := os.MkdirAll(dosdevices, 0o755); err != nil {
		t.Fatalf("mkdir dosdevices: %v", err)
	}

	// Case 1: PRoot --link2symlink leaves a regular fake file at dosdevices/c:
	cLink := filepath.Join(dosdevices, "c:")
	if err := os.WriteFile(cLink, []byte("fake proot link2symlink payload"), 0o644); err != nil {
		t.Fatalf("write fake c: file: %v", err)
	}

	if err := EnsureWinePrefixLayout(prefix); err != nil {
		t.Fatalf("EnsureWinePrefixLayout failed on fake file: %v", err)
	}

	info, err := os.Lstat(cLink)
	if err != nil {
		t.Fatalf("lstat c: after repair: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected dosdevices/c: to be a real symlink, got mode %v", info.Mode())
	}
	target, err := os.Readlink(cLink)
	if err != nil {
		t.Fatalf("readlink c:: %v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected c: symlink target ../drive_c, got %q", target)
	}
	sys32 := filepath.Join(prefix, "drive_c", "windows", "system32")
	if st, err := os.Stat(sys32); err != nil || !st.IsDir() {
		t.Fatalf("expected drive_c/windows/system32 directory to exist, err=%v", err)
	}
	zLink := filepath.Join(dosdevices, "z:")
	zTarget, err := os.Readlink(zLink)
	if err != nil || zTarget != "/" {
		t.Fatalf("expected dosdevices/z: -> /, got target=%q err=%v", zTarget, err)
	}

	// Case 2: Broken symlink at dosdevices/c:
	if err := os.Remove(cLink); err != nil {
		t.Fatalf("remove c:: %v", err)
	}
	if err := os.Symlink("/nonexistent/broken/drive_c", cLink); err != nil {
		t.Fatalf("create broken symlink: %v", err)
	}
	if err := EnsureWinePrefixLayout(prefix); err != nil {
		t.Fatalf("EnsureWinePrefixLayout failed on broken symlink: %v", err)
	}
	target, err = os.Readlink(cLink)
	if err != nil {
		t.Fatalf("readlink c: after broken repair: %v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected repaired c: target ../drive_c, got %q", target)
	}
}

func TestEnsureVulkanShimDirAndBuildBionicEnvLDLibraryPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	root := t.TempDir()
	shimDir := filepath.Join(root, "vk_shim")
	linkPath, err := EnsureVulkanShimDir(shimDir, DefaultAndroidVulkanLoaderPath)
	if err != nil {
		t.Fatalf("EnsureVulkanShimDir failed: %v", err)
	}
	if filepath.Base(linkPath) != "libvulkan.so.1" {
		t.Fatalf("unexpected shim link path: %s", linkPath)
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink libvulkan.so.1: %v", err)
	}
	if target != DefaultAndroidVulkanLoaderPath {
		t.Fatalf("expected target %q, got %q", DefaultAndroidVulkanLoaderPath, target)
	}

	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix")
	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "vk-shim-test",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				"LD_LIBRARY_PATH": "/custom/extra/lib",
			},
		},
		GPU:           GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
		VulkanShimDir: shimDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}

	ldPath := built.EnvMap["LD_LIBRARY_PATH"]
	wantParts := []string{
		filepath.Clean(shimDir),
		filepath.Join(wineDir, "lib"),
		filepath.Join(wineDir, "lib", "wine", "aarch64-unix"),
		"/custom/extra/lib",
	}
	parts := strings.Split(ldPath, string(os.PathListSeparator))
	for _, want := range wantParts {
		found := false
		for _, p := range parts {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected LD_LIBRARY_PATH %q to contain %q", ldPath, want)
		}
	}
	if parts[0] != filepath.Clean(shimDir) {
		t.Fatalf("expected vulkan shim dir %q to be first in LD_LIBRARY_PATH, got %q", shimDir, ldPath)
	}
}

func TestInitPrefixRepairsPrefixLayoutEvenWhenConverged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	prefix := t.TempDir()
	if err := os.WriteFile(filepath.Join(prefix, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write .update-timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "system.reg"), []byte("WINE REGISTRY"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	dosdevices := filepath.Join(prefix, "dosdevices")
	if err := os.MkdirAll(dosdevices, 0o755); err != nil {
		t.Fatalf("mkdir dosdevices: %v", err)
	}
	cLink := filepath.Join(dosdevices, "c:")
	if err := os.WriteFile(cLink, []byte("proot fake"), 0o644); err != nil {
		t.Fatalf("write fake c:: %v", err)
	}

	sup := NewSupervisor(nil, nil, nil, nil)
	inited, err := sup.InitPrefix(context.Background(), SessionConfig{
		WinePrefixDir:  prefix,
		WineRuntimeDir: filepath.Join(t.TempDir(), "wine"),
	}, nil)
	if err != nil {
		t.Fatalf("InitPrefix returned error: %v", err)
	}
	if inited {
		t.Fatalf("expected already-converged prefix to return inited=false")
	}
	target, err := os.Readlink(cLink)
	if err != nil {
		t.Fatalf("expected InitPrefix to repair dosdevices/c: into symlink, err=%v", err)
	}
	if target != "../drive_c" {
		t.Fatalf("expected dosdevices/c: -> ../drive_c, got %q", target)
	}
}

type fakeWaitDelayProcess struct {
	exitCode int
	hasState bool
	waitErr  error
	onWait   func()
}

func (p *fakeWaitDelayProcess) PID() int                   { return 4242 }
func (p *fakeWaitDelayProcess) Signal(sig os.Signal) error { return nil }
func (p *fakeWaitDelayProcess) Kill() error                { return nil }
func (p *fakeWaitDelayProcess) ExitCode() (int, bool)      { return p.exitCode, p.hasState }
func (p *fakeWaitDelayProcess) Wait() error {
	if p.onWait != nil {
		p.onWait()
	}
	return p.waitErr
}

type fakeWaitDelayRunner struct {
	proc ManagedProcess
}

func (r *fakeWaitDelayRunner) Start(_ context.Context, _ CommandSpec) (ManagedProcess, error) {
	return r.proc, nil
}

func TestInitPrefixTreatsBenignWinebootWaitDelayAsSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	// Case 1: exit code 0 + exec.ErrWaitDelay + system.reg generated -> success
	prefix := t.TempDir()
	runner := &fakeWaitDelayRunner{
		proc: &fakeWaitDelayProcess{
			exitCode: 0,
			hasState: true,
			waitErr:  exec.ErrWaitDelay,
			onWait: func() {
				_ = os.WriteFile(filepath.Join(prefix, "system.reg"), []byte("WINE REGISTRY"), 0o644)
			},
		},
	}
	sup := NewSupervisor(runner, nil, nil, nil)
	inited, err := sup.InitPrefix(context.Background(), SessionConfig{
		WinePrefixDir:  prefix,
		WineRuntimeDir: filepath.Join(t.TempDir(), "wine"),
	}, nil)
	if err != nil {
		t.Fatalf("expected benign exec.ErrWaitDelay after exit 0 + system.reg to succeed, got: %v", err)
	}
	if !inited {
		t.Fatalf("expected inited=true")
	}

	// Case 2: non-zero exit code + exec.ErrWaitDelay -> MUST fail
	prefixFail := t.TempDir()
	runnerFail := &fakeWaitDelayRunner{
		proc: &fakeWaitDelayProcess{
			exitCode: 1,
			hasState: true,
			waitErr:  exec.ErrWaitDelay,
			onWait: func() {
				_ = os.WriteFile(filepath.Join(prefixFail, "system.reg"), []byte("WINE REGISTRY"), 0o644)
				_ = os.WriteFile(filepath.Join(prefixFail, ".update-timestamp"), []byte("1"), 0o644)
			},
		},
	}
	supFail := NewSupervisor(runnerFail, nil, nil, nil)
	if _, err := supFail.InitPrefix(context.Background(), SessionConfig{
		WinePrefixDir:  prefixFail,
		WineRuntimeDir: filepath.Join(t.TempDir(), "wine"),
	}, nil); err == nil {
		t.Fatalf("expected non-zero exit code with exec.ErrWaitDelay to fail")
	}

	// Case 3: exit code 0 + exec.ErrWaitDelay but NO system.reg/.update-timestamp -> MUST fail
	prefixEmpty := t.TempDir()
	runnerEmpty := &fakeWaitDelayRunner{
		proc: &fakeWaitDelayProcess{
			exitCode: 0,
			hasState: true,
			waitErr:  exec.ErrWaitDelay,
		},
	}
	supEmpty := NewSupervisor(runnerEmpty, nil, nil, nil)
	if _, err := supEmpty.InitPrefix(context.Background(), SessionConfig{
		WinePrefixDir:  prefixEmpty,
		WineRuntimeDir: filepath.Join(t.TempDir(), "wine"),
	}, nil); err == nil {
		t.Fatalf("expected exec.ErrWaitDelay without system.reg or .update-timestamp to fail")
	}
}

func TestBuildBionicEnvDefaultHODLLAndExtraEnvOverride(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix")

	builtDefault, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "hodll-default",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		GPU: GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv default failed: %v", err)
	}
	if builtDefault.EnvMap["HODLL"] != "libwow64fex.dll" {
		t.Fatalf("expected default HODLL=libwow64fex.dll, got %q", builtDefault.EnvMap["HODLL"])
	}
	if builtDefault.EnvMap["HODLL64"] != "libarm64ecfex.dll" {
		t.Fatalf("expected default HODLL64=libarm64ecfex.dll, got %q", builtDefault.EnvMap["HODLL64"])
	}

	builtOverride, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "hodll-override",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			ExtraEnv: map[string]string{
				"HODLL":   "custom_fex32.dll",
				"HODLL64": "custom_fex64.dll",
			},
		},
		GPU: GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv override failed: %v", err)
	}
	if builtOverride.EnvMap["HODLL"] != "custom_fex32.dll" {
		t.Fatalf("expected overridden HODLL=custom_fex32.dll, got %q", builtOverride.EnvMap["HODLL"])
	}
	if builtOverride.EnvMap["HODLL64"] != "custom_fex64.dll" {
		t.Fatalf("expected overridden HODLL64=custom_fex64.dll, got %q", builtOverride.EnvMap["HODLL64"])
	}
}

func TestMountFEXDLLsRecursiveAndIdempotent(t *testing.T) {
	root := t.TempDir()
	fexDir := filepath.Join(root, "deps_fex")
	prefixDir := filepath.Join(root, "wineprefix_bionic")
	wineDir := filepath.Join(root, "bionic_wine")

	arm64SrcDir := filepath.Join(fexDir, "lib", "wine", "aarch64-windows")
	wow64SrcDir := filepath.Join(fexDir, "system32")
	if err := os.MkdirAll(arm64SrcDir, 0o755); err != nil {
		t.Fatalf("mkdir arm64 src: %v", err)
	}
	if err := os.MkdirAll(wow64SrcDir, 0o755); err != nil {
		t.Fatalf("mkdir wow64 src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(arm64SrcDir, "libarm64ecfex.dll"), []byte("MZ-ARM64EC-FEX"), 0o644); err != nil {
		t.Fatalf("write libarm64ecfex.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wow64SrcDir, "libwow64fex.dll"), []byte("MZ-WOW64-FEX"), 0o644); err != nil {
		t.Fatalf("write libwow64fex.dll: %v", err)
	}

	report1, err := MountFEXDLLs(fexDir, prefixDir, wineDir)
	if err != nil {
		t.Fatalf("MountFEXDLLs first pass failed: %v", err)
	}
	if len(report1.MountedDLLs) != 2 {
		t.Fatalf("expected 2 mounted FEX DLLs, got %v", report1.MountedDLLs)
	}
	if report1.CopiedCount != 4 || report1.SkippedCount != 0 {
		t.Fatalf("expected 4 copies (2 into system32 + 2 into wineDir/lib/wine/aarch64-windows), got copied=%d skipped=%d",
			report1.CopiedCount, report1.SkippedCount)
	}
	if len(report1.ECSha8) != 8 || len(report1.WowSha8) != 8 {
		t.Fatalf("expected 8-char ecSha8 and wowSha8, got ecSha8=%q wowSha8=%q", report1.ECSha8, report1.WowSha8)
	}
	for _, dst := range []string{
		filepath.Join(prefixDir, "drive_c", "windows", "system32", "libarm64ecfex.dll"),
		filepath.Join(prefixDir, "drive_c", "windows", "system32", "libwow64fex.dll"),
		filepath.Join(wineDir, "lib", "wine", "aarch64-windows", "libarm64ecfex.dll"),
		filepath.Join(wineDir, "lib", "wine", "aarch64-windows", "libwow64fex.dll"),
	} {
		if _, err := os.Stat(dst); err != nil {
			t.Fatalf("expected mounted FEX DLL at %s, err=%v", dst, err)
		}
	}

	// Seed a FEX JIT cache directory under drive_c/users/root/AppData/Local/fex-emu
	fexCacheDir := filepath.Join(prefixDir, "drive_c", "users", "root", "AppData", "Local", "fex-emu")
	if err := os.MkdirAll(fexCacheDir, 0o755); err != nil {
		t.Fatalf("mkdir fex-emu cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fexCacheDir, "jit.cache"), []byte("stale-cache"), 0o644); err != nil {
		t.Fatalf("write jit.cache: %v", err)
	}

	// Second pass must be idempotent (0 copies, 4 skips) and MUST NOT wipe cache when nothing changed
	report2, err := MountFEXDLLs(fexDir, prefixDir, wineDir)
	if err != nil {
		t.Fatalf("MountFEXDLLs second pass failed: %v", err)
	}
	if report2.CopiedCount != 0 || report2.SkippedCount != 4 || report2.CacheCleared {
		t.Fatalf("expected idempotent second pass (copied=0 skipped=4 cacheCleared=false), got copied=%d skipped=%d cacheCleared=%v",
			report2.CopiedCount, report2.SkippedCount, report2.CacheCleared)
	}
	if _, err := os.Stat(fexCacheDir); err != nil {
		t.Fatalf("expected fex-emu cache to remain when no DLLs changed, err=%v", err)
	}

	// Third pass: replace source with new FEXCore payload (different size & hash) + add unixlib .so -> MUST force overwrite, chmod 0755 & clear fex-emu cache
	if err := os.WriteFile(filepath.Join(arm64SrcDir, "libarm64ecfex.dll"), []byte("MZ-NEW-FEXCORE-2611.1-ARM64EC"), 0o644); err != nil {
		t.Fatalf("overwrite arm64ec src: %v", err)
	}
	unixSrcDir := filepath.Join(fexDir, "aarch64-unix")
	if err := os.MkdirAll(unixSrcDir, 0o755); err != nil {
		t.Fatalf("mkdir unix src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unixSrcDir, "libarm64ecfex.so"), []byte("\x7fELF-ARM64EC-SO"), 0o644); err != nil {
		t.Fatalf("write libarm64ecfex.so: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unixSrcDir, "libwow64fex.so"), []byte("\x7fELF-WOW64-SO"), 0o644); err != nil {
		t.Fatalf("write libwow64fex.so: %v", err)
	}

	report3, err := MountFEXDLLs(fexDir, prefixDir, wineDir)
	if err != nil {
		t.Fatalf("MountFEXDLLs third pass failed: %v", err)
	}
	if report3.CopiedCount != 4 || !report3.CacheCleared {
		t.Fatalf("expected 4 copies and cacheCleared=true, got copied=%d skipped=%d cacheCleared=%v",
			report3.CopiedCount, report3.SkippedCount, report3.CacheCleared)
	}
	if _, err := os.Stat(fexCacheDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale fex-emu cache dir to be cleared when FEX DLLs updated, err=%v", err)
	}
	if len(report3.MountedUnixLibs) != 2 {
		t.Fatalf("expected 2 mounted unixlibs, got %v", report3.MountedUnixLibs)
	}
	updatedSys32, err := os.ReadFile(filepath.Join(prefixDir, "drive_c", "windows", "system32", "libarm64ecfex.dll"))
	if err != nil || string(updatedSys32) != "MZ-NEW-FEXCORE-2611.1-ARM64EC" {
		t.Fatalf("expected stale system32 DLL to be overwritten, got %q err=%v", string(updatedSys32), err)
	}
	if runtime.GOOS != "windows" {
		for _, so := range []string{"libarm64ecfex.so", "libwow64fex.so"} {
			soPath := filepath.Join(wineDir, "lib", "wine", "aarch64-unix", so)
			info, statErr := os.Stat(soPath)
			if statErr != nil {
				t.Fatalf("expected mounted unixlib at %s, err=%v", soPath, statErr)
			}
			if info.Mode().Perm()&0o111 == 0 {
				t.Fatalf("expected unixlib %s to be executable (0755), got %o", soPath, info.Mode().Perm())
			}
		}
	}
}

func TestEnsureFEXRegistryAppendUpdateAndIdempotent(t *testing.T) {
	prefix := t.TempDir()
	regPath := filepath.Join(prefix, "system.reg")

	// 1. Seed minimal system.reg with existing amd64 section pointing to stale dll, missing x86 section
	initial := "WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n\n[Software\\\\Microsoft\\\\Wow64\\\\amd64] 1700000000\n#time=1db000000000000\n@=\"old_stale.dll\"\n"
	if err := os.WriteFile(regPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}

	changed, err := EnsureFEXRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureFEXRegistry first call failed: %v", err)
	}
	if !changed {
		t.Fatalf("expected EnsureFEXRegistry to modify system.reg")
	}

	contentBytes, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read updated system.reg: %v", err)
	}
	content := string(contentBytes)
	if strings.Contains(content, "old_stale.dll") {
		t.Fatalf("expected stale amd64 value to be replaced, got:\n%s", content)
	}
	if !strings.Contains(content, `@="libarm64ecfex.dll"`) {
		t.Fatalf("expected @=\"libarm64ecfex.dll\" in system.reg, got:\n%s", content)
	}
	if !strings.Contains(content, `[Software\\Microsoft\\Wow64\\x86]`) || !strings.Contains(content, `@="libwow64fex.dll"`) {
		t.Fatalf("expected x86 section with @=\"libwow64fex.dll\" in system.reg, got:\n%s", content)
	}

	// 2. Second call must be idempotent (changed=false)
	changed2, err := EnsureFEXRegistry(prefix)
	if err != nil {
		t.Fatalf("EnsureFEXRegistry second call failed: %v", err)
	}
	if changed2 {
		t.Fatalf("expected second EnsureFEXRegistry call to be idempotent (changed=false)")
	}
}

func TestInspectTargetExecutablePEMachineAndSiblingMods(t *testing.T) {
	gameDir := t.TempDir()

	writeSyntheticPE := func(path string, machine uint16) {
		buf := make([]byte, 0x100)
		buf[0] = 'M'
		buf[1] = 'Z'
		buf[0x3C] = 0x80 // e_lfanew = 0x80
		buf[0x80] = 'P'
		buf[0x81] = 'E'
		buf[0x84] = byte(machine & 0xFF)
		buf[0x85] = byte(machine >> 8)
		if err := os.WriteFile(path, buf, 0o644); err != nil {
			t.Fatalf("write synthetic PE %s: %v", path, err)
		}
	}

	exe64 := filepath.Join(gameDir, "AliceInCradle.exe")
	writeSyntheticPE(exe64, 0x8664)
	if err := os.WriteFile(filepath.Join(gameDir, "winhttp.dll"), []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write winhttp.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(gameDir, "doorstop_config.ini"), []byte("[General]"), 0o644); err != nil {
		t.Fatalf("write doorstop_config.ini: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(gameDir, "BepInEx"), 0o755); err != nil {
		t.Fatalf("mkdir BepInEx: %v", err)
	}

	rep64 := InspectTargetExecutable(exe64, gameDir)
	if rep64.Machine != "AMD64/0x8664" {
		t.Fatalf("expected AMD64/0x8664, got %q", rep64.Machine)
	}
	if rep64.SizeBytes != 0x100 {
		t.Fatalf("expected SizeBytes=256, got %d", rep64.SizeBytes)
	}
	if !rep64.HasWinhttpDLL || !rep64.HasDoorstopIni || !rep64.HasBepInExDir {
		t.Fatalf("expected winhttp/doorstop/BepInEx all true, got %+v", rep64)
	}

	exe32 := filepath.Join(t.TempDir(), "game32.exe")
	writeSyntheticPE(exe32, 0x014c)
	rep32 := InspectTargetExecutable(exe32, "")
	if rep32.Machine != "i386/0x014c" {
		t.Fatalf("expected i386/0x014c, got %q", rep32.Machine)
	}
	if rep32.HasWinhttpDLL || rep32.HasDoorstopIni || rep32.HasBepInExDir {
		t.Fatalf("expected no mod files in clean dir, got %+v", rep32)
	}
}

func TestFilterCrashLogcatLinesCapsAndMatches(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("01-01 00:00:00.000 I/ActivityManager: unrelated info\n")
	sb.WriteString("01-01 00:00:00.001 F/libc: Fatal signal 11 (SIGSEGV), code 1 (SEGV_MAPERR)\n")
	sb.WriteString("01-01 00:00:00.002 F/DEBUG: backtrace:\n")
	sb.WriteString("01-01 00:00:00.003 F/DEBUG:   #00 pc 0000000000123456 ntdll.so\n")
	for i := 0; i < 60; i++ {
		sb.WriteString("01-01 00:00:00.010 F/DEBUG:   #01 pc 0000000000222222 libarm64ecfex.dll\n")
	}

	got := filterCrashLogcatLines(sb.String(), 40)
	if len(got) != 40 {
		t.Fatalf("expected capped 40 lines, got %d", len(got))
	}
	if !strings.Contains(got[0], "Fatal signal 11") {
		t.Fatalf("expected first matched line to be Fatal signal, got %q", got[0])
	}
}

func TestLogcatBinaryPathIsAbsoluteToAvoidSeccompLookPath(t *testing.T) {
	if !strings.HasPrefix(defaultLogcatBinaryPath, "/") || defaultLogcatBinaryPath != "/system/bin/logcat" {
		t.Fatalf("expected absolute /system/bin/logcat to bypass exec.LookPath faccessat2 SIGSYS, got %q", defaultLogcatBinaryPath)
	}
}

type fakeSeqRunner struct {
	procs []ManagedProcess
	idx   int
}

func (r *fakeSeqRunner) Start(_ context.Context, _ CommandSpec) (ManagedProcess, error) {
	p := r.procs[r.idx]
	if r.idx < len(r.procs)-1 {
		r.idx++
	}
	return p, nil
}

func TestLaunchTreatsBenignGameProcWaitDelayExitZeroAsSuccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test targets Unix/Android Bionic host")
	}

	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix_bionic")
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(prefixDir, 0o755); err != nil {
		t.Fatalf("mkdir prefix: %v", err)
	}
	if err := os.MkdirAll(gameDir, 0o755); err != nil {
		t.Fatalf("mkdir game: %v", err)
	}
	// Mark prefix converged so Launch skips wineboot
	if err := os.WriteFile(filepath.Join(prefixDir, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write .update-timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, "system.reg"), []byte("WINE REGISTRY"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}

	// Process 0 = wineserver, Process 1 = gameProc (exit 0 + exec.ErrWaitDelay)
	runner := &fakeSeqRunner{
		procs: []ManagedProcess{
			&fakeWaitDelayProcess{exitCode: 0, hasState: true, waitErr: nil},
			&fakeWaitDelayProcess{exitCode: 0, hasState: true, waitErr: exec.ErrWaitDelay},
		},
	}
	sup := NewSupervisor(runner, nil, nil, nil)
	res, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "game-waitdelay-ok",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: "winecfg",
	}, nil)
	if err != nil {
		t.Fatalf("expected benign gameProc exec.ErrWaitDelay with exit 0 to succeed, got: %v", err)
	}
	if res == nil || res.ExitCode != 0 {
		t.Fatalf("expected ExitCode=0, got res=%+v", res)
	}

	// Non-zero exit code + exec.ErrWaitDelay MUST still fail
	runnerFail := &fakeSeqRunner{
		procs: []ManagedProcess{
			&fakeWaitDelayProcess{exitCode: 0, hasState: true, waitErr: nil},
			&fakeWaitDelayProcess{exitCode: 1, hasState: true, waitErr: exec.ErrWaitDelay},
		},
	}
	supFail := NewSupervisor(runnerFail, nil, nil, nil)
	if _, err := supFail.Launch(context.Background(), SessionConfig{
		SessionID:      "game-waitdelay-fail",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: "winecfg",
	}, nil); err == nil {
		t.Fatalf("expected non-zero gameProc exit with exec.ErrWaitDelay to fail")
	}
}
