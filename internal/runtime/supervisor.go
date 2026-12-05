package runtime

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hazure/aicp/internal/version"
)

// CommandSpec describes a process launch request for CommandRunner.
type CommandSpec struct {
	Path   string
	Args   []string
	Dir    string
	Env    []string
	Stdout io.Writer
	Stderr io.Writer
}

// ManagedProcess represents a running OS or mocked child process.
type ManagedProcess interface {
	PID() int
	Wait() error
	Signal(sig os.Signal) error
	Kill() error
}

// CommandRunner abstracts process creation for testability.
type CommandRunner interface {
	Start(ctx context.Context, spec CommandSpec) (ManagedProcess, error)
}

// OSCommandRunner executes processes via os/exec.
type OSCommandRunner struct{}

// Start spawns the process using exec.CommandContext.
func (OSCommandRunner) Start(ctx context.Context, spec CommandSpec) (ManagedProcess, error) {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.WaitDelay = 500 * time.Millisecond
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &osManagedProcess{cmd: cmd}, nil
}

type osManagedProcess struct {
	cmd *exec.Cmd
}

func (p *osManagedProcess) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

type exitCodeProvider interface {
	ExitCode() (int, bool)
}

func (p *osManagedProcess) ExitCode() (int, bool) {
	if p.cmd == nil || p.cmd.ProcessState == nil {
		return -1, false
	}
	return p.cmd.ProcessState.ExitCode(), true
}

func (p *osManagedProcess) Wait() error { return p.cmd.Wait() }

func (p *osManagedProcess) Signal(sig os.Signal) error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Signal(sig)
}

