package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSupervisorLaunchAbortsOnWaylandStubStartFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Wayland stub lifecycle test targets Unix/Android Bionic host")
	}

	t.Run("InjectedStubFailureAbortsBeforeStartingWine", func(t *testing.T) {
		root, err := os.MkdirTemp("", "wlfail")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })

		wineDir := filepath.Join(root, "bionic_wine")
		prefixDir := filepath.Join(root, "prefix")
		gameDir := filepath.Join(root, "game")
		for _, d := range []string{filepath.Join(wineDir, "bin"), gameDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}
		exePath := filepath.Join(gameDir, "stub.exe")
		if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
			t.Fatalf("write exe: %v", err)
		}

		var stdout, stderr bytes.Buffer
		runner := &fakeCommandRunner{}
		sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
		sup.WaylandStubStarter = func(_ context.Context, _, _ string, _, _ int, _ func(error)) (*WaylandStub, error) {
			return nil, errors.New("bind unix socket permission denied")
		}

		_, launchErr := sup.Launch(context.Background(), SessionConfig{
			SessionID:      "wl-fail-injected",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			GameRootDir:    gameDir,
			ExecutablePath: exePath,
		}, map[string]string{})
		if launchErr == nil {
			t.Fatalf("expected Launch to fail when Wayland stub fails to start")
		}
		if !strings.Contains(launchErr.Error(), "wayland stub") {
			t.Fatalf("expected wayland stub error, got: %v", launchErr)
		}
		if len(runner.commands) != 0 {
			t.Fatalf("expected zero wine/wineserver processes started when Wayland stub fails, got %d", len(runner.commands))
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected pure stdout in --json mode, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "[WAYLAND_STUB][ERROR]") {
			t.Fatalf("expected [WAYLAND_STUB][ERROR] diagnostic log on stderr, got:\n%s", stderr.String())
		}
	})

	t.Run("FilesystemBlockedRuntimeDirsAbortLaunch", func(t *testing.T) {
		root, err := os.MkdirTemp("", "wlblk")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })

		wineDir := filepath.Join(root, "bionic_wine")
		prefixDir := filepath.Join(root, "prefix")
		gameDir := filepath.Join(root, "game")
		for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, gameDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}
		// Block every non-sun_path fallback candidate with regular files so StartWaylandStub genuinely fails.
		for _, blocker := range []string{
			filepath.Join(prefixDir, ".xdg_runtime"),
			filepath.Join(root, ".wl"),
			filepath.Join(root, "wl"),
		} {
			if err := os.WriteFile(blocker, []byte("not-a-dir"), 0o644); err != nil {
				t.Fatalf("write blocker %s: %v", blocker, err)
			}
		}
		exePath := filepath.Join(gameDir, "stub.exe")
		if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
			t.Fatalf("write exe: %v", err)
		}

		var stdout, stderr bytes.Buffer
		runner := &fakeCommandRunner{}
		sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))

		_, launchErr := sup.Launch(context.Background(), SessionConfig{
			SessionID:         "wl-fail-fs",
			DisplaySocketPath: filepath.Join(root, "disp.sock"),
			WineRuntimeDir:    wineDir,
			WinePrefixDir:     prefixDir,
			GameRootDir:       gameDir,
			ExecutablePath:    exePath,
		}, map[string]string{})
		if launchErr == nil {
			t.Fatalf("expected Launch to abort when all Wayland runtime directories are blocked")
		}
		if len(runner.commands) != 0 {
			t.Fatalf("expected zero wine processes started, got %d", len(runner.commands))
		}
		if !strings.Contains(stderr.String(), "[WAYLAND_STUB][ERROR]") {
			t.Fatalf("expected [WAYLAND_STUB][ERROR] on stderr, got:\n%s", stderr.String())
		}
	})
}

type inspectingCommandRunner struct {
	mu                sync.Mutex
	wineserverUserReg string
	winebootUserReg   string
	winebootArialOK   bool
}

func (r *inspectingCommandRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 5150, waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	switch {
	case base == "wineserver":
		if len(spec.Args) > 0 && spec.Args[0] == "-k" {
			proc.waitCh <- nil
			return proc, nil
		}
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "user.reg"))
		r.mu.Lock()
		r.wineserverUserReg = string(raw)
		r.mu.Unlock()
	case len(spec.Args) > 0 && spec.Args[0] == "wineboot":
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "user.reg"))
		arialOK := hasRegularFontFile(filepath.Join(spec.Dir, "drive_c", "windows", "Fonts", "arial.ttf"))
		r.mu.Lock()
		r.winebootUserReg = string(raw)
		r.winebootArialOK = arialOK
		r.mu.Unlock()
		go func() {
			_ = os.WriteFile(filepath.Join(spec.Dir, ".update-timestamp"), []byte("12345\n"), 0o644)
			_ = os.WriteFile(filepath.Join(spec.Dir, "system.reg"), []byte("WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n"), 0o644)
			if spec.Stderr != nil {
				_, _ = io.WriteString(spec.Stderr, "wineboot done\n")
			}
			proc.waitCh <- nil
		}()
	default:
		go func() {
			proc.waitCh <- nil
		}()
	}
	return proc, nil
}

func TestEnsureWaylandDriverRegistryRunsBeforeInitPrefixAndFontsInjected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX/Wayland prefix lifecycle test targets Unix/Android Bionic host")
	}

	root, err := os.MkdirTemp("", "wlpre")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "deps", "bionic_wine")
	fontsSrcDir := filepath.Join(root, "deps", "fonts")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{filepath.Join(wineDir, "bin"), fontsSrcDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(fontsSrcDir, "LiberationSans-Regular.ttf"), []byte("FAKE-TTF-LIBERATION"), 0o644); err != nil {
		t.Fatalf("write font: %v", err)
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	var stdout, stderr bytes.Buffer
	runner := &inspectingCommandRunner{}
	sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.GracePeriod = 200 * time.Millisecond

	res, launchErr := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "wl-pre-init",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
	}, map[string]string{})
	if launchErr != nil {
		t.Fatalf("Launch failed: %v\nstderr:\n%s", launchErr, stderr.String())
	}
	if !res.PrefixInitialized {
		t.Fatalf("expected PrefixInitialized=true")
	}

	runner.mu.Lock()
	wsUserReg := runner.wineserverUserReg
	wbUserReg := runner.winebootUserReg
	wbArialOK := runner.winebootArialOK
	runner.mu.Unlock()

	for label, content := range map[string]string{
		"wineserver startup": wsUserReg,
		"wineboot -u":        wbUserReg,
	} {
		if !strings.Contains(content, `[Software\\Wine\\Drivers]`) || !strings.Contains(content, `"Graphics"="wayland"`) {
			t.Fatalf("expected user.reg to have [Software\\\\Wine\\\\Drivers] Graphics=wayland at %s, got:\n%s", label, content)
		}
	}
	if !wbArialOK {
		t.Fatalf("expected drive_c/windows/Fonts/arial.ttf to exist as a regular file before wineboot -u ran")
	}

	// Verify system.reg has [Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts] populated.
	sysRegBytes, err := os.ReadFile(filepath.Join(prefixDir, "system.reg"))
	if err != nil {
		t.Fatalf("read system.reg: %v", err)
	}
	sysReg := string(sysRegBytes)
	if !strings.Contains(sysReg, `[Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts]`) {
		t.Fatalf("expected Windows NT CurrentVersion Fonts section in system.reg, got:\n%s", sysReg)
	}
	if !strings.Contains(sysReg, `"Arial (TrueType)"="arial.ttf"`) ||
		!strings.Contains(sysReg, `"Liberation Sans (TrueType)"="LiberationSans-Regular.ttf"`) {
		t.Fatalf("expected Arial and Liberation Sans entries in system.reg, got:\n%s", sysReg)
	}

	// Also verify direct InitPrefix writes Wayland driver registry before wineboot starts.
	directPrefix := filepath.Join(root, "direct_prefix")
	directRunner := &inspectingCommandRunner{}
	directSup := NewSupervisor(directRunner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	inited, initErr := directSup.InitPrefix(context.Background(), SessionConfig{
		WineRuntimeDir: wineDir,
		WinePrefixDir:  directPrefix,
	}, nil)
	if initErr != nil || !inited {
		t.Fatalf("direct InitPrefix failed: inited=%v err=%v", inited, initErr)
	}
	if !strings.Contains(directRunner.winebootUserReg, `[Software\\Wine\\Drivers]`) ||
		!strings.Contains(directRunner.winebootUserReg, `"Graphics"="wayland"`) {
		t.Fatalf("expected direct InitPrefix to populate user.reg before wineboot, got:\n%s", directRunner.winebootUserReg)
	}
}

