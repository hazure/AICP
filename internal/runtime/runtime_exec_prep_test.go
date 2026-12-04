package runtime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPrepareRuntimeExecutablesRepairsChmodSymlinkAndResolvesPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission and symlink repair targets Unix/Android Bionic host")
	}

	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	binDir := filepath.Join(wineDir, "bin")
	libDir := filepath.Join(wineDir, "lib")
	unixLibDir := filepath.Join(libDir, "wine", "aarch64-unix")
	box64Dir := filepath.Join(root, "box64")
	box64BinDir := filepath.Join(box64Dir, "bin")
	dacDir := filepath.Join(root, "dac_layer")

	for _, d := range []string{binDir, unixLibDir, box64BinDir, dacDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	wineserverPath := filepath.Join(binDir, "wineserver")
	unixWinePath := filepath.Join(unixLibDir, "wine")
	unixNtdllPath := filepath.Join(unixLibDir, "ntdll.so")
	libWinePath := filepath.Join(libDir, "libwine.so.1")
	box64BinPath := filepath.Join(box64BinDir, "box64")
	wowBox64DllPath := filepath.Join(box64Dir, "wowbox64.dll")
	dacLibPath := filepath.Join(dacDir, "libaicl_dac.so")

	for _, f := range []string{wineserverPath, unixWinePath, unixNtdllPath, libWinePath, box64BinPath, dacLibPath} {
		if err := os.WriteFile(f, []byte("\x7fELF-stub"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}
	if err := os.WriteFile(wowBox64DllPath, []byte("MZ-wowbox64"), 0o644); err != nil {
		t.Fatalf("write wowbox64.dll: %v", err)
	}

	// Seed a broken bin/wine symlink to verify self-healing.
	binWinePath := filepath.Join(binDir, "wine")
	if err := os.Symlink("/nonexistent/broken/wine", binWinePath); err != nil {
		t.Fatalf("seed broken bin/wine symlink: %v", err)
	}

	rep := PrepareRuntimeExecutables(SessionConfig{
		WineRuntimeDir: wineDir,
		Box64Dir:       box64Dir,
		DACLayerDir:    dacDir,
	})

	if rep.WineServerPath != wineserverPath {
		t.Fatalf("expected WineServerPath=%q, got %q", wineserverPath, rep.WineServerPath)
	}
	if rep.WineLoaderPath != binWinePath {
		t.Fatalf("expected WineLoaderPath=%q, got %q", binWinePath, rep.WineLoaderPath)
	}
	if len(rep.RepairedSymlinks) != 1 {
		t.Fatalf("expected 1 repaired symlink for bin/wine, got %+v", rep.RepairedSymlinks)
	}
	if rep.ChmodFixedCount < 5 {
		t.Fatalf("expected at least 5 chmod repairs, got %d (warnings=%v)", rep.ChmodFixedCount, rep.Warnings)
	}

	for _, mustExec := range []string{wineserverPath, binWinePath, unixWinePath, unixNtdllPath, libWinePath, box64BinPath, dacLibPath} {
		info, err := os.Stat(mustExec)
		if err != nil {
			t.Fatalf("stat %s: %v", mustExec, err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected %s to have execute bit set, got mode %o", mustExec, info.Mode().Perm())
		}
	}

	dllInfo, err := os.Stat(wowBox64DllPath)
	if err != nil {
		t.Fatalf("stat wowbox64.dll: %v", err)
	}
	if dllInfo.Mode().Perm()&0o111 != 0 {
		t.Fatalf("expected PE dll wowbox64.dll to remain non-executable, got %o", dllInfo.Mode().Perm())
	}
}

func TestSupervisorLaunchRecoversFromNonExecutableWineserverAndMissingBinWine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("real shell subprocess test targets Unix/Android Bionic host")
	}

	root, err := os.MkdirTemp("", "aicr-execprep")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wineDir := filepath.Join(root, "deps", "bionic_wine")
	binDir := filepath.Join(wineDir, "bin")
	unixLibDir := filepath.Join(wineDir, "lib", "wine", "aarch64-unix")
	prefixDir := filepath.Join(root, "wineprefix_bionic")
	gameDir := filepath.Join(root, "game")
	for _, d := range []string{binDir, unixLibDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	exePath := filepath.Join(gameDir, "AliceInCradle.exe")
	if err := os.WriteFile(exePath, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	argsRecordFile := filepath.Join(root, "game_args.txt")
	wsScript := "#!/bin/sh\nif [ \"$1\" = \"-k\" ]; then exit 0; fi\nwhile true; do sleep 1; done\n"
	wineScript := "#!/bin/sh\nif [ \"$1\" = \"wineboot\" ]; then\n  touch \"$WINEPREFIX/.update-timestamp\" \"$WINEPREFIX/system.reg\"\n  exit 0\nfi\nprintf '%s\\n' \"$*\" > \"" + argsRecordFile + "\"\nexit 0\n"

	// Intentionally write wineserver and lib/wine/aarch64-unix/wine WITHOUT +x (0644),
	// and omit bin/wine completely to reproduce the real Android failure mode.
	if err := os.WriteFile(filepath.Join(binDir, "wineserver"), []byte(wsScript), 0o644); err != nil {
		t.Fatalf("write non-exec wineserver: %v", err)
	}
	if err := os.WriteFile(filepath.Join(unixLibDir, "wine"), []byte(wineScript), 0o644); err != nil {
		t.Fatalf("write non-exec unix wine: %v", err)
	}

	var stdout, stderr bytes.Buffer
	sup := NewSupervisor(OSCommandRunner{}, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.GracePeriod = 200 * time.Millisecond

	res, launchErr := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "exec-prep-recover",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
		GameArgs:       []string{"--windowed", "--safe"},
	}, map[string]string{"PATH": os.Getenv("PATH")})
	if launchErr != nil {
		t.Fatalf("Supervisor.Launch should auto-repair permissions and succeed, got err=%v\nstderr:\n%s", launchErr, stderr.String())
	}
	if res == nil || res.ExitCode != 0 {
		t.Fatalf("expected exitCode 0, got %+v", res)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected pure stdout in --json mode, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "[BIONIC][EXEC_PREP]") {
		t.Fatalf("expected [BIONIC][EXEC_PREP] diagnostic log on stderr, got:\n%s", stderr.String())
	}
	recordedArgs, err := os.ReadFile(argsRecordFile)
	if err != nil {
		t.Fatalf("read recorded game args: %v", err)
	}
	if !strings.Contains(string(recordedArgs), "--windowed --safe") {
		t.Fatalf("expected GameArgs forwarded to wine, got %q", string(recordedArgs))
	}
}

func TestBuildBox64EnvVulkanDACLayerOrderingAndLegacyAliases(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	box64Dir := filepath.Join(root, "box64")
	dacDir := filepath.Join(root, "dac_layer")
	shimDir := filepath.Join(root, "vk_shim")
	turnipICD := filepath.Join(wineDir, "etc", "vulkan", "icd.d", "freedreno_icd.aarch64.json")

	for _, d := range []string{
		filepath.Join(wineDir, "bin"),
		filepath.Join(wineDir, "lib", "wine", "i386-windows"),
		filepath.Join(box64Dir, "bin"),
		filepath.Join(box64Dir, "lib"),
		dacDir,
		shimDir,
		filepath.Dir(turnipICD),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Verify etc/vulkan/icd.d candidate is recognized by DefaultGpuProbeOptions.
	gpuOpts := DefaultGpuProbeOptions(wineDir)
	foundEtcICD := false
	for _, cand := range gpuOpts.TurnipICDCandidates {
		if cand == turnipICD {
			foundEtcICD = true
			break
		}
	}
	if !foundEtcICD {
		t.Fatalf("expected DefaultGpuProbeOptions to include %s, got %v", turnipICD, gpuOpts.TurnipICDCandidates)
	}

	built, err := BuildBox64Env(Box64EnvOptions{
		Session: SessionConfig{
			SessionID:      "vk-dac-order",
			DisplayBackend: DisplayBackendAHBDAC,
			DACLayerDir:    dacDir,
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			Box64Dir:       box64Dir,
			ExtraEnv: map[string]string{
				"BOX64_BIGBLOCK":  "0",
				"BOX64_STRONGMEM": "2",
			},
		},
		GPU: GpuProbeResult{
			DriverKind: GpuDriverBionicTurnip,
			ICDPath:    turnipICD,
		},
		VulkanShimDir:  shimDir,
		WineLoaderPath: filepath.Join(wineDir, "lib", "wine", "aarch64-unix", "wine"),
		WineServerPath: filepath.Join(wineDir, "bin", "wineserver"),
	})
	if err != nil {
		t.Fatalf("BuildBox64Env failed: %v", err)
	}

	ldParts := strings.Split(built.EnvMap["LD_LIBRARY_PATH"], string(os.PathListSeparator))
	if len(ldParts) == 0 || ldParts[0] != filepath.Clean(shimDir) {
		t.Fatalf("expected VulkanShimDir first in LD_LIBRARY_PATH, got %q", built.EnvMap["LD_LIBRARY_PATH"])
	}
	if !strings.Contains(built.EnvMap["LD_LIBRARY_PATH"], filepath.Clean(dacDir)) {
		t.Fatalf("expected DACLayerDir %q in LD_LIBRARY_PATH=%q", dacDir, built.EnvMap["LD_LIBRARY_PATH"])
	}
	if built.EnvMap["VK_ADD_LAYER_PATH"] != filepath.Clean(dacDir) || built.EnvMap[EnvVKLayerPath] != filepath.Clean(dacDir) {
		t.Fatalf("expected VK_LAYER_PATH and VK_ADD_LAYER_PATH to equal %q, got layer=%q add=%q",
			dacDir, built.EnvMap[EnvVKLayerPath], built.EnvMap["VK_ADD_LAYER_PATH"])
	}
	if built.EnvMap["VK_ICD_FILENAMES"] != turnipICD || built.EnvMap["VK_DRIVER_FILES"] != turnipICD {
		t.Fatalf("expected both VK_ICD_FILENAMES and VK_DRIVER_FILES set to %q, got icd=%q driver=%q",
			turnipICD, built.EnvMap["VK_ICD_FILENAMES"], built.EnvMap["VK_DRIVER_FILES"])
	}
	if built.EnvMap["WINELOADER"] != filepath.Join(wineDir, "lib", "wine", "aarch64-unix", "wine") {
		t.Fatalf("expected custom resolved WINELOADER honored, got %q", built.EnvMap["WINELOADER"])
	}
	if !strings.Contains(built.EnvMap["WINEDLLPATH"], filepath.Join(wineDir, "lib", "wine", "i386-windows")) {
		t.Fatalf("expected optional i386-windows in WINEDLLPATH=%q", built.EnvMap["WINEDLLPATH"])
	}
	if built.EnvMap["BOX64_DYNAREC_BIGBLOCK"] != "0" || built.EnvMap["BOX64_DYNAREC_STRONGMEM"] != "2" {
		t.Fatalf("expected legacy BOX64_BIGBLOCK/BOX64_STRONGMEM bridged to canonical vars, got bigblock=%q strongmem=%q",
			built.EnvMap["BOX64_DYNAREC_BIGBLOCK"], built.EnvMap["BOX64_DYNAREC_STRONGMEM"])
	}

	// Verify system Vulkan clears both VK_ICD_FILENAMES and VK_DRIVER_FILES.
	builtSys, err := BuildBox64Env(Box64EnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		BaseEnv: map[string]string{
			"VK_ICD_FILENAMES": "/stale/icd.json",
			"VK_DRIVER_FILES":  "/stale/icd.json",
		},
		GPU: GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
	})
	if err != nil {
		t.Fatalf("BuildBox64Env system vulkan failed: %v", err)
	}
	if _, ok := builtSys.EnvMap["VK_ICD_FILENAMES"]; ok {
		t.Fatalf("expected VK_ICD_FILENAMES cleared for android-system-vulkan")
	}
	if _, ok := builtSys.EnvMap["VK_DRIVER_FILES"]; ok {
		t.Fatalf("expected VK_DRIVER_FILES cleared for android-system-vulkan")
	}

	// Verify BuildComponentLayoutDescriptor uses canonical Box64 env keys.
	desc, err := BuildComponentLayoutDescriptor("")
	if err != nil {
		t.Fatalf("BuildComponentLayoutDescriptor failed: %v", err)
	}
	seenBigBlock := false
	seenStrongMem := false
	for _, g := range desc.Settings.Groups {
		for _, item := range g.Items {
			switch item.EnvKey {
			case "BOX64_BIGBLOCK", "BOX64_STRONGMEM":
				t.Fatalf("layout descriptor still uses non-canonical Box64 env key %q", item.EnvKey)
			case "BOX64_DYNAREC_BIGBLOCK":
				seenBigBlock = true
			case "BOX64_DYNAREC_STRONGMEM":
				seenStrongMem = true
			}
		}
	}
	if !seenBigBlock || !seenStrongMem {
		t.Fatalf("expected canonical BOX64_DYNAREC_BIGBLOCK and BOX64_DYNAREC_STRONGMEM in layout descriptor")
	}
}

func TestEnsureWritableTempDirWaylandChmodAndDiagnoseExecError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX tmp/wayland/mount tests target Unix/Android host")
	}

	root := t.TempDir()
	// Create a regular file as bogus candidate so MkdirAll fails and fallback triggers.
	blockerFile := filepath.Join(root, "not_a_dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	fallbackTmp := filepath.Join(root, "prefix", "tmp")
	resolved, usedFallback, err := EnsureWritableTempDir(blockerFile, fallbackTmp)
	if err != nil {
		t.Fatalf("EnsureWritableTempDir fallback failed: %v", err)
	}
	if !usedFallback || resolved != fallbackTmp {
		t.Fatalf("expected fallback to %q, got resolved=%q usedFallback=%v", fallbackTmp, resolved, usedFallback)
	}

	// Pre-create XDG dir with loose 0755 permissions and verify StartWaylandStub tightens to 0700.
	sockBase, err := os.MkdirTemp("", "wlperm")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockBase) })
	xdgDir := filepath.Join(sockBase, "xdg")
	if err := os.MkdirAll(xdgDir, 0o755); err != nil {
		t.Fatalf("mkdir xdg: %v", err)
	}
	if err := os.Chmod(xdgDir, 0o755); err != nil {
		t.Fatalf("chmod xdg 0755: %v", err)
	}
	stub, err := StartWaylandStub(context.Background(), xdgDir, DefaultWaylandDisplayName, 1280, 720, nil)
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()
	info, err := os.Stat(xdgDir)
	if err != nil {
		t.Fatalf("stat xdgDir: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("expected XDG_RUNTIME_DIR tightened to 0700, got %o", info.Mode().Perm())
	}

	// Overly long socket path must return clear sun_path limit error before bind.
	tooLongDir := filepath.Join(sockBase, strings.Repeat("a", 110))
	if _, longErr := StartWaylandStub(context.Background(), tooLongDir, DefaultWaylandDisplayName, 1280, 720, nil); longErr == nil || !strings.Contains(longErr.Error(), "sun_path") {
		t.Fatalf("expected sun_path length error, got %v", longErr)
	}

	// Verify parseMountNoExec parses mount tables accurately.
	sampleMounts := strings.Join([]string{
		"/dev/block/dm-0 / ext4 ro,relatime 0 0",
		"/dev/block/userdata /data f2fs rw,seclabel,nosuid,nodev 0 0",
		"/dev/fuse /storage/emulated fuse rw,nosuid,nodev,noexec,noatime 0 0",
	}, "\n")
	if mp, noexec := parseMountNoExec("/storage/emulated/0/Android/data/pkg/files/bin/wineserver", strings.NewReader(sampleMounts)); mp != "/storage/emulated" || !noexec {
		t.Fatalf("expected /storage/emulated noexec=true, got mount=%q noexec=%v", mp, noexec)
	}
	if mp, noexec := parseMountNoExec("/data/user/0/pkg/files/deps/bionic_wine/bin/wineserver", strings.NewReader(sampleMounts)); mp != "/data" || noexec {
		t.Fatalf("expected /data noexec=false, got mount=%q noexec=%v", mp, noexec)
	}

	// Verify DiagnoseExecError highlights missing execute bit on non-executable file.
	nonExecBin := filepath.Join(root, "wineserver")
	if err := os.WriteFile(nonExecBin, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	if err := os.Chmod(nonExecBin, 0o644); err != nil {
		t.Fatalf("chmod stub 0644: %v", err)
	}
	diag := DiagnoseExecError(nonExecBin, os.ErrPermission)
	if !strings.Contains(diag, "mode=644") || !strings.Contains(diag, "missing_execute_bit") {
		t.Fatalf("unexpected exec permission diag: %q", diag)
	}
}