func (p *osManagedProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

// DXVKMountReport summarizes idempotent DXVK DLL mounting into system32 and optional syswow64.
type DXVKMountReport struct {
	CopiedCount  int    `json:"copiedCount"`
	SkippedCount int    `json:"skippedCount"`
	System32Dir  string `json:"system32Dir"`
	SysWOW64Dir  string `json:"syswow64Dir,omitempty"`
}

// LaunchResult summarizes a completed or stopped Bionic Wine + Box64 runtime session.
type LaunchResult struct {
	SessionID         string                 `json:"sessionId"`
	ExitCode          int                    `json:"exitCode"`
	GPU               GpuProbeResult         `json:"gpu"`
	PrefixInitialized bool                   `json:"prefixInitialized"`
	Translator        string                 `json:"translator,omitempty"`
	ComponentVerify   *ComponentVerifyReport `json:"componentVerify,omitempty"`
	DXVK              DXVKMountReport        `json:"dxvk"`
	Box64             *Box64MountReport      `json:"box64,omitempty"`
	DisplaySocketPath string                 `json:"displaySocketPath,omitempty"`
	InputSocketPath   string                 `json:"inputSocketPath,omitempty"`
}

// Supervisor orchestrates Bionic Wine, wineserver, wineboot convergence, DXVK mounting,
// DAC IPC sockets, and dual-stream log capture.
type Supervisor struct {
	Runner             CommandRunner
	Probe              SystemProbe
	Registry           *Registry
	Emitter            *NDJSONEmitter
	DisplayHandler     FDMessageHandler
	InputBridgeWriter  io.Writer
	GracePeriod        time.Duration
	PrefixTimeout      time.Duration
	PrefixPollPeriod   time.Duration
	RequireFreeType    bool
	WaylandStubStarter func(ctx context.Context, runtimeDir, displayName string, width, height int, onErr func(error)) (*WaylandStub, error)

	wineserverPID    atomic.Int64
	diagMu           sync.Mutex
	queueDiagOnce    *sync.Once
	activeQueueTrace *QueueTraceCollector
	logFileMu        sync.Mutex
	activeLogFile    *os.File
}

const (
	// DefaultPrefixTimeout bounds cold wineboot -u prefix convergence on Android ARM64.
	DefaultPrefixTimeout = 75 * time.Second

	// EnvPrefixTimeoutSec optionally overrides Supervisor.PrefixTimeout in seconds.
	EnvPrefixTimeoutSec = "AICR_PREFIX_TIMEOUT_SEC"
)

// NewSupervisor creates a Supervisor with sensible defaults.
func NewSupervisor(runner CommandRunner, probe SystemProbe, registry *Registry, emitter *NDJSONEmitter) *Supervisor {
	if runner == nil {
		runner = OSCommandRunner{}
	}
	if probe == nil {
		probe = OSProbe{}
	}
	if registry == nil {
		registry = NewRegistry()
	}
	return &Supervisor{
		Runner:           runner,
		Probe:            probe,
		Registry:         registry,
		Emitter:          emitter,
		GracePeriod:      2 * time.Second,
		PrefixTimeout:    DefaultPrefixTimeout,
		PrefixPollPeriod: 100 * time.Millisecond,
	}
}

// EnsureWinePrefixLayout ensures `<prefix>/drive_c/windows/system32`, `<prefix>/drive_c/windows/Fonts`,
// `<prefix>/dosdevices/c:` (`../drive_c`), and `<prefix>/dosdevices/z:` (`/`) exist as real
// directories/symlinks, repairing any PRoot `--link2symlink` fake regular file or broken symlink.
func EnsureWinePrefixLayout(prefixDir string) error {
	cleaned := strings.TrimSpace(prefixDir)
	if cleaned == "" {
		return errors.New("winePrefixDir is required")
	}
	system32Dir := filepath.Join(cleaned, "drive_c", "windows", "system32")
	if err := os.MkdirAll(system32Dir, 0o755); err != nil {
		return fmt.Errorf("create drive_c/windows/system32: %w", err)
	}
	fontsDir := filepath.Join(cleaned, "drive_c", "windows", "Fonts")
	if err := os.MkdirAll(fontsDir, 0o755); err != nil {
		return fmt.Errorf("create drive_c/windows/Fonts: %w", err)
	}
	cleanupBrokenFontSymlinks(fontsDir)
	dosdevicesDir := filepath.Join(cleaned, "dosdevices")
	if err := os.MkdirAll(dosdevicesDir, 0o755); err != nil {
		return fmt.Errorf("create dosdevices dir: %w", err)
	}

	if err := ensureDosdeviceSymlink(filepath.Join(dosdevicesDir, "c:"), "../drive_c"); err != nil {
		return err
	}
	if err := ensureDosdeviceSymlink(filepath.Join(dosdevicesDir, "z:"), "/"); err != nil {
		return err
	}
	return nil
}

func ensureDosdeviceSymlink(linkPath, wantTarget string) error {
	needsRecreate := true
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if target, readErr := os.Readlink(linkPath); readErr == nil && target == wantTarget {
				if statInfo, statErr := os.Stat(linkPath); statErr == nil && statInfo.IsDir() {
					needsRecreate = false
				}
			}
		}
		if needsRecreate {
			if rmErr := os.RemoveAll(linkPath); rmErr != nil {
				return fmt.Errorf("remove invalid %s entry: %w", filepath.Base(linkPath), rmErr)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lstat %s: %w", filepath.Base(linkPath), err)
	}

	if needsRecreate {
		if err := os.Symlink(wantTarget, linkPath); err != nil {
			return fmt.Errorf("create %s symlink -> %s: %w", filepath.Base(linkPath), wantTarget, err)
		}
	}
	return nil
}

// InitPrefix ensures WinePrefixDir is initialized and converges on `.update-timestamp` + `system.reg`.
func (s *Supervisor) InitPrefix(ctx context.Context, cfg SessionConfig, env []string) (bool, error) {
	if strings.TrimSpace(cfg.WinePrefixDir) == "" {
		return false, errors.New("winePrefixDir is required")
	}
	if err := os.MkdirAll(cfg.WinePrefixDir, 0o755); err != nil {
		return false, fmt.Errorf("create wineprefix: %w", err)
	}
	if err := EnsureWinePrefixLayout(cfg.WinePrefixDir); err != nil {
		return false, fmt.Errorf("repair wineprefix layout: %w", err)
	}
	if WineHasWaylandDriver(cfg.WineRuntimeDir) {
		if wlRegChanged, wlRegErr := EnsureWaylandDriverRegistry(cfg.WinePrefixDir); wlRegErr != nil {
			s.logf("[WAYLAND][REG][ERROR] ensure Wayland graphics driver registry before wineboot failed: %v", wlRegErr)
			return false, fmt.Errorf("ensure wayland driver registry: %w", wlRegErr)
		} else if wlRegChanged {
			s.logf("[WAYLAND][REG] ensured [Software\\\\Wine\\\\Drivers] Graphics=wayland in user.reg before wineboot (changed=true)")
		}
	} else {
		s.logf("[WAYLAND][REG] skipped Graphics=wayland before wineboot: winewayland driver not present in %s", cfg.WineRuntimeDir)
	}
	primaryFonts, fallbackFonts := ResolveFontSearchDirs(cfg, extractFontEnvFromSlice(env))
	fontReport, fontErr := InjectWineFontsWithFallback(cfg.WinePrefixDir, primaryFonts, fallbackFonts)
	if fontErr != nil {
		s.logf("[BIONIC][FONTS][WARN] font injection during prefix prep failed: %v", fontErr)
	}
	if HasConvergedPrefix(cfg.WinePrefixDir) {
		if fontErr == nil {
			if regChanged, regErr := EnsureWineFontsRegistry(cfg.WinePrefixDir, fontReport.RegistryEntries); regErr != nil {
				s.logf("[BIONIC][FONTS][REG][WARN] ensure Windows Fonts registry failed: %v", regErr)
			} else if regChanged {
				s.logf("[BIONIC][FONTS][REG] ensured [Software\\\\Microsoft\\\\Windows NT\\\\CurrentVersion\\\\Fonts] entries=%d (changed=true)", len(fontReport.RegistryEntries))
			}
		}
		return false, nil
	}

	execPrep := PrepareRuntimeExecutables(cfg)
	for _, w := range execPrep.Warnings {
		s.logf("[BIONIC][EXEC_PREP][WARN] %s", w)
	}
	wineBin := execPrep.WineLoaderPath
	if strings.TrimSpace(wineBin) == "" {
		wineBin = filepath.Join(cfg.WineRuntimeDir, "bin", "wine")
	}
	bootCmdPath, bootCmdArgs := wrapWithBox64IfNeeded(execPrep, wineBin, []string{"wineboot", "-u"})
	bootEnv := AppendWinebootDebugChannels(env)
	bootOverrides := "mscoree,mshtml,winepulse.drv,winealsa.drv=d"
	if !WineHasWaylandDriver(cfg.WineRuntimeDir) {
		// Headless x86_64 Wine without winewayland.drv must disable winex11.drv during
		// cold wineboot -u so missing X11 libs do not trigger an explorer.exe desktop retry storm.
		bootOverrides = "mscoree,mshtml,winepulse.drv,winealsa.drv,winex11.drv=d"
	}
	bootEnv = upsertEnvVar(bootEnv, "WINEDLLOVERRIDES", bootOverrides)
	if tmpDir := extractEnvValue(bootEnv, "TMPDIR"); tmpDir != "" {
		if resolvedTmp, fallbackUsed, tmpErr := EnsureWritableTempDir(tmpDir, filepath.Join(cfg.WinePrefixDir, "tmp")); tmpErr == nil && fallbackUsed {
			bootEnv = upsertEnvVar(bootEnv, "TMPDIR", resolvedTmp)
		}
	}

	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	var streamWG sync.WaitGroup
	streamWG.Add(2)
	queueTrace := s.getActiveQueueTrace()
	if queueTrace == nil {
		queueTrace = NewQueueTraceCollector(extractEnvValue(bootEnv, "TMPDIR"), func(msg string) {
			s.logf("%s", msg)
		})
	}
	suppressor := NewRepeatedLineSuppressor(defaultRepeatedLineMaxForward)
	go s.streamLines("wineboot:out", outR, &streamWG)
	go s.streamLinesWithTrace("wineboot:err", errR, &streamWG, queueTrace, "cli", suppressor)

	proc, err := s.Runner.Start(ctx, CommandSpec{
		Path:   bootCmdPath,
		Args:   bootCmdArgs,
		Dir:    cfg.WinePrefixDir,
		Env:    bootEnv,
		Stdout: outW,
		Stderr: errW,
	})
	if err != nil {
		_ = outW.Close()
		_ = errW.Close()
		streamWG.Wait()
		if diag := DiagnoseExecError(wineBin, err); diag != "" {
			s.logf("[BIONIC][EXEC_DIAG] %s", diag)
			if errors.Is(err, os.ErrPermission) {
				return false, fmt.Errorf("start wineboot -u (%s): %w", diag, err)
			}
		}
		return false, fmt.Errorf("start wineboot -u: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitErr := proc.Wait()
		_ = outW.Close()
		_ = errW.Close()
		waitCh <- waitErr
	}()

	timeout := resolvePrefixTimeout(s.PrefixTimeout, cfg, bootEnv)
	poll := s.PrefixPollPeriod
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	var procErr error
	procExited := false

	for !HasConvergedPrefix(cfg.WinePrefixDir) {
		select {
		case <-ctx.Done():
			_ = s.terminateProcessWithWait(proc, waitCh)
			streamWG.Wait()
			return false, ctx.Err()
		case <-deadline.C:
			_ = s.terminateProcessWithWait(proc, waitCh)
			streamWG.Wait()
			return false, fmt.Errorf("wineboot -u timed out waiting for .update-timestamp and system.reg in %s", cfg.WinePrefixDir)
		case err := <-waitCh:
			procExited = true
			procErr = err
			if !HasConvergedPrefix(cfg.WinePrefixDir) {
				streamWG.Wait()
				if isBenignWinebootWaitDelay(proc, procErr, cfg.WinePrefixDir) {
					s.logf("[WINEBOOT] wineboot -u exited 0 with exec.ErrWaitDelay (background Wine services inherited stdio pipes); continuing")
					s.ensureFontsRegistryAfterInit(cfg.WinePrefixDir, fontReport, fontErr)
					return true, nil
				}
				if procErr != nil {
					return false, fmt.Errorf("wineboot -u failed before prefix convergence: %w", procErr)
				}
				return false, fmt.Errorf("wineboot -u exited without generating .update-timestamp and system.reg in %s", cfg.WinePrefixDir)
			}
		case <-ticker.C:
		}
	}

	if !procExited {
		select {
		case err := <-waitCh:
			procErr = err
		case <-ctx.Done():
			_ = s.terminateProcessWithWait(proc, waitCh)
			streamWG.Wait()
			return false, ctx.Err()
		}
	}
	streamWG.Wait()
	if procErr != nil {
		if isBenignWinebootWaitDelay(proc, procErr, cfg.WinePrefixDir) {
			s.logf("[WINEBOOT] wineboot -u exited 0 with exec.ErrWaitDelay (background Wine services inherited stdio pipes); continuing")
			s.ensureFontsRegistryAfterInit(cfg.WinePrefixDir, fontReport, fontErr)
			return true, nil
		}
		return false, fmt.Errorf("wineboot -u exited with error: %w", procErr)
	}
	s.ensureFontsRegistryAfterInit(cfg.WinePrefixDir, fontReport, fontErr)
	return true, nil
}

// isBenignWaitDelayExitZero returns true when a process exited cleanly (exit code 0)
// and Go's exec.Cmd.Wait only returned exec.ErrWaitDelay because background child
// processes (e.g. Wine services.exe/winedevice.exe) inherited stdout/stderr pipes.
func isBenignWaitDelayExitZero(proc ManagedProcess, err error) bool {
	if !errors.Is(err, exec.ErrWaitDelay) {
		return false
	}
	provider, ok := proc.(exitCodeProvider)
	if !ok {
		return false
	}
	code, hasState := provider.ExitCode()
	return hasState && code == 0
}

// isBenignWinebootWaitDelay returns true when wineboot exited cleanly (exit code 0),
// generated at least one prefix marker (system.reg or .update-timestamp), and Go's
// exec.Cmd.Wait only returned exec.ErrWaitDelay because background Wine daemons
// (e.g. services.exe) legitimately inherited stdout/stderr pipes.
func isBenignWinebootWaitDelay(proc ManagedProcess, err error, prefixDir string) bool {
	if !isBenignWaitDelayExitZero(proc, err) {
		return false
	}
	return hasAnyPrefixMarker(prefixDir)
}

func hasAnyPrefixMarker(prefixDir string) bool {
	ts := filepath.Join(prefixDir, ".update-timestamp")
	reg := filepath.Join(prefixDir, "system.reg")
	tsInfo, err1 := os.Stat(ts)
	regInfo, err2 := os.Stat(reg)
	return (err1 == nil && !tsInfo.IsDir()) || (err2 == nil && !regInfo.IsDir())
}

// HasConvergedPrefix reports whether `.update-timestamp` and `system.reg` exist in prefixDir.
func HasConvergedPrefix(prefixDir string) bool {
	ts := filepath.Join(prefixDir, ".update-timestamp")
	reg := filepath.Join(prefixDir, "system.reg")
	tsInfo, err1 := os.Stat(ts)
	regInfo, err2 := os.Stat(reg)
	return err1 == nil && !tsInfo.IsDir() && err2 == nil && !regInfo.IsDir()
}

func scanMatchingRuntimeFiles(rootDir string, wantedNames []string) (map[string]string, error) {
	cleaned := strings.TrimSpace(rootDir)
	if cleaned == "" || len(wantedNames) == 0 {
		return nil, nil
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat runtime dir %s: %w", cleaned, err)
	}
	if !info.IsDir() {
		return nil, nil
	}

	wantLower := make(map[string]string, len(wantedNames))
	for _, name := range wantedNames {
		wantLower[strings.ToLower(name)] = name
	}
	sources := make(map[string]string, len(wantedNames))
	walkErr := filepath.WalkDir(cleaned, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if canonical, ok := wantLower[strings.ToLower(d.Name())]; ok {
			if _, exists := sources[canonical]; !exists {
				sources[canonical] = path
			}
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("scan runtime dir %s: %w", cleaned, walkErr)
	}
	return sources, nil
}

func copyRuntimeFileIfChanged(srcPath, dstDir, name string, mode os.FileMode) (bool, string, error) {
	dstPath := filepath.Join(dstDir, name)
	srcInfo, statSrcErr := os.Stat(srcPath)
	if statSrcErr != nil {
		return false, "", fmt.Errorf("stat source %s: %w", srcPath, statSrcErr)
	}
	srcHash, hashErr := streamFileSHA256(srcPath)
	if hashErr != nil {
		return false, "", fmt.Errorf("hash source %s: %w", srcPath, hashErr)
	}
	if dstInfo, statErr := os.Stat(dstPath); statErr == nil && !dstInfo.IsDir() && dstInfo.Size() == srcInfo.Size() {
		dstHash, dstHashErr := streamFileSHA256(dstPath)
		if dstHashErr == nil && dstHash == srcHash {
			if mode != 0 {
				_ = os.Chmod(dstPath, mode)
			}
			return false, srcHash, nil
		}
	}
	if copyErr := atomicCopyFile(srcPath, dstPath); copyErr != nil {
		return false, "", fmt.Errorf("atomic mount %s into %s: %w", name, dstDir, copyErr)
	}
	if mode != 0 {
		if chmodErr := os.Chmod(dstPath, mode); chmodErr != nil {
			return false, "", fmt.Errorf("chmod %o on %s: %w", mode, dstPath, chmodErr)
		}
	}
	return true, srcHash, nil
}

// MountDXVK idempotently copies DXVK DLLs into `<prefix>/drive_c/windows/system32`
// (and optional `<prefix>/drive_c/windows/syswow64` when x32 DLLs exist) using
// streaming SHA-256 comparison and atomic `.tmp` + rename writes.
func MountDXVK(dxvkDir, winePrefixDir string, dllNames []string) (DXVKMountReport, error) {
	system32Dir := filepath.Join(winePrefixDir, "drive_c", "windows", "system32")
	syswow64Dir := filepath.Join(winePrefixDir, "drive_c", "windows", "syswow64")
	report := DXVKMountReport{System32Dir: system32Dir}
	if strings.TrimSpace(dxvkDir) == "" {
		return report, nil
	}
	if err := os.MkdirAll(system32Dir, 0o755); err != nil {
		return report, fmt.Errorf("create system32 dir: %w", err)
	}
	if len(dllNames) == 0 {
		dllNames = []string{"d3d11.dll", "dxgi.dll"}
	}

	copyIfChanged := func(srcPath, dstDir, name string) (bool, error) {
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return false, fmt.Errorf("create target dir %s: %w", dstDir, err)
		}
		dstPath := filepath.Join(dstDir, name)
		srcHash, err := streamFileSHA256(srcPath)
		if err != nil {
			return false, fmt.Errorf("hash dxvk source %s: %w", srcPath, err)
		}
		if _, err := os.Stat(dstPath); err == nil {
			dstHash, hashErr := streamFileSHA256(dstPath)
			if hashErr == nil && dstHash == srcHash {
				return false, nil
			}
		}
		if err := atomicCopyFile(srcPath, dstPath); err != nil {
			return false, fmt.Errorf("atomic mount dxvk %s: %w", name, err)
		}
		return true, nil
	}

	for _, name := range dllNames {
		src64, err := findDXVKSource(dxvkDir, "x64", name, true)
		if err != nil {
			return report, fmt.Errorf("locate dxvk x64 dll %s: %w", name, err)
		}
		if src64 == "" {
			report.SkippedCount++
		} else {
			copied, copyErr := copyIfChanged(src64, system32Dir, name)
			if copyErr != nil {
				return report, copyErr
			}
			if copied {
				report.CopiedCount++
			} else {
				report.SkippedCount++
			}
		}

		src32, err := findDXVKSource(dxvkDir, "x32", name, false)
		if err != nil {
			return report, fmt.Errorf("locate dxvk x32 dll %s: %w", name, err)
		}
		if src32 != "" {
			report.SysWOW64Dir = syswow64Dir
			copied, copyErr := copyIfChanged(src32, syswow64Dir, name)
			if copyErr != nil {
				return report, copyErr
			}
			if copied {
				report.CopiedCount++
			} else {
				report.SkippedCount++
			}
		}
	}
	return report, nil
}

func findDXVKSource(dxvkDir, archDir, dllName string, allowFlat bool) (string, error) {
	candidates := make([]string, 0, 4)
	if allowFlat {
		candidates = append(candidates, filepath.Join(dxvkDir, dllName))
	}
	candidates = append(candidates, filepath.Join(dxvkDir, archDir, dllName))

	if matches, err := filepath.Glob(filepath.Join(dxvkDir, "*", archDir, dllName)); err == nil && len(matches) > 0 {
		candidates = append(candidates, matches[0])
	}

	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// Launch orchestrates the full Bionic Wine + DAC session lifecycle.
func (s *Supervisor) Launch(ctx context.Context, cfg SessionConfig, baseEnv map[string]string) (*LaunchResult, error) {
	if strings.TrimSpace(cfg.ExecutablePath) == "" {
		return nil, errors.New("executablePath is required")
	}

	logDir := strings.TrimSpace(cfg.LogDir)
	if logDir == "" && cfg.ExtraEnv != nil {
		logDir = strings.TrimSpace(cfg.ExtraEnv[EnvWineLogDir])
	}
	if logDir == "" && baseEnv != nil {
		logDir = strings.TrimSpace(baseEnv[EnvWineLogDir])
	}
	if logDir != "" {
		alreadyRotated := (cfg.ExtraEnv != nil && strings.TrimSpace(cfg.ExtraEnv[EnvWineLogRotated]) == "1") ||
			(baseEnv != nil && strings.TrimSpace(baseEnv[EnvWineLogRotated]) == "1")
		var (
			logFile *os.File
			logErr  error
		)
		if alreadyRotated {
			logFile, _, logErr = OpenWineLogFile(logDir, true)
		} else {
			logFile, _, logErr = RotateAndOpenWineLog(logDir, DefaultWineLogMaxBackups)
		}
		if logErr != nil {
			s.logf("[LOG][WARN] failed initializing %s in %s: %v", WineLogFileName, logDir, logErr)
		} else {
			s.setActiveLogFile(logFile)
			defer s.closeActiveLogFile()
		}
	}

	buildInfo := version.Current()
	s.logf("[BIONIC][BUILD] version=%s buildNumber=%s commit=%s", buildInfo.Version, buildInfo.BuildNumber, buildInfo.Commit)

	gpuOpts := DefaultGpuProbeOptions(cfg.WineRuntimeDir)
	gpu := ProbeGPU(s.Probe, gpuOpts)
	s.logf("[GPU] driver=%s hasKgsl=%v icd=%s reason=%s", gpu.DriverKind, gpu.HasKGSL, gpu.ICDPath, gpu.Reason)

	verifyReport, verifyErr := VerifyRuntimeComponents(cfg, baseEnv)
	if verifyErr != nil {
		s.logf("[VERIFY][BLOCKED] %v", verifyErr)
		return nil, verifyErr
	}
	if verifyReport.VerifiedCount > 0 {
		s.logf("[VERIFY] checked=%d sources=%s", verifyReport.VerifiedCount, strings.Join(verifyReport.Sources, ","))
	}

	execPrep := PrepareRuntimeExecutables(cfg)
	s.logf("[BIONIC][EXEC_PREP] wineBin=%s wineserverBin=%s box64Bin=%s wineIsX86_64=%v wineIsArm64ec=%v chmodFixed=%d repairedSymlinks=%d",
		execPrep.WineLoaderPath, execPrep.WineServerPath, execPrep.Box64BinaryPath, execPrep.WineIsX86_64, execPrep.WineIsARM64EC, execPrep.ChmodFixedCount, len(execPrep.RepairedSymlinks))
	for _, w := range execPrep.Warnings {
		s.logf("[BIONIC][EXEC_PREP][WARN] %s", w)
	}
	if execPrep.WineIsX86_64 && strings.TrimSpace(execPrep.Box64BinaryPath) == "" {
		s.logf("[BOX64][ERROR] x86_64 Wine runtime (%s) requires native ARM64 box64 binary in box64Dir=%q", cfg.WineRuntimeDir, cfg.Box64Dir)
		return nil, fmt.Errorf("x86_64 Wine 运行时缺少原生 ARM64 box64 可执行文件 (box64Dir=%s)，请在「下载」页重新安装完整的 AICP 组件包", cfg.Box64Dir)
	}
	if archErr := checkWinePrefixArchMismatch(execPrep, cfg.WinePrefixDir); archErr != nil {
		s.logf("[PREFIX][ARCH_MISMATCH] %v", archErr)
		return nil, archErr
	}

	ipcCtx, ipcCancel := context.WithCancel(ctx)
	defer ipcCancel()

	logicalW := cfg.Width
	logicalH := cfg.Height
	if logicalW <= 0 {
		logicalW = 1280
	}
	if logicalH <= 0 {
		logicalH = 720
	}

	var selfLibDir string
	if exePath, exeErr := os.Executable(); exeErr == nil && strings.TrimSpace(exePath) != "" {
		selfLibDir = filepath.Dir(exePath)
	}
	var extraLibsDir string
	if cfg.ExtraEnv != nil {
		if candidate := strings.TrimSpace(cfg.ExtraEnv["AICL_EXTRA_LIBS_DIR"]); candidate != "" {
			extraLibsDir = candidate
		}
	}
	if extraLibsDir == "" && strings.TrimSpace(cfg.WinePrefixDir) != "" {
		candidate := filepath.Join(filepath.Dir(filepath.Clean(cfg.WinePrefixDir)), "extra_libs")
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			extraLibsDir = candidate
		}
	}

	var vulkanShimDir string
	var xdgRuntimeDir string
	var waylandDisplay string
	var waylandStub *WaylandStub
	if strings.TrimSpace(cfg.WinePrefixDir) != "" {
		if err := EnsureWinePrefixLayout(cfg.WinePrefixDir); err != nil {
			return nil, fmt.Errorf("ensure wineprefix layout: %w", err)
		}
		candidateShimDir := filepath.Join(cfg.WinePrefixDir, ".aicl_vulkan_shim")
		wineLibDir := ""
		if strings.TrimSpace(cfg.WineRuntimeDir) != "" {
			wineLibDir = filepath.Join(filepath.Clean(cfg.WineRuntimeDir), "lib")
		}
		vulkanTarget, bundledKhronos := ResolveVulkanLoaderTarget(gpu, wineLibDir, cfg.DACLayerDir, extraLibsDir, selfLibDir)
		s.logf("[GPU][LOADER] target=%s bundledKhronos=%v", vulkanTarget, bundledKhronos)
		if gpu.DriverKind == GpuDriverBionicTurnip && !bundledKhronos {
			s.logf("[GPU][WARN] bionic-turnip ICD=%s selected without bundled Khronos libvulkan.so.1; Android %s ignores VK_ICD_FILENAMES and may lack VK_KHR_wayland_surface", gpu.ICDPath, vulkanTarget)
		}
		if _, shimErr := EnsureVulkanShimDir(candidateShimDir, vulkanTarget); shimErr != nil {
			s.logf("[WARN] failed preparing vulkan shim dir %s: %v", candidateShimDir, shimErr)
		} else {
			vulkanShimDir = candidateShimDir
		}

		wlStub, resolvedXdg, wlErr := s.startWaylandStubWithFallback(ipcCtx, cfg, logicalW, logicalH)
		if wlErr != nil {
			s.logf("[WAYLAND_STUB][ERROR] failed starting headless wayland stub: %v", wlErr)
			return nil, fmt.Errorf("start headless wayland stub: %w", wlErr)
		}
		waylandStub = wlStub
		wlStub.SetLogger(func(msg string) {
			s.logf("%s", msg)
		})
		xdgRuntimeDir = resolvedXdg
		waylandDisplay = DefaultWaylandDisplayName
		s.logf("[WAYLAND_STUB] listening on %s (%dx%d)", wlStub.SocketPath(), logicalW, logicalH)
		defer func() {
			if closeErr := waylandStub.Close(); closeErr != nil {
				s.logf("[WAYLAND_STUB][WARN] close error: %v", closeErr)
			}
		}()
	}

	translatorMode := ResolveTranslatorMode(cfg, baseEnv)
	builtEnv, err := BuildBox64Env(Box64EnvOptions{
		Session:        cfg,
		GPU:            gpu,
		BaseEnv:        baseEnv,
		VulkanShimDir:  vulkanShimDir,
		XDGRuntimeDir:  xdgRuntimeDir,
		WaylandDisplay: waylandDisplay,
		SelfLibDir:     selfLibDir,
		ExtraLibsDir:   extraLibsDir,
		WineLoaderPath: execPrep.WineLoaderPath,
		WineServerPath: execPrep.WineServerPath,
		Box64Dir:       cfg.Box64Dir,
	})
	if err != nil {
		return nil, err
	}
	for _, w := range builtEnv.Warnings {
		s.logf("[WARN] %s", w)
	}
	if builtEnv.FreeTypeFound {
		s.logf("[BIONIC][FREETYPE] found=%s", builtEnv.FreeTypePath)
	} else {
		requireFT, reason := s.shouldRequireFreeType(cfg, baseEnv, execPrep.WineLoaderPath)
		if requireFT {
			s.logf("[BIONIC][FREETYPE][ERROR] missing libfreetype.so / libfreetype.so.6 in [%s] (%s); aborting launch",
				strings.Join(builtEnv.FreeTypeSearchDirs, ", "), reason)
			return nil, fmt.Errorf("missing required FreeType library (libfreetype.so or libfreetype.so.6) in searched lib dirs [%s] (%s)",
				strings.Join(builtEnv.FreeTypeSearchDirs, ", "), reason)
		}
		s.logf("[BIONIC][FREETYPE][WARN] libfreetype.so / libfreetype.so.6 not found in [%s] (%s; continuing)",
			strings.Join(builtEnv.FreeTypeSearchDirs, ", "), reason)
	}
	s.logf("[BIONIC][AUDIO] requested=%s effective=%s overrides=%s",
		builtEnv.AudioDriverRequested, builtEnv.AudioDriverEffective, builtEnv.EnvMap["WINEDLLOVERRIDES"])
	if builtEnv.AudioFallbackReason != "" {
		s.logf("[BIONIC][AUDIO][WARN] %s", builtEnv.AudioFallbackReason)
	}
	s.logf("[WAYLAND][ENV] translator=%s displayCleared=%v ldLibraryPath=%s", translatorMode, builtEnv.DisplayCleared, builtEnv.EnvMap["LD_LIBRARY_PATH"])

	var displayBridge *DACDisplayServer
	if cfg.DisplaySocketPath != "" {
		displayBridge, err = StartDACDisplayServer(ipcCtx, "dac-display-"+cfg.SessionID, cfg.DisplaySocketPath, s.DisplayHandler, func(e error) {
			s.logf("[DAC_DISPLAY][WARN] %v", e)
		})
		if err != nil {
			return nil, err
		}
		if regErr := s.Registry.RegisterDisplayBridge(displayBridge); regErr != nil {
			_ = displayBridge.Close()
			return nil, regErr
		}
		defer func() {
			s.Registry.UnregisterDisplayBridge(displayBridge.ID())
			if closeErr := displayBridge.Close(); closeErr != nil {
				s.logf("[DAC_DISPLAY][WARN] close error: %v", closeErr)
			}
		}()

		if waylandStub != nil {
			sessionID := cfg.SessionID
			bridge := displayBridge
			waylandStub.SetShmFrameHandler(func(frame WaylandShmFrame) error {
				bridge.BroadcastFrame(DisplayControlMessage{
					Type:      DisplayMsgShmFrame,
					SessionID: sessionID,
					Width:     int(frame.Width),
					Height:    int(frame.Height),
					Stride:    int(frame.Stride),
					Offset:    int(frame.Offset),
					Format:    frame.FormatName(),
					HasFD:     true,
				}, []int{frame.FD})
				return nil
			})
		}

		if s.Emitter != nil {
			transport := strings.TrimSpace(cfg.DisplayBackend)
			if transport == "" {
				transport = DisplayBackendAHBDAC
			}
			displayPayload := map[string]any{
				"sessionId":         cfg.SessionID,
				"transport":         transport,
				"displaySocket":     cfg.DisplaySocketPath,
				"displaySocketPath": cfg.DisplaySocketPath,
				"inputSocketPath":   cfg.InputSocketPath,
				"fullscreen":        cfg.Fullscreen,
			}
			if emitErr := s.Emitter.EmitEvent("launch", "display", true, displayPayload, nil, ""); emitErr != nil {
				s.logf("[DAC_DISPLAY][WARN] emit display event failed: %v", emitErr)
			}
		}
	}

	var inputServer *DACInputServer
	if cfg.InputSocketPath != "" {
		var autoBridge *WineInputBridge
		if len(s.Registry.ListInputSinks()) == 0 {
			logicalW := cfg.Width
			logicalH := cfg.Height
			if logicalW <= 0 {
				logicalW = 1280
			}
			if logicalH <= 0 {
				logicalH = 720
			}
			bridgeWriter := s.InputBridgeWriter
			if bridgeWriter == nil {
				bridgeWriter = io.Discard
			}
			bridge, bridgeErr := NewWineInputBridge("wine-input-"+cfg.SessionID, logicalW, logicalH, bridgeWriter)
			if bridgeErr != nil {
				return nil, fmt.Errorf("init wine input bridge: %w", bridgeErr)
			}
			if regErr := s.Registry.RegisterInputSink(bridge); regErr != nil {
				return nil, fmt.Errorf("register wine input bridge: %w", regErr)
			}
			autoBridge = bridge
			defer s.Registry.UnregisterInputSink(autoBridge.ID())
		}
		if waylandStub != nil {
			wlInputSink := NewWaylandInputSink("wayland-input-"+cfg.SessionID, waylandStub)
			if regErr := s.Registry.RegisterInputSink(wlInputSink); regErr != nil {
				s.logf("[WAYLAND_INPUT][WARN] register wayland input sink failed: %v", regErr)
			} else {
				defer s.Registry.UnregisterInputSink(wlInputSink.ID())
			}
		}
		inputServer, err = StartDACInputServer(ipcCtx, cfg.InputSocketPath, s.Registry, func(e error) {
			s.logf("[DAC_INPUT][WARN] %v", e)
		})
		if err != nil {
			return nil, err
		}
		defer func() {
			if closeErr := inputServer.Close(); closeErr != nil {
				s.logf("[DAC_INPUT][WARN] close error: %v", closeErr)
			}
		}()
	}

	if err := os.MkdirAll(cfg.WinePrefixDir, 0o755); err != nil {
		return nil, fmt.Errorf("create wine prefix dir: %w", err)
	}
	if WineHasWaylandDriver(cfg.WineRuntimeDir) {
		if wlRegChanged, wlRegErr := EnsureWaylandDriverRegistry(cfg.WinePrefixDir); wlRegErr != nil {
			s.logf("[WAYLAND][REG][ERROR] ensure Wayland graphics driver registry before prefix init failed: %v", wlRegErr)
			return nil, fmt.Errorf("ensure wayland driver registry: %w", wlRegErr)
		} else {
			s.logf("[WAYLAND][REG] ensured [Software\\\\Wine\\\\Drivers] Graphics=wayland in user.reg before InitPrefix (changed=%v)", wlRegChanged)
		}
	} else {
		s.logf("[WAYLAND][REG] skipped Graphics=wayland before InitPrefix: winewayland driver not present in %s", cfg.WineRuntimeDir)
	}
	if audioRegChanged, audioRegErr := EnsureAudioDriverRegistry(cfg.WinePrefixDir, builtEnv.AudioDriverEffective); audioRegErr != nil {
		s.logf("[BIONIC][AUDIO][WARN] ensure Audio driver registry before prefix init failed: %v", audioRegErr)
	} else {
		s.logf("[BIONIC][AUDIO] ensured [Software\\\\Wine\\\\Drivers] Audio=%q in user.reg before InitPrefix (changed=%v)",
			audioRegistryDisplayValue(builtEnv.AudioDriverEffective), audioRegChanged)
	}
	if hasExistingSystemReg(cfg.WinePrefixDir) {
		if regChanged, regErr := EnsureBox64Registry(cfg.WinePrefixDir); regErr != nil {
			s.logf("[BOX64][REG][WARN] pre-wineserver Box64 registry sync failed: %v", regErr)
		} else {
			s.logf("[BOX64][REG] ensured Wow64 x86=wowbox64.dll registry entry before wineserver (changed=%v)", regChanged)
		}
		if execPrep.WineIsARM64EC && hasSystem32ARM64ECModule(cfg.WinePrefixDir) {
			if armRegChanged, armRegErr := EnsureARM64ECRegistry(cfg.WinePrefixDir); armRegErr != nil {
				s.logf("[ARM64EC][REG][WARN] pre-wineserver ARM64EC registry sync failed: %v", armRegErr)
			} else {
				s.logf("[ARM64EC][REG] ensured Wow64 amd64=libarm64ecfex.dll registry entry before wineserver (changed=%v)", armRegChanged)
			}
		}
	}
	primaryFontDirs, fallbackFontDirs := ResolveFontSearchDirs(cfg, baseEnv)
	fontReport, fontErr := InjectWineFontsWithFallback(cfg.WinePrefixDir, primaryFontDirs, fallbackFontDirs)
	if fontErr != nil {
		s.logf("[BIONIC][FONTS][WARN] font injection failed: %v", fontErr)
	} else {
		s.logf("[BIONIC][FONTS] dir=%s injected=%d skipped=%d arialFrom=%q",
			fontReport.FontsDir, len(fontReport.InjectedFiles), len(fontReport.SkippedFiles), fontReport.ArialMappedFrom)
		for _, w := range fontReport.Warnings {
			s.logf("[BIONIC][FONTS][WARN] %s", w)
		}
		if hasExistingSystemReg(cfg.WinePrefixDir) {
			if regChanged, regErr := EnsureWineFontsRegistry(cfg.WinePrefixDir, fontReport.RegistryEntries); regErr != nil {
				s.logf("[BIONIC][FONTS][REG][WARN] pre-wineserver Windows Fonts registry sync failed: %v", regErr)
			} else {
				s.logf("[BIONIC][FONTS][REG] ensured [Software\\\\Microsoft\\\\Windows NT\\\\CurrentVersion\\\\Fonts] before wineserver entries=%d (changed=%v)",
					len(fontReport.RegistryEntries), regChanged)
			}
		}
	}
	fallbackTmp := filepath.Join(cfg.WinePrefixDir, "tmp")
	resolvedTmp, usedFallbackTmp, tmpErr := EnsureWritableTempDir(builtEnv.EnvMap["TMPDIR"], fallbackTmp)
	if tmpErr != nil {
		return nil, fmt.Errorf("prepare runtime tmp dir: %w", tmpErr)
	}
	if usedFallbackTmp || builtEnv.EnvMap["TMPDIR"] != resolvedTmp {
		s.logf("[BIONIC][TMPDIR] fallback from %q to writable sandbox dir %s", builtEnv.EnvMap["TMPDIR"], resolvedTmp)
		builtEnv.EnvMap["TMPDIR"] = resolvedTmp
		builtEnv.EnvSlice = upsertEnvVar(builtEnv.EnvSlice, "TMPDIR", resolvedTmp)
	}

	s.wineserverPID.Store(0)
	s.resetQueueDiagOnce()
	defer s.wineserverPID.Store(0)

	const defaultNofileCap uint64 = 65536
	if rlimReport, rlimErr := RaiseOpenFilesLimit(defaultNofileCap); rlimErr != nil {
		s.logf("[BIONIC][RLIMIT][WARN] raise RLIMIT_NOFILE failed (before=%d/%d target=%d after=%d/%d): %v",
			rlimReport.BeforeCur, rlimReport.BeforeMax, rlimReport.TargetCur,
			rlimReport.AfterCur, rlimReport.AfterMax, rlimErr)
	} else {
		s.logf("[BIONIC][RLIMIT] nofile before=%d/%d target=%d after=%d/%d",
			rlimReport.BeforeCur, rlimReport.BeforeMax, rlimReport.TargetCur,
			rlimReport.AfterCur, rlimReport.AfterMax)
	}

	queueTrace := NewQueueTraceCollector(builtEnv.EnvMap["TMPDIR"], func(msg string) {
		s.logf("%s", msg)
	})
	s.setActiveQueueTrace(queueTrace)
	defer s.setActiveQueueTrace(nil)

	wineserverBin := execPrep.WineServerPath
	if strings.TrimSpace(wineserverBin) == "" {
		wineserverBin = filepath.Join(cfg.WineRuntimeDir, "bin", "wineserver")
	}
	s.cleanupStaleWineserver(ctx, execPrep, wineserverBin, cfg.WinePrefixDir, builtEnv.EnvSlice)
	s.cleanupStaleWineTmpDirs(builtEnv.EnvMap["TMPDIR"])
	var (
		wsProc     ManagedProcess
		wsWaitCh   chan error
		wsOutW     *io.PipeWriter
		wsErrW     *io.PipeWriter
		wsStreamWG sync.WaitGroup
		wsRunning  bool
	)
	startWineserver := func() error {
		outR, outW := io.Pipe()
		errR, errW := io.Pipe()
		wsStreamWG.Add(2)
		go s.streamLines("wineserver:out", outR, &wsStreamWG)
		go s.streamLinesWithTrace("wineserver:err", errR, &wsStreamWG, queueTrace, "srv", nil)

		wsCmdPath, wsCmdArgs := wrapWithBox64IfNeeded(execPrep, wineserverBin, []string{"-f", "-p"})
		proc, startErr := s.Runner.Start(ctx, CommandSpec{
			Path:   wsCmdPath,
			Args:   wsCmdArgs,
			Dir:    cfg.WinePrefixDir,
			Env:    builtEnv.EnvSlice,
			Stdout: outW,
			Stderr: errW,
		})
		if startErr != nil {
			_ = outW.Close()
			_ = errW.Close()
			wsStreamWG.Wait()
			if diag := DiagnoseExecError(wsCmdPath, startErr); diag != "" {
				s.logf("[BIONIC][EXEC_DIAG] %s", diag)
				if errors.Is(startErr, os.ErrPermission) {
					return fmt.Errorf("start wineserver (%s): %w", diag, startErr)
				}
			}
			return fmt.Errorf("start wineserver: %w", startErr)
		}
		wsProc = proc
		wsOutW = outW
		wsErrW = errW
		if wsProc.PID() > 0 {
			s.wineserverPID.Store(int64(wsProc.PID()))
		}
		wsWaitCh = make(chan error, 1)
		go func(p ManagedProcess, ch chan error) {
			ch <- p.Wait()
		}(wsProc, wsWaitCh)
		wsRunning = true
		return nil
	}
	stopWineserver := func() {
		if !wsRunning {
			return
		}
		wsRunning = false
		s.cleanupStaleWineserver(context.Background(), execPrep, wineserverBin, cfg.WinePrefixDir, builtEnv.EnvSlice)
		_ = s.terminateProcessWithWait(wsProc, wsWaitCh)
		s.wineserverPID.Store(0)
		_ = wsOutW.Close()
		_ = wsErrW.Close()
		wsStreamWG.Wait()
	}

	if err := startWineserver(); err != nil {
		return nil, err
	}
	defer stopWineserver()

	box64Src := strings.TrimSpace(cfg.Box64Dir)
	if box64Src == "" {
		box64Src = strings.TrimSpace(builtEnv.EnvMap[EnvBox64Dir])
	}
	dllSearchDirs := collectEmulatorDLLSearchDirs(box64Src, extraLibsDir, cfg.WineRuntimeDir)
	mountedBox64, boxErr := MountBox64AndARM64ECDLLs(dllSearchDirs, cfg.WinePrefixDir, cfg.WineRuntimeDir)
	if boxErr != nil {
		return nil, boxErr
	}
	box64Report := &mountedBox64
	if len(mountedBox64.MountedDLLs) > 0 {
		s.logf("[BOX64] mountedDlls=%s wowBox64Sha=%s arm64ecFexSha=%s copied=%d skipped=%d system32=%s wineAarch64=%s",
			strings.Join(mountedBox64.MountedDLLs, ","),
			mountedBox64.WowBox64Sha8,
			mountedBox64.Arm64ecFexSha8,
			mountedBox64.CopiedCount,
			mountedBox64.SkippedCount,
			mountedBox64.System32Dir,
			mountedBox64.WineAarch64Dir)
	}

	prefixInit, err := s.InitPrefix(ctx, cfg, builtEnv.EnvSlice)
	if err != nil {
		return nil, err
	}

	// Re-verify emulator DLL mounts after cold wineboot -u so drive_c/windows/system32
	// cannot lose wowbox64.dll or libarm64ecfex.dll during initial prefix creation.
	if prefixInit {
		if postMount, postMountErr := MountBox64AndARM64ECDLLs(dllSearchDirs, cfg.WinePrefixDir, cfg.WineRuntimeDir); postMountErr != nil {
			return nil, postMountErr
		} else if len(postMount.MountedDLLs) > 0 {
			box64Report = &postMount
			if postMount.CopiedCount > 0 {
				s.logf("[BOX64] post-init re-mounted=%s wowBox64Sha=%s arm64ecFexSha=%s copied=%d system32=%s",
					strings.Join(postMount.MountedDLLs, ","),
					postMount.WowBox64Sha8,
					postMount.Arm64ecFexSha8,
					postMount.CopiedCount,
					postMount.System32Dir)
			}
		}
	}

	// On cold prefix initialization, wineserver still holds wineboot's freshly generated
	// system.reg in memory (with Proton defaults like libwow64fex.dll and without our
	// injected font entries) and would overwrite disk edits on exit. Flush and stop
	// wineserver first, patch the quiescent registry files, then restart wineserver so
	// even the very first session runs with wowbox64.dll and persists cleanly on exit.
	if prefixInit {
		s.logf("[WINESERVER] flushing cold-boot wineserver before applying Box64/Fonts registry overrides")
		stopWineserver()
	}

	if regChanged, regErr := EnsureBox64Registry(cfg.WinePrefixDir); regErr != nil {
		s.logf("[BOX64][REG][WARN] ensure Box64 registry failed: %v", regErr)
	} else {
		s.logf("[BOX64][REG] ensured Wow64 x86=wowbox64.dll registry entry (changed=%v)", regChanged)
	}
	if execPrep.WineIsARM64EC && hasSystem32ARM64ECModule(cfg.WinePrefixDir) {
		if armRegChanged, armRegErr := EnsureARM64ECRegistry(cfg.WinePrefixDir); armRegErr != nil {
			s.logf("[ARM64EC][REG][WARN] ensure ARM64EC registry failed: %v", armRegErr)
		} else {
			s.logf("[ARM64EC][REG] ensured Wow64 amd64=libarm64ecfex.dll registry entry (changed=%v)", armRegChanged)
		}
	}

	if WineHasWaylandDriver(cfg.WineRuntimeDir) {
		if wlRegChanged, wlRegErr := EnsureWaylandDriverRegistry(cfg.WinePrefixDir); wlRegErr != nil {
			s.logf("[WAYLAND][REG][WARN] re-verify Wayland graphics driver registry after InitPrefix failed: %v", wlRegErr)
		} else if wlRegChanged {
			s.logf("[WAYLAND][REG] restored [Software\\\\Wine\\\\Drivers] Graphics=wayland in user.reg after InitPrefix")
		}
	}

	if audioRegChanged, audioRegErr := EnsureAudioDriverRegistry(cfg.WinePrefixDir, builtEnv.AudioDriverEffective); audioRegErr != nil {
		s.logf("[BIONIC][AUDIO][WARN] re-verify Audio driver registry after InitPrefix failed: %v", audioRegErr)
	} else if audioRegChanged {
		s.logf("[BIONIC][AUDIO] restored [Software\\\\Wine\\\\Drivers] Audio=%q in user.reg after InitPrefix",
			audioRegistryDisplayValue(builtEnv.AudioDriverEffective))
	}

	s.ensureFontsRegistryAfterInit(cfg.WinePrefixDir, fontReport, fontErr)

	if prefixInit {
		if err := startWineserver(); err != nil {
			return nil, err
		}
		s.logf("[WINESERVER] restarted wineserver after cold-boot registry sync")
	}

	s.logPrefixRegSizes(cfg.WinePrefixDir)

	dxvkReport, err := MountDXVK(cfg.DXVKDir, cfg.WinePrefixDir, cfg.DXVKDLLs)
	if err != nil {
		return nil, err
	}

	peReport := InspectTargetExecutable(cfg.ExecutablePath, cfg.GameRootDir)
	s.logf("[BIONIC][PE] exe=%s machine=%s size=%d winhttp=%v doorstop=%v bepinex=%v",
		peReport.ExePath,
		peReport.Machine,
		peReport.SizeBytes,
		peReport.HasWinhttpDLL,
		peReport.HasDoorstopIni,
		peReport.HasBepInExDir)

	if execPrep.WineIsARM64EC && peReport.Machine == "AMD64/0x8664" && !hasSystem32ARM64ECModule(cfg.WinePrefixDir) {
		expectedSys32 := filepath.Join(filepath.Clean(cfg.WinePrefixDir), "drive_c", "windows", "system32", arm64ecDefaultAMD64DLL)
		s.logf("[ARM64EC][ERROR] missing %s required by ARM64EC Wine load_arm64ec_module for AMD64 target %s (searched=%s)",
			expectedSys32, filepath.Base(cfg.ExecutablePath), strings.Join(dllSearchDirs, ","))
		return nil, fmt.Errorf(
			"ARM64EC Wine 运行 64 位目标程序 (%s) 缺少 C:\\windows\\system32\\%s（会导致 load_arm64ec_module status=c0000135 / exit -1073741515）；请在「下载」页更新至包含 %s 或 x86_64+Box64 的 AICP 组件包并重置前缀",
			filepath.Base(cfg.ExecutablePath),
			arm64ecDefaultAMD64DLL,
			arm64ecDefaultAMD64DLL,
		)
	}

	wineBin := execPrep.WineLoaderPath
	if strings.TrimSpace(wineBin) == "" {
		wineBin = filepath.Join(cfg.WineRuntimeDir, "bin", "wine")
	}
	gameWorkDir := strings.TrimSpace(cfg.GameRootDir)
	if gameWorkDir == "" && filepath.IsAbs(cfg.ExecutablePath) {
		candidateDir := filepath.Dir(cfg.ExecutablePath)
		if dirExists(candidateDir) {
			gameWorkDir = candidateDir
		}
	}
	gameArgs := make([]string, 0, 1+len(cfg.GameArgs))
	gameArgs = append(gameArgs, cfg.ExecutablePath)
	gameArgs = append(gameArgs, cfg.GameArgs...)
	gameCmdPath, gameCmdArgs := wrapWithBox64IfNeeded(execPrep, wineBin, gameArgs)

	gameOutR, gameOutW := io.Pipe()
	gameErrR, gameErrW := io.Pipe()
	var gameStreamWG sync.WaitGroup
	gameStreamWG.Add(2)
	go s.streamLines("wine:out", gameOutR, &gameStreamWG)
	go s.streamLines("wine:err", gameErrR, &gameStreamWG)

	gameProc, err := s.Runner.Start(ctx, CommandSpec{
		Path:   gameCmdPath,
		Args:   gameCmdArgs,
		Dir:    gameWorkDir,
		Env:    builtEnv.EnvSlice,
		Stdout: gameOutW,
		Stderr: gameErrW,
	})
	if err != nil {
		_ = gameOutW.Close()
		_ = gameErrW.Close()
		gameStreamWG.Wait()
		if diag := DiagnoseExecError(gameCmdPath, err); diag != "" {
			s.logf("[BIONIC][EXEC_DIAG] %s", diag)
			if errors.Is(err, os.ErrPermission) {
				return nil, fmt.Errorf("start game process (%s): %w", diag, err)
			}
		}
		return nil, fmt.Errorf("start game process: %w", err)
	}

	if cfg.PIDFilePath != "" && gameProc.PID() > 0 {
		if writeErr := WriteSessionPIDFile(cfg.PIDFilePath, gameProc.PID()); writeErr != nil {
			s.logf("[WARN] failed writing pidfile %s: %v", cfg.PIDFilePath, writeErr)
		} else {
			defer func() {
				if rmErr := os.Remove(cfg.PIDFilePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					s.logf("[WARN] failed removing pidfile %s: %v", cfg.PIDFilePath, rmErr)
				}
			}()
		}
	}

	waitCh := make(chan error, 1)
	go func() {
		waitErr := gameProc.Wait()
		_ = gameOutW.Close()
		_ = gameErrW.Close()
		waitCh <- waitErr
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		waitErr = s.terminateProcessWithWait(gameProc, waitCh)
		if waitErr == nil {
			waitErr = ctx.Err()
		}
	}
	gameStreamWG.Wait()

	if isBenignWaitDelayExitZero(gameProc, waitErr) {
		s.logf("[GAME] game process exited 0 with exec.ErrWaitDelay (background Wine child processes inherited stdio pipes); treating as normal exit")
		waitErr = nil
	}

	exitCode := extractExitCode(waitErr)
	if isSignalCrashExit(waitErr, exitCode) {
		for _, crashLine := range CaptureCrashLogcatLines(context.Background(), 40) {
			s.logf("[AICR][CRASH] %s", crashLine)
		}
	}
	res := &LaunchResult{
		SessionID:         cfg.SessionID,
		ExitCode:          exitCode,
		GPU:               gpu,
		PrefixInitialized: prefixInit,
		Translator:        translatorMode,
		ComponentVerify:   &verifyReport,
		DXVK:              dxvkReport,
		Box64:             box64Report,
		DisplaySocketPath: cfg.DisplaySocketPath,
		InputSocketPath:   cfg.InputSocketPath,
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if waitErr != nil {
		return res, fmt.Errorf("game process exited with code %d: %w", exitCode, waitErr)
	}
	return res, nil
}

// WriteSessionPIDFile atomically writes pid to pidFilePath.
func WriteSessionPIDFile(pidFilePath string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(pidFilePath), 0o755); err != nil {
		return err
	}
	tmpPath := pidFilePath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmpPath, pidFilePath)
}

// StopSessionByPIDFile sends SIGTERM to the PID stored in pidFilePath and cleans up the file.
// If the process has already exited, the stale pidfile is cleaned up and nil error is returned.
func StopSessionByPIDFile(pidFilePath string) (int, error) {
	raw, err := os.ReadFile(pidFilePath)
	if err != nil {
		return 0, fmt.Errorf("read pidfile: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("invalid pid in %s: %q", pidFilePath, strings.TrimSpace(string(raw)))
	}

	// Verify /proc/<pid>/cmdline when available to avoid killing reused unrelated system daemons
	// and to gracefully clean stale pidfiles for already-exited processes.
	procCmdlinePath := filepath.Join(string(filepath.Separator)+"proc", strconv.Itoa(pid), "cmdline")
	if cmdBytes, readErr := os.ReadFile(procCmdlinePath); readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			if rmErr := os.Remove(pidFilePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return pid, fmt.Errorf("remove stale pidfile %s: %w", pidFilePath, rmErr)
			}
			return pid, nil
		}
	} else {
		cmdline := strings.TrimSpace(strings.ReplaceAll(string(cmdBytes), "\x00", " "))
		if cmdline == "" {
			if rmErr := os.Remove(pidFilePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return pid, fmt.Errorf("remove stale pidfile %s: %w", pidFilePath, rmErr)
			}
			return pid, nil
		}
		if isProtectedSystemProcess(cmdline) {
			if rmErr := os.Remove(pidFilePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return pid, fmt.Errorf("remove reused pidfile %s: %w", pidFilePath, rmErr)
			}
			return pid, fmt.Errorf("refusing to signal reused system pid %d (%s)", pid, cmdline)
		}
	}

	proc, err := os.FindProcess(pid)
	if err != nil {
		return pid, fmt.Errorf("find process %d: %w", pid, err)
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
			if rmErr := os.Remove(pidFilePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return pid, fmt.Errorf("remove stale pidfile %s: %w", pidFilePath, rmErr)
			}
			return pid, nil
		}
		return pid, fmt.Errorf("signal SIGTERM to %d: %w", pid, err)
	}
	if err := os.Remove(pidFilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return pid, fmt.Errorf("remove pidfile %s: %w", pidFilePath, err)
	}
	return pid, nil
}