func TestBuildBionicEnvFreeTypeCheckWarningsAndDetection(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	wineLibDir := filepath.Join(wineDir, "lib")
	prefixDir := filepath.Join(root, "prefix")
	extraLibsDir := filepath.Join(root, "extra_libs")
	box64LibDir := filepath.Join(root, "box64", "lib")
	for _, d := range []string{wineLibDir, extraLibsDir, box64LibDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	hasFreeTypeWarning := func(warnings []string) bool {
		for _, w := range warnings {
			if strings.Contains(w, "libfreetype.so") && strings.Contains(w, "libfreetype.so.6") {
				return true
			}
		}
		return false
	}

	// 1. Missing FreeType -> FreeTypeFound=false and explicit warning emitted.
	builtMissing, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		ExtraLibsDir: extraLibsDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv missing freetype failed: %v", err)
	}
	if builtMissing.FreeTypeFound || builtMissing.FreeTypePath != "" {
		t.Fatalf("expected FreeTypeFound=false when missing, got found=%v path=%q", builtMissing.FreeTypeFound, builtMissing.FreeTypePath)
	}
	if !hasFreeTypeWarning(builtMissing.Warnings) {
		t.Fatalf("expected explicit FreeType warning in Warnings, got: %v", builtMissing.Warnings)
	}

	// 2. Broken symlink must NOT satisfy FreeType check.
	if runtime.GOOS != "windows" {
		brokenLink := filepath.Join(wineLibDir, "libfreetype.so.6")
		if err := os.Symlink("/nonexistent/libfreetype.so.6", brokenLink); err != nil {
			t.Fatalf("symlink broken freetype: %v", err)
		}
		builtBroken, err := BuildBionicEnv(BionicEnvOptions{
			Session: SessionConfig{
				WineRuntimeDir: wineDir,
				WinePrefixDir:  prefixDir,
			},
		})
		if err != nil {
			t.Fatalf("BuildBionicEnv broken symlink failed: %v", err)
		}
		if builtBroken.FreeTypeFound || !hasFreeTypeWarning(builtBroken.Warnings) {
			t.Fatalf("broken libfreetype.so.6 symlink must fail check, got found=%v warnings=%v", builtBroken.FreeTypeFound, builtBroken.Warnings)
		}
		_ = os.Remove(brokenLink)
	}

	// 3. Valid libfreetype.so in extra_libs satisfies check with zero FreeType warnings.
	extraFT := filepath.Join(extraLibsDir, "libfreetype.so")
	if err := os.WriteFile(extraFT, []byte("\x7fELF-ft"), 0o755); err != nil {
		t.Fatalf("write extra libfreetype.so: %v", err)
	}
	builtExtra, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		ExtraLibsDir: extraLibsDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv extra_libs freetype failed: %v", err)
	}
	if !builtExtra.FreeTypeFound || builtExtra.FreeTypePath != extraFT {
		t.Fatalf("expected FreeType found at %q, got found=%v path=%q", extraFT, builtExtra.FreeTypeFound, builtExtra.FreeTypePath)
	}
	if hasFreeTypeWarning(builtExtra.Warnings) {
		t.Fatalf("expected no FreeType warning when present, got: %v", builtExtra.Warnings)
	}
	_ = os.Remove(extraFT)

	// 4. Valid libfreetype.so.6 in bionic_wine/lib satisfies check.
	wineFT := filepath.Join(wineLibDir, "libfreetype.so.6")
	if err := os.WriteFile(wineFT, []byte("\x7fELF-ft6"), 0o755); err != nil {
		t.Fatalf("write bionic_wine libfreetype.so.6: %v", err)
	}
	builtWine, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv wine lib freetype failed: %v", err)
	}
	if !builtWine.FreeTypeFound || builtWine.FreeTypePath != wineFT {
		t.Fatalf("expected FreeType found at %q, got found=%v path=%q", wineFT, builtWine.FreeTypeFound, builtWine.FreeTypePath)
	}
	if hasFreeTypeWarning(builtWine.Warnings) {
		t.Fatalf("expected no FreeType warning when bionic_wine/lib/libfreetype.so.6 exists, got: %v", builtWine.Warnings)
	}
	_ = os.Remove(wineFT)

	// 5. BuildBox64Env detects libfreetype.so.6 inside box64/lib and clears the warning.
	boxFT := filepath.Join(box64LibDir, "libfreetype.so.6")
	if err := os.WriteFile(boxFT, []byte("\x7fELF-boxft"), 0o755); err != nil {
		t.Fatalf("write box64 libfreetype.so.6: %v", err)
	}
	builtBox, err := BuildBox64Env(Box64EnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			Box64Dir:       filepath.Join(root, "box64"),
		},
	})
	if err != nil {
		t.Fatalf("BuildBox64Env box64 freetype failed: %v", err)
	}
	if !builtBox.FreeTypeFound || builtBox.FreeTypePath != boxFT {
		t.Fatalf("expected FreeType found at %q via Box64Dir, got found=%v path=%q", boxFT, builtBox.FreeTypeFound, builtBox.FreeTypePath)
	}
	if hasFreeTypeWarning(builtBox.Warnings) {
		t.Fatalf("expected stale FreeType warning cleared when found in Box64Dir, got: %v", builtBox.Warnings)
	}
}

