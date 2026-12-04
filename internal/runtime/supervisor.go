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

// FEXMountReport summarizes idempotent ARM64EC/WoW64 FEX DLL and optional unixlib mounting
// into system32, `<wineDir>/lib/wine/aarch64-windows`, and `<wineDir>/lib/wine/aarch64-unix`.
type FEXMountReport struct {
	CopiedCount     int      `json:"copiedCount"`
	SkippedCount    int      `json:"skippedCount"`
	MountedDLLs     []string `json:"mountedDlls,omitempty"`
	MountedUnixLibs []string `json:"mountedUnixLibs,omitempty"`
	ECSha8          string   `json:"ecSha8,omitempty"`
	WowSha8         string   `json:"wowSha8,omitempty"`
	CacheCleared    bool     `json:"cacheCleared,omitempty"`
	System32Dir     string   `json:"system32Dir"`
	WineAarch64Dir  string   `json:"wineAarch64Dir,omitempty"`
	WineUnixDir     string   `json:"wineUnixDir,omitempty"`
}

// DefaultFEXDLLNames lists the ARM64EC and WoW64 FEX emulator PE DLLs required by Bionic Wine.
var DefaultFEXDLLNames = []string{"libarm64ecfex.dll", "libwow64fex.dll"}

// DefaultFEXUnixLibNames lists optional Bionic unixlib shared objects paired with FEXCore.
var DefaultFEXUnixLibNames = []string{"libarm64ecfex.so", "libwow64fex.so"}

// LaunchResult summarizes a completed or stopped Bionic Wine runtime session.
type LaunchResult struct {
	SessionID         string                 `json:"sessionId"`
	ExitCode          int                    `json:"exitCode"`
	GPU               GpuProbeResult         `json:"gpu"`
	PrefixInitialized bool                   `json:"prefixInitialized"`
	Translator        string                 `json:"translator,omitempty"`
	ComponentVerify   *ComponentVerifyReport `json:"componentVerify,omitempty"`
	DXVK              DXVKMountReport        `json:"dxvk"`
	FEX               FEXMountReport         `json:"fex,omitempty"`
	Box64             *Box64MountReport      `json:"box64,omitempty"`
	DisplaySocketPath string                 `json:"displaySocketPath,omitempty"`
	InputSocketPath   string                 `json:"inputSocketPath,omitempty"`
}

// Supervisor orchestrates Bionic Wine, wineserver, wineboot convergence, DXVK mounting,
// DAC IPC sockets, and dual-stream log capture.
type Supervisor struct {
	Runner            CommandRunner
	Probe             SystemProbe
	Registry          *Registry
	Emitter           *NDJSONEmitter
	DisplayHandler    FDMessageHandler
	InputBridgeWriter io.Writer
	GracePeriod       time.Duration
	PrefixTimeout     time.Duration
	PrefixPollPeriod  time.Duration

	wineserverPID    atomic.Int64
	diagMu           sync.Mutex
	queueDiagOnce    *sync.Once
	activeQueueTrace *QueueTraceCollector
}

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
		PrefixTimeout:    25 * time.Second,
		PrefixPollPeriod: 100 * time.Millisecond,
	}
}