func isProtectedSystemProcess(cmdline string) bool {
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(fields[0]))
	switch base {
	case "init", "systemd", "zygote", "zygote64", "system_server", "surfaceflinger", "adbd":
		return true
	default:
		return false
	}
}

func (s *Supervisor) streamLines(tag string, r io.Reader, wg *sync.WaitGroup) {
	s.streamLinesWithTrace(tag, r, wg, nil, "", nil)
}

func (s *Supervisor) streamLinesWithTrace(
	tag string,
	r io.Reader,
	wg *sync.WaitGroup,
	trace *QueueTraceCollector,
	traceSource string,
	suppressor *RepeatedLineSuppressor,
) {
	defer wg.Done()
	if suppressor != nil {
		defer func() {
			if summary := suppressor.Summary(tag); summary != "" {
				s.logf("%s", summary)
			}
		}()
	}
	if trace != nil {
		defer trace.FlushOnEOF()
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	isErrStream := strings.HasSuffix(tag, ":err")
	for scanner.Scan() {
		line := scanner.Text()
		forward := true
		if trace != nil {
			forward = trace.Observe(traceSource, line)
		}
		if forward && suppressor != nil {
			forward = suppressor.Allow(line)
		}
		if forward {
			s.logf("[%s] %s", tag, line)
		}
		if isErrStream && strings.Contains(line, QueueTraceTriggerSubstring) {
			s.triggerServerQueueFDDiag(tag)
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		s.logf("[%s][WARN] stream error: %v", tag, err)
	}
}

func (s *Supervisor) setActiveQueueTrace(trace *QueueTraceCollector) {
	s.diagMu.Lock()
	s.activeQueueTrace = trace
	s.diagMu.Unlock()
}

func (s *Supervisor) getActiveQueueTrace() *QueueTraceCollector {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	return s.activeQueueTrace
}

func (s *Supervisor) resetQueueDiagOnce() {
	s.diagMu.Lock()
	s.queueDiagOnce = &sync.Once{}
	s.diagMu.Unlock()
}

func (s *Supervisor) triggerServerQueueFDDiag(sourceTag string) {
	s.diagMu.Lock()
	if s.queueDiagOnce == nil {
		s.queueDiagOnce = &sync.Once{}
	}
	once := s.queueDiagOnce
	s.diagMu.Unlock()

	once.Do(func() {
		selfPID := os.Getpid()
		selfInfo, selfErr := InspectProcessOpenFiles(selfPID)
		if selfErr != nil {
			s.logf("[BIONIC][FD_DIAG] trigger=%s selfPid=%d openFds=%d limits=%q err=%v",
				sourceTag, selfInfo.PID, selfInfo.OpenFDs, selfInfo.MaxOpenFiles, selfErr)
		} else {
			s.logf("[BIONIC][FD_DIAG] trigger=%s selfPid=%d openFds=%d limits=%q",
				sourceTag, selfInfo.PID, selfInfo.OpenFDs, selfInfo.MaxOpenFiles)
		}

		wsPID := int(s.wineserverPID.Load())
		if wsPID <= 0 {
			s.logf("[BIONIC][FD_DIAG] trigger=%s wineserverPid=0 (not recorded)", sourceTag)
			return
		}
		wsInfo, wsErr := InspectProcessOpenFiles(wsPID)
		if wsErr != nil {
			s.logf("[BIONIC][FD_DIAG] trigger=%s wineserverPid=%d openFds=%d limits=%q err=%v",
				sourceTag, wsInfo.PID, wsInfo.OpenFDs, wsInfo.MaxOpenFiles, wsErr)
		} else {
			s.logf("[BIONIC][FD_DIAG] trigger=%s wineserverPid=%d openFds=%d limits=%q",
				sourceTag, wsInfo.PID, wsInfo.OpenFDs, wsInfo.MaxOpenFiles)
		}
	})
}

func resolvePrefixTimeout(configured time.Duration, cfg SessionConfig, env []string) time.Duration {
	if raw, ok := lookupExtraEnvCaseInsensitive(cfg.ExtraEnv, EnvPrefixTimeoutSec); ok {
		if sec, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	for _, entry := range env {
		eqIdx := strings.IndexByte(entry, '=')
		if eqIdx <= 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(entry[:eqIdx]), EnvPrefixTimeoutSec) {
			if sec, err := strconv.Atoi(strings.TrimSpace(entry[eqIdx+1:])); err == nil && sec > 0 {
				return time.Duration(sec) * time.Second
			}
		}
	}
	if configured > 0 {
		return configured
	}
	return DefaultPrefixTimeout
}

func audioRegistryDisplayValue(effective string) string {
	switch effective {
	case AudioDriverALSA, AudioDriverPulse:
		return effective
	default:
		return ""
	}
}

func (s *Supervisor) ensureFontsRegistryAfterInit(winePrefixDir string, fontReport FontInjectionReport, fontErr error) {
	if fontErr != nil {
		return
	}
	regChanged, regErr := EnsureWineFontsRegistry(winePrefixDir, fontReport.RegistryEntries)
	if regErr != nil {
		s.logf("[BIONIC][FONTS][REG][WARN] ensure Windows Fonts registry failed: %v", regErr)
		return
	}
	if len(fontReport.RegistryEntries) > 0 {
		s.logf("[BIONIC][FONTS][REG] ensured [Software\\\\Microsoft\\\\Windows NT\\\\CurrentVersion\\\\Fonts] entries=%d (changed=%v)",
			len(fontReport.RegistryEntries), regChanged)
	}
}

func (s *Supervisor) shouldRequireFreeType(cfg SessionConfig, baseEnv map[string]string, wineLoaderPath string) (bool, string) {
	if s.RequireFreeType {
		return true, "supervisor RequireFreeType=true"
	}
	lookup := func(m map[string]string) (string, bool) {
		for k, v := range m {
			if strings.EqualFold(strings.TrimSpace(k), EnvRequireFreeType) {
				return strings.TrimSpace(v), true
			}
		}
		return "", false
	}
	if v, ok := lookup(cfg.ExtraEnv); ok && v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "strict":
			return true, EnvRequireFreeType + "=" + v
		case "0", "false", "no", "warn":
			return false, EnvRequireFreeType + "=" + v
		}
	}
	if v, ok := lookup(baseEnv); ok && v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "strict":
			return true, EnvRequireFreeType + "=" + v
		case "0", "false", "no", "warn":
			return false, EnvRequireFreeType + "=" + v
		}
	}
	if hasPopulatedBionicWineRuntime(cfg.WineRuntimeDir, wineLoaderPath) {
		return true, "populated Bionic Wine runtime detected"
	}
	return false, "mock/non-ELF runtime detected"
}