func TestSupervisorLaunchFreeTypeStartupValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bionic runtime launch validation test targets Unix/Android host")
	}

	root, err := os.MkdirTemp("", "ftval")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "bionic_wine")
	unixLibDir := filepath.Join(wineDir, "lib", "wine", "aarch64-unix")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{filepath.Join(wineDir, "bin"), unixLibDir, prefixDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	// Populate a shared library in aarch64-unix to simulate a real Bionic Wine runtime tree.
	if err := os.WriteFile(filepath.Join(unixLibDir, "win32u.so"), []byte("\x7fELF-win32u"), 0o755); err != nil {
		t.Fatalf("write win32u.so: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	cfg := SessionConfig{
		SessionID:      "ft-check",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
	}

	// 1. Populated Wine runtime missing FreeType -> MUST abort Launch with clear error & diag log.
	var stdout1, stderr1 bytes.Buffer
	runner1 := &fakeCommandRunner{}
	sup1 := NewSupervisor(runner1, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout1, &stderr1, true))
	_, err = sup1.Launch(context.Background(), cfg, map[string]string{})
	if err == nil {
		t.Fatalf("expected Launch to abort when populated Wine runtime is missing FreeType")
	}
	if !strings.Contains(err.Error(), "libfreetype.so") {
		t.Fatalf("expected FreeType reason in error, got: %v", err)
	}
	if !strings.Contains(stderr1.String(), "[BIONIC][FREETYPE][ERROR]") {
		t.Fatalf("expected [BIONIC][FREETYPE][ERROR] diagnostic log on stderr, got:\n%s", stderr1.String())
	}
	if len(runner1.commands) != 0 {
		t.Fatalf("expected zero processes started when FreeType check aborts launch, got %d", len(runner1.commands))
	}

	// 2. Explicit AICR_REQUIRE_FREETYPE=0 relaxes abort but still preserves warning log.
	var stdout2, stderr2 bytes.Buffer
	runner2 := &fakeCommandRunner{}
	sup2 := NewSupervisor(runner2, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout2, &stderr2, true))
	sup2.GracePeriod = 200 * time.Millisecond
	cfgRelaxed := cfg
	cfgRelaxed.ExtraEnv = map[string]string{EnvRequireFreeType: "0"}
	if _, err := sup2.Launch(context.Background(), cfgRelaxed, map[string]string{}); err != nil {
		t.Fatalf("expected Launch with AICR_REQUIRE_FREETYPE=0 to proceed, got: %v", err)
	}
	if !strings.Contains(stderr2.String(), "[BIONIC][FREETYPE][WARN]") {
		t.Fatalf("expected [BIONIC][FREETYPE][WARN] diagnostic log when relaxed, got:\n%s", stderr2.String())
	}

	// 3. Adding bionic_wine/lib/libfreetype.so.6 allows Launch to succeed strictly.
	ftPath := filepath.Join(wineDir, "lib", "libfreetype.so.6")
	if err := os.WriteFile(ftPath, []byte("\x7fELF-freetype"), 0o755); err != nil {
		t.Fatalf("write libfreetype.so.6: %v", err)
	}
	var stdout3, stderr3 bytes.Buffer
	runner3 := &fakeCommandRunner{}
	sup3 := NewSupervisor(runner3, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout3, &stderr3, true))
	sup3.GracePeriod = 200 * time.Millisecond
	sup3.RequireFreeType = true
	if _, err := sup3.Launch(context.Background(), cfg, map[string]string{}); err != nil {
		t.Fatalf("expected Launch to succeed with libfreetype.so.6 present, got: %v\nstderr:\n%s", err, stderr3.String())
	}
	if !strings.Contains(stderr3.String(), "[BIONIC][FREETYPE] found="+ftPath) {
		t.Fatalf("expected [BIONIC][FREETYPE] found log, got:\n%s", stderr3.String())
	}
}

func TestInjectWineFontsAndEnsureWineFontsRegistry(t *testing.T) {
	root := t.TempDir()
	prefixDir := filepath.Join(root, "prefix")
	fontsSrc := filepath.Join(root, "deps_fonts")
	if err := os.MkdirAll(fontsSrc, 0o755); err != nil {
		t.Fatalf("mkdir fontsSrc: %v", err)
	}
	liberationPayload := []byte("TTF-DATA-LIBERATION-SANS-REGULAR")
	notoPayload := []byte("TTF-DATA-NOTO-SANS-REGULAR")
	if err := os.WriteFile(filepath.Join(fontsSrc, "LiberationSans-Regular.ttf"), liberationPayload, 0o644); err != nil {
		t.Fatalf("write LiberationSans-Regular.ttf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fontsSrc, "NotoSans-Regular.ttf"), notoPayload, 0o644); err != nil {
		t.Fatalf("write NotoSans-Regular.ttf: %v", err)
	}

	// Seed broken symlinks inside drive_c/windows/Fonts to confirm EnsureWinePrefixLayout
	// and InjectWineFonts remove broken links and materialize real files.
	fontsDst := filepath.Join(prefixDir, "drive_c", "windows", "Fonts")
	if err := os.MkdirAll(fontsDst, 0o755); err != nil {
		t.Fatalf("mkdir fontsDst: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("/nonexistent/broken-arial.ttf", filepath.Join(fontsDst, "arial.ttf")); err != nil {
			t.Fatalf("seed broken arial symlink: %v", err)
		}
		if err := os.Symlink("/nonexistent/broken-other.ttf", filepath.Join(fontsDst, "stale.ttf")); err != nil {
			t.Fatalf("seed broken stale symlink: %v", err)
		}
	}

	if err := EnsureWinePrefixLayout(prefixDir); err != nil {
		t.Fatalf("EnsureWinePrefixLayout failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Lstat(filepath.Join(fontsDst, "stale.ttf")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected broken stale.ttf symlink to be removed, err=%v", err)
		}
	}

	rep1, err := InjectWineFonts(prefixDir, []string{fontsSrc})
	if err != nil {
		t.Fatalf("InjectWineFonts failed: %v", err)
	}
	if rep1.ArialMappedFrom != "LiberationSans-Regular.ttf" {
		t.Fatalf("expected ArialMappedFrom=LiberationSans-Regular.ttf, got %q", rep1.ArialMappedFrom)
	}
	arialPath := filepath.Join(fontsDst, "arial.ttf")
	if !hasRegularFontFile(arialPath) {
		t.Fatalf("expected drive_c/windows/Fonts/arial.ttf to be a non-empty regular file (not symlink)")
	}
	arialBytes, err := os.ReadFile(arialPath)
	if err != nil || string(arialBytes) != string(liberationPayload) {
		t.Fatalf("unexpected arial.ttf content: %q err=%v", string(arialBytes), err)
	}
	if rep1.RegistryEntries["Arial (TrueType)"] != "arial.ttf" ||
		rep1.RegistryEntries["Liberation Sans (TrueType)"] != "LiberationSans-Regular.ttf" ||
		rep1.RegistryEntries["Noto Sans (TrueType)"] != "NotoSans-Regular.ttf" {
		t.Fatalf("unexpected font registry entries: %+v", rep1.RegistryEntries)
	}

	// Second InjectWineFonts call must be idempotent.
	rep2, err := InjectWineFonts(prefixDir, []string{fontsSrc})
	if err != nil {
		t.Fatalf("second InjectWineFonts failed: %v", err)
	}
	if len(rep2.InjectedFiles) != 0 {
		t.Fatalf("expected 0 newly copied files on second call, got %v", rep2.InjectedFiles)
	}

	// Seed existing system.reg with CRLF and another section, then write Fonts registry.
	sysRegPath := filepath.Join(prefixDir, "system.reg")
	initialReg := "WINE REGISTRY Version 2\r\n;; All keys relative to \\\\Machine\r\n\r\n[Software\\\\Other]\r\n\"Keep\"=\"Yes\"\r\n"
	if err := os.WriteFile(sysRegPath, []byte(initialReg), 0o640); err != nil {
		t.Fatalf("seed system.reg: %v", err)
	}

	changed1, err := EnsureWineFontsRegistry(prefixDir, rep1.RegistryEntries)
	if err != nil {
		t.Fatalf("EnsureWineFontsRegistry first call failed: %v", err)
	}
	if !changed1 {
		t.Fatalf("expected EnsureWineFontsRegistry first call changed=true")
	}
	rawReg, err := os.ReadFile(sysRegPath)
	if err != nil {
		t.Fatalf("read updated system.reg: %v", err)
	}
	regText := string(rawReg)
	if !strings.Contains(regText, "\r\n") {
		t.Fatalf("expected CRLF line endings preserved in system.reg")
	}
	for _, want := range []string{
		`[Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts]`,
		`"Arial (TrueType)"="arial.ttf"`,
		`"Liberation Sans (TrueType)"="LiberationSans-Regular.ttf"`,
		`"Noto Sans (TrueType)"="NotoSans-Regular.ttf"`,
		`"Keep"="Yes"`,
	} {
		if !strings.Contains(regText, want) {
			t.Fatalf("expected %q in system.reg, got:\n%s", want, regText)
		}
	}

	// Second EnsureWineFontsRegistry call must be idempotent.
	changed2, err := EnsureWineFontsRegistry(prefixDir, rep1.RegistryEntries)
	if err != nil {
		t.Fatalf("EnsureWineFontsRegistry second call failed: %v", err)
	}
	if changed2 {
		t.Fatalf("expected second EnsureWineFontsRegistry call changed=false")
	}
}