// EnsureWinePrefixLayout ensures `<prefix>/drive_c/windows/system32`, `<prefix>/dosdevices/c:`
// (`../drive_c`), and `<prefix>/dosdevices/z:` (`/`) exist as real symlinks, repairing any
// PRoot `--link2symlink` fake regular file or broken symlink.
func EnsureWinePrefixLayout(prefixDir string) error {
	cleaned := strings.TrimSpace(prefixDir)
	if cleaned == "" {
		return errors.New("winePrefixDir is required")
	}
	system32Dir := filepath.Join(cleaned, "drive_c", "windows", "system32")
	if err := os.MkdirAll(system32Dir, 0o755); err != nil {
		return fmt.Errorf("create drive_c/windows/system32: %w", err)
	}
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
	if HasConvergedPrefix(cfg.WinePrefixDir) {
		return false, nil
	}

	wineBin := filepath.Join(cfg.WineRuntimeDir, "bin", "wine")
	bootEnv := AppendWinebootDebugChannels(env)
	bootEnv = append(bootEnv, "WINEDLLOVERRIDES=mscoree,mshtml=d")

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
		Path:   wineBin,
		Args:   []string{"wineboot", "-u"},
		Dir:    cfg.WinePrefixDir,
		Env:    bootEnv,
		Stdout: outW,
		Stderr: errW,
	})
	if err != nil {
		_ = outW.Close()
		_ = errW.Close()
		streamWG.Wait()
		return false, fmt.Errorf("start wineboot -u: %w", err)
	}

	waitCh := make(chan error, 1)
	go func() {
		waitErr := proc.Wait()
		_ = outW.Close()
		_ = errW.Close()
		waitCh <- waitErr
	}()

	timeout := s.PrefixTimeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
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
			return true, nil
		}
		return false, fmt.Errorf("wineboot -u exited with error: %w", procErr)
	}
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

// MountFEXDLLs recursively scans fexDir (root and common subdirs such as
// `lib/wine/aarch64-windows`, `system32`, `aarch64-unix`, etc.) for `libarm64ecfex.dll`
// and `libwow64fex.dll` (plus optional `libarm64ecfex.so` / `libwow64fex.so`), comparing
// both file size and streaming SHA-256 and forcing atomic overwrite whenever mismatched.
func MountFEXDLLs(fexDir, winePrefixDir, wineRuntimeDir string) (FEXMountReport, error) {
	system32Dir := filepath.Join(winePrefixDir, "drive_c", "windows", "system32")
	report := FEXMountReport{System32Dir: system32Dir}

	allWanted := make([]string, 0, len(DefaultFEXDLLNames)+len(DefaultFEXUnixLibNames))
	allWanted = append(allWanted, DefaultFEXDLLNames...)
	allWanted = append(allWanted, DefaultFEXUnixLibNames...)
	matched, err := scanMatchingRuntimeFiles(fexDir, allWanted)
	if err != nil {
		return report, err
	}
	if len(matched) == 0 {
		return report, nil
	}

	if err := os.MkdirAll(system32Dir, 0o755); err != nil {
		return report, fmt.Errorf("create system32 dir: %w", err)
	}

	var wineAarch64Dir string
	var wineUnixDir string
	if strings.TrimSpace(wineRuntimeDir) != "" {
		candidateWin := filepath.Join(wineRuntimeDir, "lib", "wine", "aarch64-windows")
		if mkErr := os.MkdirAll(candidateWin, 0o755); mkErr == nil {
			wineAarch64Dir = candidateWin
		}
		candidateUnix := filepath.Join(wineRuntimeDir, "lib", "wine", "aarch64-unix")
		if mkErr := os.MkdirAll(candidateUnix, 0o755); mkErr == nil {
			wineUnixDir = candidateUnix
		}
	}

	for _, dllName := range DefaultFEXDLLNames {
		srcPath, ok := matched[dllName]
		if !ok {
			continue
		}
		copied, srcHash, copyErr := copyRuntimeFileIfChanged(srcPath, system32Dir, dllName, 0)
		if copyErr != nil {
			return report, copyErr
		}
		switch strings.ToLower(dllName) {
		case "libarm64ecfex.dll":
			report.ECSha8 = shortSHA8(srcHash)
		case "libwow64fex.dll":
			report.WowSha8 = shortSHA8(srcHash)
		}
		if copied {
			report.CopiedCount++
		} else {
			report.SkippedCount++
		}
		report.MountedDLLs = append(report.MountedDLLs, dllName)

		if wineAarch64Dir != "" {
			copiedWine, _, wineCopyErr := copyRuntimeFileIfChanged(srcPath, wineAarch64Dir, dllName, 0)
			if wineCopyErr == nil {
				report.WineAarch64Dir = wineAarch64Dir
				if copiedWine {
					report.CopiedCount++
				} else {
					report.SkippedCount++
				}
			}
		}
	}

	if wineUnixDir != "" {
		for _, soName := range DefaultFEXUnixLibNames {
			srcPath, ok := matched[soName]
			if !ok {
				continue
			}
			copiedUnix, _, unixCopyErr := copyRuntimeFileIfChanged(srcPath, wineUnixDir, soName, 0o755)
			if unixCopyErr != nil {
				return report, unixCopyErr
			}
			report.WineUnixDir = wineUnixDir
			report.MountedUnixLibs = append(report.MountedUnixLibs, soName)
			if copiedUnix {
				report.CopiedCount++
			} else {
				report.SkippedCount++
			}
		}
	}

	if report.CopiedCount > 0 {
		if cleared, _ := cleanFEXCacheDirs(winePrefixDir); cleared > 0 {
			report.CacheCleared = true
		}
	}

	return report, nil
}