func hasPopulatedBionicWineRuntime(wineRuntimeDir, wineLoaderPath string) bool {
	if strings.TrimSpace(wineLoaderPath) != "" && isELFFile(wineLoaderPath) {
		return true
	}
	cleanedRoot := strings.TrimSpace(wineRuntimeDir)
	if cleanedRoot == "" {
		return false
	}
	cleanedRoot = filepath.Clean(cleanedRoot)
	if info, err := os.Stat(filepath.Join(cleanedRoot, "BUILD_METADATA.json")); err == nil && !info.IsDir() {
		return true
	}
	for _, libDir := range []string{
		filepath.Join(cleanedRoot, "lib"),
		filepath.Join(cleanedRoot, "lib", "wine", "x86_64-unix"),
		filepath.Join(cleanedRoot, "lib", "wine", "aarch64-unix"),
	} {
		entries, err := os.ReadDir(libDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if isSharedLibName(strings.ToLower(entry.Name())) {
				return true
			}
		}
	}
	return false
}

func (s *Supervisor) startWaylandStubWithFallback(
	ctx context.Context,
	cfg SessionConfig,
	logicalW, logicalH int,
) (*WaylandStub, string, error) {
	starter := s.WaylandStubStarter
	if starter == nil {
		starter = StartWaylandStub
	}

	candidates := make([]string, 0, 4)
	if strings.TrimSpace(cfg.WinePrefixDir) != "" {
		candidates = append(candidates, filepath.Join(filepath.Clean(cfg.WinePrefixDir), ".xdg_runtime"))
	}
	if strings.TrimSpace(cfg.DisplaySocketPath) != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(filepath.Clean(cfg.DisplaySocketPath)), "wl"))
	}
	if strings.TrimSpace(cfg.WinePrefixDir) != "" {
		parent := filepath.Dir(filepath.Clean(cfg.WinePrefixDir))
		if parent != "" && parent != "." && parent != string(filepath.Separator) {
			candidates = append(candidates, filepath.Join(parent, ".wl"))
		}
	}
	candidates = dedupePreserveOrder(candidates)
	if len(candidates) == 0 {
		return nil, "", errors.New("no candidate XDG_RUNTIME_DIR available for wayland stub")
	}

	var lastErr error
	allSunPathTooLong := true
	for _, dir := range candidates {
		stub, err := starter(ctx, dir, DefaultWaylandDisplayName, logicalW, logicalH, func(e error) {
			s.logf("[WAYLAND_STUB][WARN] %v", e)
		})
		if err == nil {
			return stub, dir, nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "sun_path") {
			allSunPathTooLong = false
		}
	}
	if allSunPathTooLong {
		if tmpDir := strings.TrimSpace(os.TempDir()); tmpDir != "" {
			sum := sha256.Sum256([]byte(filepath.Clean(cfg.WinePrefixDir)))
			shortDir := filepath.Join(tmpDir, "wl-"+hex.EncodeToString(sum[:4]))
			stub, err := starter(ctx, shortDir, DefaultWaylandDisplayName, logicalW, logicalH, func(e error) {
				s.logf("[WAYLAND_STUB][WARN] %v", e)
			})
			if err == nil {
				return stub, shortDir, nil
			}
			lastErr = err
		}
	}
	return nil, "", lastErr
}

func upsertEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, prefix+value)
	return out
}

func (s *Supervisor) setActiveLogFile(f *os.File) {
	s.logFileMu.Lock()
	defer s.logFileMu.Unlock()
	if s.activeLogFile != nil && s.activeLogFile != f {
		_ = s.activeLogFile.Close()
	}
	s.activeLogFile = f
}

func (s *Supervisor) closeActiveLogFile() {
	s.logFileMu.Lock()
	f := s.activeLogFile
	s.activeLogFile = nil
	s.logFileMu.Unlock()
	if f != nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

func (s *Supervisor) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if s.Emitter != nil {
		s.Emitter.Logf("%s", line)
	}
	s.logFileMu.Lock()
	f := s.activeLogFile
	if f != nil {
		_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
	}
	s.logFileMu.Unlock()
}

// checkWinePrefixArchMismatch verifies that an existing initialized Wine prefix's
// `drive_c/windows/system32/ntdll.dll` PE architecture matches the active Wine runtime
// (x86_64 vs ARM64EC). Uninitialized prefixes or non-PE mock files are allowed.
func checkWinePrefixArchMismatch(execPrep RuntimeExecPrepReport, winePrefixDir string) error {
	cleaned := strings.TrimSpace(winePrefixDir)
	if cleaned == "" {
		return nil
	}
	ntdllPath := filepath.Join(filepath.Clean(cleaned), "drive_c", "windows", "system32", "ntdll.dll")
	info, err := os.Stat(ntdllPath)
	if err != nil || info.IsDir() {
		return nil
	}
	machine := readPEMachineLabel(ntdllPath)
	switch {
	case execPrep.WineIsX86_64 && (machine == "ARM64/0xaa64" || machine == "ARM64EC/0xa641"):
		return fmt.Errorf(
			"检测到旧版 ARM64EC Wine 前缀残留 (drive_c/windows/system32/ntdll.dll=%s)，与当前 x86_64 Wine + Box64 运行时不兼容，请先在设置中「重置微 Windows 前缀」后重试",
			machine,
		)
	case execPrep.WineIsARM64EC && machine == "AMD64/0x8664":
		return fmt.Errorf(
			"检测到旧版 x86_64 Wine 前缀残留 (drive_c/windows/system32/ntdll.dll=%s)，与当前 ARM64EC Wine 运行时不兼容，请先在设置中「重置微 Windows 前缀」后重试",
			machine,
		)
	default:
		return nil
	}
}