func TestDiscoverAndInjectFontsFollowsSymlinksAndGuardsCycles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink directory cycle test targets Unix/Android host")
	}

	root := t.TempDir()
	realFontsRoot := filepath.Join(root, "real_fonts")
	realNestedDir := filepath.Join(root, "external_noto_dir")
	for _, d := range []string{realFontsRoot, realNestedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	notoBytes := []byte("TTF-NOTO-VIA-SYMLINK")
	if err := os.WriteFile(filepath.Join(realNestedDir, "NotoSans-Regular.ttf"), notoBytes, 0o644); err != nil {
		t.Fatalf("write NotoSans-Regular.ttf: %v", err)
	}
	// Symlinked subdirectory inside realFontsRoot + cyclic symlink back to realFontsRoot.
	if err := os.Symlink(realNestedDir, filepath.Join(realFontsRoot, "linked_sub")); err != nil {
		t.Fatalf("symlink linked_sub: %v", err)
	}
	if err := os.Symlink(realFontsRoot, filepath.Join(realFontsRoot, "loop_self")); err != nil {
		t.Fatalf("symlink loop_self: %v", err)
	}
	if err := os.Symlink(realFontsRoot, filepath.Join(realNestedDir, "loop_parent")); err != nil {
		t.Fatalf("symlink loop_parent: %v", err)
	}

	// Symlinked root search directory pointing to realFontsRoot.
	symlinkRoot := filepath.Join(root, "fonts_symlink_root")
	if err := os.Symlink(realFontsRoot, symlinkRoot); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	prefixDir := filepath.Join(root, "prefix")
	rep, err := InjectWineFonts(prefixDir, []string{symlinkRoot})
	if err != nil {
		t.Fatalf("InjectWineFonts with symlink root & cycles failed: %v", err)
	}
	if rep.ArialMappedFrom != "NotoSans-Regular.ttf" {
		t.Fatalf("expected NotoSans-Regular.ttf discovered through symlink root/subdir, got ArialMappedFrom=%q warnings=%v", rep.ArialMappedFrom, rep.Warnings)
	}
	got, err := os.ReadFile(filepath.Join(prefixDir, "drive_c", "windows", "Fonts", "arial.ttf"))
	if err != nil || string(got) != string(notoBytes) {
		t.Fatalf("unexpected arial.ttf content: %q err=%v", string(got), err)
	}
}