// cleanFEXCacheDirs removes stale FEX JIT code caches under `<prefix>/drive_c/users/*/AppData/Local/fex-emu`.
func cleanFEXCacheDirs(winePrefixDir string) (int, error) {
	pattern := filepath.Join(winePrefixDir, "drive_c", "users", "*", "AppData", "Local", "fex-emu")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return 0, err
	}
	cleared := 0
	for _, match := range matches {
		if rmErr := os.RemoveAll(match); rmErr == nil {
			cleared++
		}
	}
	return cleared, nil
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

	var vulkanShimDir string
	var xdgRuntimeDir string
	var waylandDisplay string
	var waylandStub *WaylandStub
	if strings.TrimSpace(cfg.WinePrefixDir) != "" {
		if err := EnsureWinePrefixLayout(cfg.WinePrefixDir); err != nil {
			return nil, fmt.Errorf("ensure wineprefix layout: %w", err)
		}
		candidateShimDir := filepath.Join(cfg.WinePrefixDir, ".aicl_vulkan_shim")
		if _, shimErr := EnsureVulkanShimDir(candidateShimDir, DefaultAndroidVulkanLoaderPath); shimErr != nil {
			s.logf("[WARN] failed preparing vulkan shim dir %s: %v", candidateShimDir, shimErr)
		} else {
			vulkanShimDir = candidateShimDir
		}
		candidateXdg := filepath.Join(cfg.WinePrefixDir, ".xdg_runtime")
		wlStub, wlErr := StartWaylandStub(ipcCtx, candidateXdg, DefaultWaylandDisplayName, logicalW, logicalH, func(e error) {
			s.logf("[WAYLAND_STUB][WARN] %v", e)
		})
		if wlErr != nil {
			s.logf("[WAYLAND_STUB][WARN] failed starting headless wayland stub: %v", wlErr)
		} else {
			waylandStub = wlStub
			wlStub.SetLogger(func(msg string) {
				s.logf("%s", msg)
			})
			xdgRuntimeDir = candidateXdg
			waylandDisplay = DefaultWaylandDisplayName
			s.logf("[WAYLAND_STUB] listening on %s (%dx%d)", wlStub.SocketPath(), logicalW, logicalH)
			defer func() {
				if closeErr := waylandStub.Close(); closeErr != nil {
					s.logf("[WAYLAND_STUB][WARN] close error: %v", closeErr)
				}
			}()
		}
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

	translatorMode := ResolveTranslatorMode(cfg, baseEnv)
	var builtEnv *BuiltBionicEnv
	var err error
	if translatorMode == TranslatorBox64 {
		builtEnv, err = BuildBox64Env(Box64EnvOptions{
			Session:        cfg,
			GPU:            gpu,
			BaseEnv:        baseEnv,
			VulkanShimDir:  vulkanShimDir,
			XDGRuntimeDir:  xdgRuntimeDir,
			WaylandDisplay: waylandDisplay,
			SelfLibDir:     selfLibDir,
			ExtraLibsDir:   extraLibsDir,
			Box64Dir:       cfg.Box64Dir,
		})
	} else {
		builtEnv, err = BuildBionicEnv(BionicEnvOptions{
			Session:        cfg,
			GPU:            gpu,
			BaseEnv:        baseEnv,
			VulkanShimDir:  vulkanShimDir,
			XDGRuntimeDir:  xdgRuntimeDir,
			WaylandDisplay: waylandDisplay,
			SelfLibDir:     selfLibDir,
			ExtraLibsDir:   extraLibsDir,
		})
	}
	if err != nil {
		return nil, err
	}
	for _, w := range builtEnv.Warnings {
		s.logf("[WARN] %s", w)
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
	if tmpDir := strings.TrimSpace(builtEnv.EnvMap["TMPDIR"]); tmpDir != "" {
		if err := os.MkdirAll(tmpDir, 0o755); err != nil {
			return nil, fmt.Errorf("create runtime tmp dir: %w", err)
		}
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

	wineserverBin := filepath.Join(cfg.WineRuntimeDir, "bin", "wineserver")
	s.cleanupStaleWineserver(ctx, wineserverBin, cfg.WinePrefixDir, builtEnv.EnvSlice)
	s.cleanupStaleWineTmpDirs(builtEnv.EnvMap["TMPDIR"])
	wsOutR, wsOutW := io.Pipe()
	wsErrR, wsErrW := io.Pipe()
	var wsStreamWG sync.WaitGroup
	wsStreamWG.Add(2)
	go s.streamLines("wineserver:out", wsOutR, &wsStreamWG)
	go s.streamLinesWithTrace("wineserver:err", wsErrR, &wsStreamWG, queueTrace, "srv", nil)

	wsProc, err := s.Runner.Start(ctx, CommandSpec{
		Path:   wineserverBin,
		Args:   []string{"-f", "-p"},
		Dir:    cfg.WinePrefixDir,
		Env:    builtEnv.EnvSlice,
		Stdout: wsOutW,
		Stderr: wsErrW,
	})
	if err != nil {
		_ = wsOutW.Close()
		_ = wsErrW.Close()
		wsStreamWG.Wait()
		return nil, fmt.Errorf("start wineserver: %w", err)
	}
	if wsProc.PID() > 0 {
		s.wineserverPID.Store(int64(wsProc.PID()))
	}
	wsWaitCh := make(chan error, 1)
	go func() {
		wsWaitCh <- wsProc.Wait()
	}()
	defer func() {
		_ = s.terminateProcessWithWait(wsProc, wsWaitCh)
		_ = wsOutW.Close()
		_ = wsErrW.Close()
		wsStreamWG.Wait()
	}()

	var fexReport FEXMountReport
	var box64Report *Box64MountReport
	if translatorMode == TranslatorBox64 {
		box64Src := strings.TrimSpace(cfg.Box64Dir)
		if box64Src == "" {
			box64Src = strings.TrimSpace(builtEnv.EnvMap[EnvBox64Dir])
		}
		mountedBox64, boxErr := MountBox64DLLs(box64Src, cfg.WinePrefixDir, cfg.WineRuntimeDir)
		if boxErr != nil {
			return nil, boxErr
		}
		box64Report = &mountedBox64
		if len(mountedBox64.MountedDLLs) > 0 {
			s.logf("[BOX64] mountedDlls=%s wowBox64Sha=%s copied=%d skipped=%d system32=%s wineAarch64=%s",
				strings.Join(mountedBox64.MountedDLLs, ","),
				mountedBox64.WowBox64Sha8,
				mountedBox64.CopiedCount,
				mountedBox64.SkippedCount,
				mountedBox64.System32Dir,
				mountedBox64.WineAarch64Dir)
		}
	} else {
		fexReport, err = MountFEXDLLs(cfg.FEXRootFS, cfg.WinePrefixDir, cfg.WineRuntimeDir)
		if err != nil {
			return nil, err
		}
		if len(fexReport.MountedDLLs) > 0 || len(fexReport.MountedUnixLibs) > 0 {
			s.logf("[FEX] mountedDlls=%s ecSha=%s wowSha=%s mountedUnixLibs=%s copied=%d skipped=%d cacheCleared=%v system32=%s wineAarch64=%s wineUnix=%s",
				strings.Join(fexReport.MountedDLLs, ","),
				fexReport.ECSha8,
				fexReport.WowSha8,
				strings.Join(fexReport.MountedUnixLibs, ","),
				fexReport.CopiedCount,
				fexReport.SkippedCount,
				fexReport.CacheCleared,
				fexReport.System32Dir,
				fexReport.WineAarch64Dir,
				fexReport.WineUnixDir)
		}
	}

	prefixInit, err := s.InitPrefix(ctx, cfg, builtEnv.EnvSlice)
	if err != nil {
		return nil, err
	}

	if translatorMode == TranslatorBox64 {
		if regChanged, regErr := EnsureBox64Registry(cfg.WinePrefixDir); regErr != nil {
			s.logf("[BOX64][REG][WARN] ensure Box64 registry failed: %v", regErr)
		} else {
			s.logf("[BOX64][REG] ensured Wow64 x86=wowbox64.dll registry entry (changed=%v)", regChanged)
		}
	} else {
		if regChanged, regErr := EnsureFEXRegistry(cfg.WinePrefixDir); regErr != nil {
			s.logf("[FEX][REG][WARN] ensure FEX registry failed: %v", regErr)
		} else {
			s.logf("[FEX][REG] ensured Wow64 amd64/x86 FEX registry entries (changed=%v)", regChanged)
		}
	}

	if wlRegChanged, wlRegErr := EnsureWaylandDriverRegistry(cfg.WinePrefixDir); wlRegErr != nil {
		s.logf("[WAYLAND][REG][WARN] ensure Wayland graphics driver registry failed: %v", wlRegErr)
	} else {
		s.logf("[WAYLAND][REG] ensured [Software\\\\Wine\\\\Drivers] Graphics=wayland in user.reg (changed=%v)", wlRegChanged)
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

	wineBin := filepath.Join(cfg.WineRuntimeDir, "bin", "wine")
	gameOutR, gameOutW := io.Pipe()
	gameErrR, gameErrW := io.Pipe()
	var gameStreamWG sync.WaitGroup
	gameStreamWG.Add(2)
	go s.streamLines("wine:out", gameOutR, &gameStreamWG)
	go s.streamLines("wine:err", gameErrR, &gameStreamWG)

	gameProc, err := s.Runner.Start(ctx, CommandSpec{
		Path:   wineBin,
		Args:   []string{cfg.ExecutablePath},
		Dir:    cfg.GameRootDir,
		Env:    builtEnv.EnvSlice,
		Stdout: gameOutW,
		Stderr: gameErrW,
	})
	if err != nil {
		_ = gameOutW.Close()
		_ = gameErrW.Close()
		gameStreamWG.Wait()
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
		FEX:               fexReport,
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

func (s *Supervisor) logf(format string, args ...any) {
	if s.Emitter != nil {
		s.Emitter.Logf(format, args...)
	}
}

// cleanupStaleWineserver attempts to kill any orphaned wineserver for the same WINEPREFIX
// with a bounded 2-second timeout. Failures are logged and never block session startup.
func (s *Supervisor) cleanupStaleWineserver(ctx context.Context, wineserverBin, winePrefixDir string, env []string) {
	cleanCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	proc, err := s.Runner.Start(cleanCtx, CommandSpec{
		Path:   wineserverBin,
		Args:   []string{"-k"},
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