// wrapWithBox64IfNeeded routes x86_64 Wine/wineserver binaries through the verified native
// Android Bionic arm64 box64 executable when present.
func wrapWithBox64IfNeeded(execPrep RuntimeExecPrepReport, targetBin string, args []string) (string, []string) {
	box64Bin := strings.TrimSpace(execPrep.Box64BinaryPath)
	if box64Bin == "" {
		return targetBin, args
	}
	if execPrep.WineIsX86_64 || isX86_64ELF(targetBin) {
		wrapped := make([]string, 0, 1+len(args))
		wrapped = append(wrapped, targetBin)
		wrapped = append(wrapped, args...)
		return box64Bin, wrapped
	}
	return targetBin, args
}

// cleanupStaleWineserver attempts to kill any orphaned wineserver for the same WINEPREFIX
// with a bounded 2-second timeout. Failures are logged and never block session startup.
func (s *Supervisor) cleanupStaleWineserver(ctx context.Context, execPrep RuntimeExecPrepReport, wineserverBin, winePrefixDir string, env []string) {
	cleanCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cmdPath, cmdArgs := wrapWithBox64IfNeeded(execPrep, wineserverBin, []string{"-k"})
	proc, err := s.Runner.Start(cleanCtx, CommandSpec{
		Path:   cmdPath,
		Args:   cmdArgs,
		Dir:    winePrefixDir,
		Env:    env,
		Stdout: io.Discard,
		Stderr: io.Discard,
	})
	if err != nil {
		s.logf("[WINESERVER] cleanup wineserver -k skipped (start err=%v)", err)
		return
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- proc.Wait()
	}()
	select {
	case waitErr := <-waitCh:
		if waitErr != nil {
			s.logf("[WINESERVER] cleanup wineserver -k finished (err=%v; non-blocking)", waitErr)
			return
		}
		s.logf("[WINESERVER] cleanup terminated stale wineserver for prefix=%s", winePrefixDir)
	case <-cleanCtx.Done():
		_ = proc.Kill()
		<-waitCh
		s.logf("[WINESERVER] cleanup wineserver -k timed out after 2s (non-blocking)")
	}
}