func TestResolveFontSearchDirsCaseInsensitiveDirPriorityAndInitPrefixEnv(t *testing.T) {
	root := t.TempDir()
	highDir := filepath.Join(root, "high_priority_fonts")
	lowDir := filepath.Join(root, "low_priority_fonts")
	for _, d := range []string{highDir, lowDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// 1. Case-insensitive env lookup and deduplication in ResolveFontSearchDirs.
	primary, _ := ResolveFontSearchDirs(SessionConfig{
		WineRuntimeDir: filepath.Join(root, "deps", "bionic_wine"),
		WinePrefixDir:  filepath.Join(root, "prefix"),
		ExtraEnv: map[string]string{
			"aicl_fonts_dir": highDir + string(os.PathListSeparator) + highDir,
		},
	}, map[string]string{
		"Aicr_Fonts_Dir": lowDir,
	})
	if len(primary) < 2 || primary[0] != highDir || primary[1] != lowDir {
		t.Fatalf("expected [highDir, lowDir, ...], got %v", primary)
	}
	seenHigh := 0
	for _, p := range primary {
		if p == highDir {
			seenHigh++
		}
	}
	if seenHigh != 1 {
		t.Fatalf("expected highDir deduplicated to 1 occurrence, got %d in %v", seenHigh, primary)
	}

	// 2. Directory priority beats preferred filename order in lower-priority dirs:
	// highDir has NotoSans-Regular.ttf, lowDir has LiberationSans-Regular.ttf -> highDir MUST win.
	notoBytes := []byte("TTF-HIGH-PRIORITY-NOTO")
	libBytes := []byte("TTF-LOW-PRIORITY-LIBERATION")
	if err := os.WriteFile(filepath.Join(highDir, "NotoSans-Regular.ttf"), notoBytes, 0o644); err != nil {
		t.Fatalf("write highDir font: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lowDir, "LiberationSans-Regular.ttf"), libBytes, 0o644); err != nil {
		t.Fatalf("write lowDir font: %v", err)
	}

	prefixDir := filepath.Join(root, "prio_prefix")
	rep, err := InjectWineFonts(prefixDir, []string{highDir, lowDir})
	if err != nil {
		t.Fatalf("InjectWineFonts dir priority failed: %v", err)
	}
	if rep.ArialMappedFrom != "NotoSans-Regular.ttf" {
		t.Fatalf("expected higher-priority dir font NotoSans-Regular.ttf to win over lower-priority LiberationSans-Regular.ttf, got %q", rep.ArialMappedFrom)
	}
	gotArial, err := os.ReadFile(filepath.Join(prefixDir, "drive_c", "windows", "Fonts", "arial.ttf"))
	if err != nil || string(gotArial) != string(notoBytes) {
		t.Fatalf("expected arial.ttf from highDir, got %q err=%v", string(gotArial), err)
	}

	// 3. InitPrefix reads AICL_FONTS_DIR from its env []string parameter even when cfg.ExtraEnv is nil.
	initPrefixDir := filepath.Join(root, "init_env_prefix")
	if err := os.MkdirAll(initPrefixDir, 0o755); err != nil {
		t.Fatalf("mkdir initPrefixDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(initPrefixDir, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write timestamp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(initPrefixDir, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	sup := NewSupervisor(nil, nil, nil, nil)
	_, err = sup.InitPrefix(context.Background(), SessionConfig{
		WineRuntimeDir: filepath.Join(root, "empty_wine"),
		WinePrefixDir:  initPrefixDir,
	}, []string{"aicl_fonts_dir=" + highDir})
	if err != nil {
		t.Fatalf("InitPrefix with env slice font dir failed: %v", err)
	}
	gotInitArial, err := os.ReadFile(filepath.Join(initPrefixDir, "drive_c", "windows", "Fonts", "arial.ttf"))
	if err != nil || string(gotInitArial) != string(notoBytes) {
		t.Fatalf("expected InitPrefix to inject arial.ttf from env slice AICL_FONTS_DIR, got %q err=%v", string(gotInitArial), err)
	}
}

func TestInjectWineFontsArialCaseDedupeVariantsAndFallback(t *testing.T) {
	root := t.TempDir()

	// 1. Uppercase Arial.ttf & ARIALBD.TTF normalize to single lowercase arial.ttf & arialbd.ttf
	// without leaving duplicate case-variant files or skewing Injected/Skipped counts.
	srcUpper := filepath.Join(root, "src_upper")
	if err := os.MkdirAll(srcUpper, 0o755); err != nil {
		t.Fatalf("mkdir srcUpper: %v", err)
	}
	arialRegBytes := []byte("TTF-ARIAL-UPPER-REGULAR")
	arialBoldBytes := []byte("TTF-ARIAL-UPPER-BOLD")
	if err := os.WriteFile(filepath.Join(srcUpper, "Arial.ttf"), arialRegBytes, 0o644); err != nil {
		t.Fatalf("write Arial.ttf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcUpper, "ARIALBD.TTF"), arialBoldBytes, 0o644); err != nil {
		t.Fatalf("write ARIALBD.TTF: %v", err)
	}

	prefixUpper := filepath.Join(root, "prefix_upper")
	fontsDstUpper := filepath.Join(prefixUpper, "drive_c", "windows", "Fonts")
	if err := os.MkdirAll(fontsDstUpper, 0o755); err != nil {
		t.Fatalf("mkdir fontsDstUpper: %v", err)
	}
	// Seed a stale uppercase Arial.ttf in destination to verify cleanup/deduplication.
	if err := os.WriteFile(filepath.Join(fontsDstUpper, "Arial.ttf"), []byte("STALE"), 0o644); err != nil {
		t.Fatalf("seed stale Arial.ttf: %v", err)
	}

	rep1, err := InjectWineFonts(prefixUpper, []string{srcUpper})
	if err != nil {
		t.Fatalf("InjectWineFonts uppercase Arial failed: %v", err)
	}
	if len(rep1.InjectedFiles) != 4 || len(rep1.SkippedFiles) != 0 {
		t.Fatalf("expected 4 injected (arial/arialbd/ariali/arialbi) and 0 skipped, got injected=%v skipped=%v",
			rep1.InjectedFiles, rep1.SkippedFiles)
	}
	entries, err := os.ReadDir(fontsDstUpper)
	if err != nil {
		t.Fatalf("readdir fontsDstUpper: %v", err)
	}
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		names[e.Name()] = true
	}
	if names["Arial.ttf"] || names["ARIALBD.TTF"] {
		t.Fatalf("expected uppercase duplicates removed, found entries=%v", names)
	}
	for _, want := range []string{"arial.ttf", "arialbd.ttf", "ariali.ttf", "arialbi.ttf"} {
		if !names[want] {
			t.Fatalf("expected canonical %s in Fonts dir, got %v", want, names)
		}
	}
	// Idempotent second call must report 0 injected and 4 skipped.
	rep2, err := InjectWineFonts(prefixUpper, []string{srcUpper})
	if err != nil {
		t.Fatalf("second InjectWineFonts uppercase Arial failed: %v", err)
	}
	if len(rep2.InjectedFiles) != 0 || len(rep2.SkippedFiles) != 4 {
		t.Fatalf("expected 0 injected and 4 skipped on idempotent run, got injected=%v skipped=%v",
			rep2.InjectedFiles, rep2.SkippedFiles)
	}

	// 2. LiberationSans full style family maps cleanly to Arial Regular/Bold/Italic/BoldItalic.
	srcLib := filepath.Join(root, "src_liberation")
	if err := os.MkdirAll(srcLib, 0o755); err != nil {
		t.Fatalf("mkdir srcLib: %v", err)
	}
	variantPayloads := map[string][]byte{
		"LiberationSans-Regular.ttf":    []byte("TTF-LIB-REG"),
		"LiberationSans-Bold.ttf":       []byte("TTF-LIB-BOLD"),
		"LiberationSans-Italic.ttf":     []byte("TTF-LIB-ITALIC"),
		"LiberationSans-BoldItalic.ttf": []byte("TTF-LIB-BOLDITALIC"),
	}
	for name, data := range variantPayloads {
		if err := os.WriteFile(filepath.Join(srcLib, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	prefixLib := filepath.Join(root, "prefix_lib")
	repLib, err := InjectWineFontsWithFallback(prefixLib, []string{filepath.Join(root, "empty_primary")}, []string{srcLib})
	if err != nil {
		t.Fatalf("InjectWineFontsWithFallback failed: %v", err)
	}
	wantMapping := map[string]string{
		"arial.ttf":   "LiberationSans-Regular.ttf",
		"arialbd.ttf": "LiberationSans-Bold.ttf",
		"ariali.ttf":  "LiberationSans-Italic.ttf",
		"arialbi.ttf": "LiberationSans-BoldItalic.ttf",
	}
	for dstName, srcName := range wantMapping {
		gotBytes, readErr := os.ReadFile(filepath.Join(prefixLib, "drive_c", "windows", "Fonts", dstName))
		if readErr != nil || string(gotBytes) != string(variantPayloads[srcName]) {
			t.Fatalf("expected %s to match %s, got %q err=%v", dstName, srcName, string(gotBytes), readErr)
		}
	}
	for _, wantRegKey := range []string{
		"Arial (TrueType)",
		"Arial Bold (TrueType)",
		"Arial Italic (TrueType)",
		"Arial Bold Italic (TrueType)",
	} {
		if repLib.RegistryEntries[wantRegKey] == "" {
			t.Fatalf("missing expected Arial variant registry entry %q in %+v", wantRegKey, repLib.RegistryEntries)
		}
	}
}

type preWineserverSystemRegRunner struct {
	mu                  sync.Mutex
	wineserverSystemReg string
}

func (r *preWineserverSystemRegRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 7171, waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	if base == "wineserver" {
		if len(spec.Args) > 0 && spec.Args[0] == "-k" {
			proc.waitCh <- nil
			return proc, nil
		}
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "system.reg"))
		r.mu.Lock()
		r.wineserverSystemReg = string(raw)
		r.mu.Unlock()
		return proc, nil
	}
	go func() {
		proc.waitCh <- nil
	}()
	return proc, nil
}

func TestWineFontsRegistryPreWineserverTimingEscapingAndCoexistence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX/Wayland supervisor timing test targets Unix/Android host")
	}

	root, err := os.MkdirTemp("", "fntreg")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "bionic_wine")
	fontsSrc := filepath.Join(root, "fonts_src")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{filepath.Join(wineDir, "bin"), fontsSrc, prefixDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(fontsSrc, "LiberationSans-Regular.ttf"), []byte("TTF-PRE-WS"), 0o644); err != nil {
		t.Fatalf("write font: %v", err)
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	// Pre-seed converged prefix with existing system.reg (perm 0640) lacking Fonts section.
	sysRegPath := filepath.Join(prefixDir, "system.reg")
	if err := os.WriteFile(filepath.Join(prefixDir, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write timestamp: %v", err)
	}
	if err := os.WriteFile(sysRegPath, []byte("WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n"), 0o640); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}
	if err := os.Chmod(sysRegPath, 0o640); err != nil {
		t.Fatalf("chmod system.reg 0640: %v", err)
	}

	var stdout, stderr bytes.Buffer
	runner := &preWineserverSystemRegRunner{}
	sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.GracePeriod = 200 * time.Millisecond

	if _, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "fonts-pre-ws",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		AudioDriver:    AudioDriverALSA,
		ExtraEnv: map[string]string{
			EnvFontsDir: fontsSrc,
		},
	}, map[string]string{}); err != nil {
		t.Fatalf("Launch failed: %v\nstderr:\n%s", err, stderr.String())
	}

	// 1. Verify Fonts section was ALREADY written into system.reg BEFORE wineserver started.
	runner.mu.Lock()
	wsSysReg := runner.wineserverSystemReg
	runner.mu.Unlock()
	if !strings.Contains(wsSysReg, `[Software\\Microsoft\\Windows NT\\CurrentVersion\\Fonts]`) ||
		!strings.Contains(wsSysReg, `"Arial (TrueType)"="arial.ttf"`) {
		t.Fatalf("expected system.reg to contain Fonts section before wineserver started, got:\n%s", wsSysReg)
	}

	// 2. Verify coexistence with Box64 (system.reg) and Wayland + Audio (user.reg), plus 0640 perm preserved.
	sysInfo, err := os.Stat(sysRegPath)
	if err != nil {
		t.Fatalf("stat system.reg: %v", err)
	}
	if sysInfo.Mode().Perm() != 0o640 {
		t.Fatalf("expected system.reg perm 0640 preserved, got %o", sysInfo.Mode().Perm())
	}
	finalSysReg, err := os.ReadFile(sysRegPath)
	if err != nil {
		t.Fatalf("read final system.reg: %v", err)
	}
	if !strings.Contains(string(finalSysReg), `[Software\\Microsoft\\Wow64\\x86]`) ||
		!strings.Contains(string(finalSysReg), `@="wowbox64.dll"`) ||
		!strings.Contains(string(finalSysReg), `"Arial (TrueType)"="arial.ttf"`) {
		t.Fatalf("expected Box64 and Fonts sections to coexist in system.reg, got:\n%s", string(finalSysReg))
	}
	finalUserReg, err := os.ReadFile(filepath.Join(prefixDir, "user.reg"))
	if err != nil {
		t.Fatalf("read final user.reg: %v", err)
	}
	if !strings.Contains(string(finalUserReg), `"Graphics"="wayland"`) ||
		!strings.Contains(string(finalUserReg), `"Audio"="alsa"`) {
		t.Fatalf("expected Wayland and Audio entries intact in user.reg, got:\n%s", string(finalUserReg))
	}

	// 3. Verify .reg string escaping for quotes and backslashes + idempotency.
	escPrefix := filepath.Join(root, "escape_prefix")
	specialEntries := map[string]string{
		`Custom "Quoted" \Font (TrueType)`: `sub\font"1".ttf`,
	}
	changed1, err := EnsureWineFontsRegistry(escPrefix, specialEntries)
	if err != nil || !changed1 {
		t.Fatalf("EnsureWineFontsRegistry special chars first call failed: changed=%v err=%v", changed1, err)
	}
	escBytes, err := os.ReadFile(filepath.Join(escPrefix, "system.reg"))
	if err != nil {
		t.Fatalf("read escaped system.reg: %v", err)
	}
	wantEscapedLine := `"Custom \"Quoted\" \\Font (TrueType)"="sub\\font\"1\".ttf"`
	if !strings.Contains(string(escBytes), wantEscapedLine) {
		t.Fatalf("expected escaped .reg line %s, got:\n%s", wantEscapedLine, string(escBytes))
	}
	changed2, err := EnsureWineFontsRegistry(escPrefix, specialEntries)
	if err != nil || changed2 {
		t.Fatalf("expected idempotent repeat on escaped .reg entry (changed=false), got changed=%v err=%v", changed2, err)
	}
}

func TestInjectWineFontsExcludesOldItalicNonLatinScriptFonts(t *testing.T) {
	root := t.TempDir()

	// Case 1: Simulated Android /system/fonts with NotoSansOldItalic-Regular.ttf alongside
	// real Latin sans-serif italic/bolditalic fonts.
	sysFonts1 := filepath.Join(root, "sysfonts_with_latin_italic")
	if err := os.MkdirAll(sysFonts1, 0o755); err != nil {
		t.Fatalf("mkdir sysFonts1: %v", err)
	}
	files1 := map[string][]byte{
		"NotoSansOldItalic-Regular.ttf": []byte("NON-LATIN-OLD-ITALIC"),
		"Old-Italic.ttf":                []byte("NON-LATIN-OLD-HYPHEN-ITALIC"),
		"Roboto-Regular.ttf":            []byte("TTF-ROBOTO-REG"),
		"NotoSerif-Italic.ttf":          []byte("TTF-NOTO-SERIF-ITALIC"),
		"SourceSansPro-Italic.ttf":      []byte("TTF-SOURCE-SANS-ITALIC"),
		"SourceSansPro-BoldItalic.ttf":  []byte("TTF-SOURCE-SANS-BOLDITALIC"),
	}
	for name, payload := range files1 {
		if err := os.WriteFile(filepath.Join(sysFonts1, name), payload, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	prefix1 := filepath.Join(root, "prefix1")
	rep1, err := InjectWineFonts(prefix1, []string{sysFonts1})
	if err != nil {
		t.Fatalf("InjectWineFonts case 1 failed: %v", err)
	}
	if rep1.ArialMappedFrom != "Roboto-Regular.ttf" {
		t.Fatalf("expected ArialMappedFrom=Roboto-Regular.ttf, got %q", rep1.ArialMappedFrom)
	}
	if rep1.ArialVariantSources["ariali.ttf"] != "SourceSansPro-Italic.ttf" {
		t.Fatalf("expected ariali.ttf mapped from SourceSansPro-Italic.ttf (never NotoSansOldItalic), got %q", rep1.ArialVariantSources["ariali.ttf"])
	}
	if rep1.ArialVariantSources["arialbi.ttf"] != "SourceSansPro-BoldItalic.ttf" {
		t.Fatalf("expected arialbi.ttf mapped from SourceSansPro-BoldItalic.ttf, got %q", rep1.ArialVariantSources["arialbi.ttf"])
	}
	gotItalic1, err := os.ReadFile(filepath.Join(prefix1, "drive_c", "windows", "Fonts", "ariali.ttf"))
	if err != nil || string(gotItalic1) != string(files1["SourceSansPro-Italic.ttf"]) {
		t.Fatalf("unexpected ariali.ttf payload: %q err=%v", string(gotItalic1), err)
	}

	// Case 2: Only NotoSansOldItalic-Regular.ttf + Old-Italic.ttf + Roboto-Regular.ttf exist
	// (no real Latin italic font) -> ariali.ttf MUST fall back to Roboto-Regular.ttf.
	sysFonts2 := filepath.Join(root, "sysfonts_only_olditalic")
	if err := os.MkdirAll(sysFonts2, 0o755); err != nil {
		t.Fatalf("mkdir sysFonts2: %v", err)
	}
	files2 := map[string][]byte{
		"NotoSansOldItalic-Regular.ttf": []byte("NON-LATIN-OLD-ITALIC"),
		"Old-Italic.ttf":                []byte("NON-LATIN-OLD-HYPHEN-ITALIC"),
		"Roboto-Regular.ttf":            []byte("TTF-ROBOTO-FALLBACK"),
	}
	for name, payload := range files2 {
		if err := os.WriteFile(filepath.Join(sysFonts2, name), payload, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	prefix2 := filepath.Join(root, "prefix2")
	rep2, err := InjectWineFonts(prefix2, []string{sysFonts2})
	if err != nil {
		t.Fatalf("InjectWineFonts case 2 failed: %v", err)
	}
	if rep2.ArialVariantSources["ariali.ttf"] != "Roboto-Regular.ttf" {
		t.Fatalf("expected ariali.ttf to fall back to Roboto-Regular.ttf instead of OldItalic, got %q", rep2.ArialVariantSources["ariali.ttf"])
	}
	gotItalic2, err := os.ReadFile(filepath.Join(prefix2, "drive_c", "windows", "Fonts", "ariali.ttf"))
	if err != nil || string(gotItalic2) != string(files2["Roboto-Regular.ttf"]) {
		t.Fatalf("expected Roboto-Regular.ttf fallback in ariali.ttf, got %q err=%v", string(gotItalic2), err)
	}

	// Case 3: Direct matcher checks.
	if isItalicStyleFontName("notosansolditalic-regular.ttf") || isItalicStyleFontName("old-italic.ttf") || isItalicStyleFontName("notocoloremoji-italic.ttf") {
		t.Fatalf("non-Latin/emoji fonts must not match isItalicStyleFontName")
	}
	if !isItalicStyleFontName("customsans-italic.ttf") || !isItalicStyleFontName("dejavusans-oblique.ttf") {
		t.Fatalf("standard italic/oblique fonts must match isItalicStyleFontName")
	}
	if !isBoldItalicStyleFontName("customsans-bolditalic.ttf") || !isBoldItalicStyleFontName("customsans-bold-oblique.ttf") {
		t.Fatalf("standard bold-italic/bold-oblique fonts must match isBoldItalicStyleFontName")
	}
}

func TestInjectWineFontsExcludesWineSymbolFontsAndFallsBackToLatin(t *testing.T) {
	root := t.TempDir()
	wineShareFonts := filepath.Join(root, "bionic_wine", "share", "wine", "fonts")
	sysFallback := filepath.Join(root, "sys_fonts")
	for _, d := range []string{wineShareFonts, sysFallback} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Symbol-only primary dir (marlett, wingding, webdings, symbol + case variants)
	symbolOnlyDir := filepath.Join(root, "symbol_only")
	if err := os.MkdirAll(symbolOnlyDir, 0o755); err != nil {
		t.Fatalf("mkdir symbolOnlyDir: %v", err)
	}
	for _, sym := range []string{"marlett.ttf", "Marlett.ttf", "WingDing2.ttf", "Webdings.ttf", "symbol.ttf"} {
		if err := os.WriteFile(filepath.Join(symbolOnlyDir, sym), []byte("SYMBOL-GLYPH"), 0o644); err != nil {
			t.Fatalf("write %s: %v", sym, err)
		}
	}
	robotoBytes := []byte("TTF-LATIN-ROBOTO")
	italicBytes := []byte("TTF-LATIN-SOURCESANS-ITALIC")
	if err := os.WriteFile(filepath.Join(sysFallback, "Roboto-Regular.ttf"), robotoBytes, 0o644); err != nil {
		t.Fatalf("write Roboto-Regular.ttf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sysFallback, "SourceSansPro-Italic.ttf"), italicBytes, 0o644); err != nil {
		t.Fatalf("write SourceSansPro-Italic.ttf: %v", err)
	}

	// 1. Symbol-only primary dir must NOT materialize marlett/wingding/webdings as arial.ttf,
	// and InjectWineFontsWithFallback must fall back to sysFallback Latin fonts.
	prefix := filepath.Join(root, "prefix")
	rep, err := InjectWineFontsWithFallback(prefix, []string{symbolOnlyDir}, []string{sysFallback})
	if err != nil {
		t.Fatalf("InjectWineFontsWithFallback failed: %v", err)
	}
	if rep.ArialMappedFrom != "Roboto-Regular.ttf" {
		t.Fatalf("expected fallback to Roboto-Regular.ttf instead of marlett/symbol fonts, got %q", rep.ArialMappedFrom)
	}
	if rep.ArialVariantSources["ariali.ttf"] != "SourceSansPro-Italic.ttf" {
		t.Fatalf("expected SourceSansPro-Italic.ttf for ariali.ttf, got %q", rep.ArialVariantSources["ariali.ttf"])
	}
	gotArial, err := os.ReadFile(filepath.Join(prefix, "drive_c", "windows", "Fonts", "arial.ttf"))
	if err != nil || string(gotArial) != string(robotoBytes) {
		t.Fatalf("unexpected arial.ttf content: %q err=%v", string(gotArial), err)
	}

	// 2. ResolveFontSearchDirs places share/wine/fonts in fallback AFTER system font dirs
	// so real Android /system/fonts takes precedence over Wine's bundled marlett/tahoma.
	primary, fallback := ResolveFontSearchDirs(SessionConfig{
		WineRuntimeDir: filepath.Join(root, "bionic_wine"),
		WinePrefixDir:  prefix,
	}, nil)
	for _, p := range primary {
		if p == wineShareFonts {
			t.Fatalf("share/wine/fonts must not sit in primary dirs ahead of /system/fonts: %v", primary)
		}
	}
	foundWineShareInFallback := false
	for _, f := range fallback {
		if f == wineShareFonts {
			foundWineShareInFallback = true
		}
	}
	if !foundWineShareInFallback {
		t.Fatalf("expected share/wine/fonts in fallback dirs, got %v", fallback)
	}
}

type box64TimingAndTeardownRunner struct {
	mu                  sync.Mutex
	wineserverSystemReg string
	wineserverKillCalls int
}

func (r *box64TimingAndTeardownRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 8181, waitCh: make(chan error, 1)}
	if filepath.Base(spec.Path) == "wineserver" {
		if len(spec.Args) > 0 && spec.Args[0] == "-k" {
			r.mu.Lock()
			r.wineserverKillCalls++
			r.mu.Unlock()
			proc.waitCh <- nil
			return proc, nil
		}
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "system.reg"))
		r.mu.Lock()
		r.wineserverSystemReg = string(raw)
		r.mu.Unlock()
		return proc, nil
	}
	go func() {
		proc.waitCh <- nil
	}()
	return proc, nil
}

func TestSupervisorPreWineserverBox64RegPrefixTimeoutAndTeardownKill(t *testing.T) {
	// 1. Default PrefixTimeout & AICR_PREFIX_TIMEOUT_SEC override.
	supDefault := NewSupervisor(nil, nil, nil, nil)
	if supDefault.PrefixTimeout != DefaultPrefixTimeout || DefaultPrefixTimeout < 60*time.Second {
		t.Fatalf("expected DefaultPrefixTimeout >= 60s, got %v", supDefault.PrefixTimeout)
	}
	if got := resolvePrefixTimeout(supDefault.PrefixTimeout, SessionConfig{
		ExtraEnv: map[string]string{"aicr_prefix_timeout_sec": "120"},
	}, nil); got != 120*time.Second {
		t.Fatalf("expected ExtraEnv AICR_PREFIX_TIMEOUT_SEC=120 -> 120s, got %v", got)
	}
	if got := resolvePrefixTimeout(supDefault.PrefixTimeout, SessionConfig{}, []string{"AICR_PREFIX_TIMEOUT_SEC=90"}); got != 90*time.Second {
		t.Fatalf("expected env slice AICR_PREFIX_TIMEOUT_SEC=90 -> 90s, got %v", got)
	}
	if got := resolvePrefixTimeout(0, SessionConfig{ExtraEnv: map[string]string{EnvPrefixTimeoutSec: "invalid"}}, nil); got != DefaultPrefixTimeout {
		t.Fatalf("expected invalid AICR_PREFIX_TIMEOUT_SEC to fall back to DefaultPrefixTimeout, got %v", got)
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX/Wayland supervisor timing test targets Unix/Android host")
	}

	// 2. Verify EnsureBox64Registry overwrites legacy libwow64fex.dll BEFORE wineserver starts
	// and teardown calls wineserver -k (total >= 2 wineserver -k invocations: pre-start + teardown).
	root, err := os.MkdirTemp("", "box64pre")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(prefixDir, ".update-timestamp"), []byte("1"), 0o644); err != nil {
		t.Fatalf("write timestamp: %v", err)
	}
	staleSysReg := "WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n\n[Software\\\\Microsoft\\\\Wow64\\\\x86] 1796401862\n#time=1dd840cda2871c6\n@=\"libwow64fex.dll\"\n"
	if err := os.WriteFile(filepath.Join(prefixDir, "system.reg"), []byte(staleSysReg), 0o644); err != nil {
		t.Fatalf("write system.reg: %v", err)
	}

	var stdout, stderr bytes.Buffer
	runner := &box64TimingAndTeardownRunner{}
	sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.GracePeriod = 200 * time.Millisecond

	if _, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "box64-pre-ws",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
	}, map[string]string{}); err != nil {
		t.Fatalf("Launch failed: %v\nstderr:\n%s", err, stderr.String())
	}

	runner.mu.Lock()
	wsSysReg := runner.wineserverSystemReg
	killCalls := runner.wineserverKillCalls
	runner.mu.Unlock()

	if !strings.Contains(wsSysReg, `@="wowbox64.dll"`) || strings.Contains(wsSysReg, "libwow64fex.dll") {
		t.Fatalf("expected system.reg updated to wowbox64.dll BEFORE wineserver started, got:\n%s", wsSysReg)
	}
	if killCalls < 2 {
		t.Fatalf("expected wineserver -k invoked on both pre-start cleanup and session teardown (>=2), got %d", killCalls)
	}
}

type coldBootFlushRunner struct {
	mu              sync.Mutex
	wsStarts        int
	wsKillCalls     int
	wsSysRegOnStart []string
	inMemSysReg     string
	prefixDir       string
}

func (r *coldBootFlushRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 6262, waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	switch {
	case base == "wineserver":
		if len(spec.Args) > 0 && spec.Args[0] == "-k" {
			r.mu.Lock()
			r.wsKillCalls++
			// Simulate wineserver flushing its in-memory system.reg hive to disk on shutdown.
			if r.inMemSysReg != "" {
				_ = os.WriteFile(filepath.Join(r.prefixDir, "system.reg"), []byte(r.inMemSysReg), 0o640)
			}
			r.mu.Unlock()
			proc.waitCh <- nil
			return proc, nil
		}
		raw, _ := os.ReadFile(filepath.Join(spec.Dir, "system.reg"))
		r.mu.Lock()
		r.wsStarts++
		r.wsSysRegOnStart = append(r.wsSysRegOnStart, string(raw))
		if len(raw) > 0 {
			r.inMemSysReg = string(raw)
		}
		r.mu.Unlock()
	case len(spec.Args) > 0 && spec.Args[0] == "wineboot":
		go func() {
			protonSysReg := "WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n\n[Software\\\\Microsoft\\\\Wow64\\\\x86] 1796401862\n#time=1dd840cda2871c6\n@=\"libwow64fex.dll\"\n"
			r.mu.Lock()
			r.inMemSysReg = protonSysReg
			r.mu.Unlock()
			_ = os.WriteFile(filepath.Join(spec.Dir, ".update-timestamp"), []byte("12345\n"), 0o644)
			_ = os.WriteFile(filepath.Join(spec.Dir, "system.reg"), []byte(protonSysReg), 0o640)
			proc.waitCh <- nil
		}()
	default:
		go func() {
			proc.waitCh <- nil
		}()
	}
	return proc, nil
}