// cleanupStaleWineTmpDirs removes stale/empty `.wine-*` server socket directories under tmpDir
// after `wineserver -k` has completed, preventing stale socket lock conflicts.
func (s *Supervisor) cleanupStaleWineTmpDirs(tmpDir string) {
	cleaned := strings.TrimSpace(tmpDir)
	if cleaned == "" {
		return
	}
	matches, err := filepath.Glob(filepath.Join(cleaned, ".wine-*"))
	if err != nil || len(matches) == 0 {
		return
	}
	removed := 0
	for _, m := range matches {
		if rmErr := os.RemoveAll(m); rmErr == nil {
			removed++
		}
	}
	if removed > 0 {
		s.logf("[WINESERVER] cleanup removed %d stale .wine-* dir(s) in %s", removed, cleaned)
	}
}

func (s *Supervisor) logPrefixRegSizes(winePrefixDir string) {
	statSize := func(name string) int64 {
		info, err := os.Stat(filepath.Join(winePrefixDir, name))
		if err != nil || info.IsDir() {
			return -1
		}
		return info.Size()
	}
	s.logf("[PREFIX] system.reg=%d user.reg=%d", statSize("system.reg"), statSize("user.reg"))
}

func (s *Supervisor) terminateProcessWithWait(proc ManagedProcess, waitCh <-chan error) error {
	if proc == nil {
		return nil
	}
	// If already exited, drain immediately without signaling.
	select {
	case err := <-waitCh:
		return err
	default:
	}

	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		s.logf("[WARN] SIGTERM pid=%d failed: %v", proc.PID(), err)
	}
	grace := s.GracePeriod
	if grace <= 0 {
		grace = 2 * time.Second
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case err := <-waitCh:
		return err
	case <-timer.C:
		if killErr := proc.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) && !errors.Is(killErr, syscall.ESRCH) {
			s.logf("[WARN] SIGKILL pid=%d failed: %v", proc.PID(), killErr)
		}
		return <-waitCh
	}
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr interface{ ExitCode() int }
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

func streamFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = f.Close()
	}()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func atomicCopyFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = src.Close()
	}()

	tmpPath := dstPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