func TestSupervisorColdBootFlushesWineserverBeforeBox64AndFontsRegistry(t *testing.T) {
	root, err := os.MkdirTemp("", "coldwsflush")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	fontSrcDir := filepath.Join(root, "fonts_src")
	for _, d := range []string{filepath.Join(wineDir, "bin"), gameDir, fontSrcDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(fontSrcDir, "Roboto-Regular.ttf"), []byte("FAKE_ROBOTO_TTF"), 0o644); err != nil {
		t.Fatalf("write font: %v", err)
	}
	exePath := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	var stdout, stderr bytes.Buffer
	runner := &coldBootFlushRunner{prefixDir: prefixDir}
	sup := NewSupervisor(runner, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.GracePeriod = 200 * time.Millisecond

	res, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "cold-ws-flush",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		ExtraEnv: map[string]string{
			EnvFontsDir: fontSrcDir,
		},
	}, map[string]string{})
	if err != nil {
		t.Fatalf("cold Launch failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if !res.PrefixInitialized {
		t.Fatalf("expected PrefixInitialized=true on cold launch")
	}

	runner.mu.Lock()
	wsStarts := runner.wsStarts
	wsStartsReg := append([]string(nil), runner.wsSysRegOnStart...)
	runner.mu.Unlock()

	if wsStarts != 2 {
		t.Fatalf("expected wineserver to restart once after cold InitPrefix (2 starts), got %d", wsStarts)
	}
	restartedReg := wsStartsReg[1]
	if !strings.Contains(restartedReg, `@="wowbox64.dll"`) || strings.Contains(restartedReg, "libwow64fex.dll") {
		t.Fatalf("expected restarted wineserver to load wowbox64.dll from system.reg, got:\n%s", restartedReg)
	}
	if !strings.Contains(restartedReg, `"Arial (TrueType)"="arial.ttf"`) {
		t.Fatalf("expected restarted wineserver to load injected Arial registry entry, got:\n%s", restartedReg)
	}

	// Verify final system.reg on disk after teardown still retains wowbox64.dll and Fonts.
	finalSysRegBytes, err := os.ReadFile(filepath.Join(prefixDir, "system.reg"))
	if err != nil {
		t.Fatalf("read final system.reg: %v", err)
	}
	finalSysReg := string(finalSysRegBytes)
	if !strings.Contains(finalSysReg, `@="wowbox64.dll"`) || strings.Contains(finalSysReg, "libwow64fex.dll") {
		t.Fatalf("final system.reg after cold launch lost wowbox64.dll:\n%s", finalSysReg)
	}
	if !strings.Contains(finalSysReg, `"Arial (TrueType)"="arial.ttf"`) {
		t.Fatalf("final system.reg after cold launch lost Arial font entry:\n%s", finalSysReg)
	}
}
