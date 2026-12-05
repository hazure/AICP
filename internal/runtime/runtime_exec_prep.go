package runtime

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// RuntimeExecPrepReport summarizes executable permission repairs, symlink restoration,
// and canonical binary path resolution performed before spawning Wine/Box64 processes.
type RuntimeExecPrepReport struct {
	WineLoaderPath   string   `json:"wineLoaderPath"`
	WineServerPath   string   `json:"wineServerPath"`
	Box64BinaryPath  string   `json:"box64BinaryPath,omitempty"`
	WineIsX86_64     bool     `json:"wineIsX86_64,omitempty"`
	WineIsARM64EC    bool     `json:"wineIsArm64ec,omitempty"`
	ChmodFixedCount  int      `json:"chmodFixedCount"`
	RepairedSymlinks []string `json:"repairedSymlinks,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// PrepareRuntimeExecutables ensures Wine, wineserver, Unix libraries, Box64 binaries,
// and DAC Vulkan layer shared libraries have executable/traversal permissions on disk,
// materializes missing or broken `bin/wine` from `lib/wine/aarch64-unix/wine` (or `bin/wine64`),
// and resolves canonical `wine` and `wineserver` paths with case-insensitive fallback.
//
// Missing files on disk do not cause an error so unit tests with mocked CommandRunners continue
// to work cleanly; any actual permission/exec errors are caught and diagnosed on spawn.
func PrepareRuntimeExecutables(cfg SessionConfig) RuntimeExecPrepReport {
	wineRoot := strings.TrimSpace(cfg.WineRuntimeDir)
	report := RuntimeExecPrepReport{}
	if wineRoot != "" {
		wineRoot = filepath.Clean(wineRoot)
		report.WineLoaderPath = filepath.Join(wineRoot, "bin", "wine")
		report.WineServerPath = filepath.Join(wineRoot, "bin", "wineserver")
		prepareWineTree(wineRoot, &report)
	}

	if box64Dir := strings.TrimSpace(cfg.Box64Dir); box64Dir != "" {
		prepareBox64Tree(filepath.Clean(box64Dir), &report)
	}

	if dacDir := strings.TrimSpace(cfg.DACLayerDir); dacDir != "" {
		prepareSharedLibTree(filepath.Clean(dacDir), &report)
	}

	return report
}

func prepareWineTree(wineRoot string, report *RuntimeExecPrepReport) {
	info, err := os.Stat(wineRoot)
	if err != nil || !info.IsDir() {
		return
	}

	ensureDirTraversalPerm(wineRoot, report)
	subDirs := []string{
		filepath.Join(wineRoot, "bin"),
		filepath.Join(wineRoot, "lib"),
		filepath.Join(wineRoot, "lib", "wine"),
		filepath.Join(wineRoot, "lib", "wine", "aarch64-unix"),
		filepath.Join(wineRoot, "lib", "wine", "x86_64-unix"),
		filepath.Join(wineRoot, "lib", "wine", "aarch64-windows"),
		filepath.Join(wineRoot, "lib", "wine", "x86_64-windows"),
		filepath.Join(wineRoot, "lib", "wine", "i386-windows"),
		filepath.Join(wineRoot, "share"),
		filepath.Join(wineRoot, "share", "wine"),
		filepath.Join(wineRoot, "vulkan"),
		filepath.Join(wineRoot, "vulkan", "icd.d"),
		filepath.Join(wineRoot, "share", "vulkan", "icd.d"),
		filepath.Join(wineRoot, "etc", "vulkan", "icd.d"),
	}
	for _, d := range subDirs {
		ensureDirTraversalPerm(d, report)
	}

	binDir := filepath.Join(wineRoot, "bin")
	libDir := filepath.Join(wineRoot, "lib")
	x86UnixLibDir := filepath.Join(libDir, "wine", "x86_64-unix")
	armUnixLibDir := filepath.Join(libDir, "wine", "aarch64-unix")
	unixLibDir := armUnixLibDir
	if dirExists(x86UnixLibDir) {
		unixLibDir = x86UnixLibDir
	}

	// 1. Ensure all Unix libraries & native wine binaries under x86_64-unix / aarch64-unix are executable.
	ensureAllFilesExecutable(x86UnixLibDir, report)
	ensureAllFilesExecutable(armUnixLibDir, report)

	// 2. Ensure bin/wine exists if lib/wine/<arch>-unix/wine or bin/wine64 is present.
	materializeWineBinaryIfNeeded(binDir, unixLibDir, report)

	// 3. Ensure all binaries/scripts in bin/ (wineserver, wine, wine64, etc.) are executable.
	ensureAllFilesExecutable(binDir, report)

	// 4. Ensure shared libraries (*.so*) under lib/ are readable & executable for Bionic linker64.
	ensureSharedLibsExecutable(libDir, report)

	// 5. Resolve canonical wineserver & wine paths with case-insensitive fallback.
	if resolvedWS := resolveExecutableCandidate(
		[]string{
			filepath.Join(binDir, "wineserver"),
			filepath.Join(x86UnixLibDir, "wineserver"),
			filepath.Join(armUnixLibDir, "wineserver"),
		},
		binDir,
		"wineserver",
	); resolvedWS != "" {
		report.WineServerPath = resolvedWS
		ensureSingleFileExecutable(resolvedWS, report)
	}

	if resolvedWine := resolveExecutableCandidate(
		[]string{
			filepath.Join(binDir, "wine"),
			filepath.Join(x86UnixLibDir, "wine"),
			filepath.Join(armUnixLibDir, "wine"),
			filepath.Join(binDir, "wine64"),
		},
		binDir,
		"wine",
	); resolvedWine != "" {
		report.WineLoaderPath = resolvedWine
		ensureSingleFileExecutable(resolvedWine, report)
	}

	report.WineIsX86_64 = isX86_64ELF(report.WineLoaderPath) || isX86_64ELF(report.WineServerPath)
	report.WineIsARM64EC = !report.WineIsX86_64 && isARM64ECWineTree(wineRoot)
}

func prepareBox64Tree(box64Dir string, report *RuntimeExecPrepReport) {
	info, err := os.Stat(box64Dir)
	if err != nil || !info.IsDir() {
		return
	}
	ensureDirTraversalPerm(box64Dir, report)

	binDir := filepath.Join(box64Dir, "bin")
	ensureDirTraversalPerm(binDir, report)
	ensureAllFilesExecutable(binDir, report)

	usrBinDir := filepath.Join(box64Dir, "usr", "bin")
	ensureDirTraversalPerm(usrBinDir, report)
	ensureAllFilesExecutable(usrBinDir, report)

	libDir := filepath.Join(box64Dir, "lib")
	ensureDirTraversalPerm(libDir, report)
	ensureSharedLibsExecutable(libDir, report)

	entries, readErr := os.ReadDir(box64Dir)
	if readErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("read box64 dir %s: %v", box64Dir, readErr))
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(box64Dir, name)
		if isSharedLibName(lower) || lower == "box64" || isELFFile(full) {
			ensureSingleFileExecutable(full, report)
		}
	}

	if resolvedBox64 := resolveExecutableCandidate(
		[]string{
			filepath.Join(box64Dir, "box64"),
			filepath.Join(binDir, "box64"),
			filepath.Join(usrBinDir, "box64"),
		},
		box64Dir,
		"box64",
	); resolvedBox64 != "" {
		report.Box64BinaryPath = resolvedBox64
		ensureSingleFileExecutable(resolvedBox64, report)
	}
}

func prepareSharedLibTree(dir string, report *RuntimeExecPrepReport) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	ensureDirTraversalPerm(dir, report)
	ensureSharedLibsExecutable(dir, report)
}

func materializeWineBinaryIfNeeded(binDir, unixLibDir string, report *RuntimeExecPrepReport) {
	binWine := filepath.Join(binDir, "wine")
	if info, err := os.Stat(binWine); err == nil && !info.IsDir() {
		return
	}

	// Pick an authoritative fallback target for bin/wine.
	unixWine := filepath.Join(unixLibDir, "wine")
	binWine64 := filepath.Join(binDir, "wine64")
	var srcPath, relTarget string
	if info, err := os.Stat(unixWine); err == nil && !info.IsDir() {
		srcPath = unixWine
		relTarget = filepath.Join("..", "lib", "wine", filepath.Base(unixLibDir), "wine")
	} else if info, err := os.Stat(binWine64); err == nil && !info.IsDir() {
		srcPath = binWine64
		relTarget = "wine64"
	} else {
		return
	}

	if err := os.MkdirAll(binDir, 0o755); err != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("mkdir %s for bin/wine: %v", binDir, err))
		return
	}

	// Remove stale/broken symlink before recreating.
	if linfo, lerr := os.Lstat(binWine); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		if rmErr := os.Remove(binWine); rmErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("remove broken symlink %s: %v", binWine, rmErr))
			return
		}
	}

	if runtime.GOOS != "windows" {
		if linkErr := os.Symlink(relTarget, binWine); linkErr == nil {
			if st, stErr := os.Stat(binWine); stErr == nil && !st.IsDir() {
				report.RepairedSymlinks = append(report.RepairedSymlinks, binWine+" -> "+relTarget)
				ensureSingleFileExecutable(binWine, report)
				return
			}
			if rmErr := os.Remove(binWine); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				report.Warnings = append(report.Warnings, fmt.Sprintf("cleanup failed symlink %s: %v", binWine, rmErr))
			}
		} else {
			report.Warnings = append(report.Warnings, fmt.Sprintf("symlink %s -> %s failed (%v); falling back to atomic copy", binWine, relTarget, linkErr))
		}
	}

	if copyErr := atomicCopyFile(srcPath, binWine); copyErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("materialize %s from %s: %v", binWine, srcPath, copyErr))
		return
	}
	ensureSingleFileExecutable(binWine, report)
	report.RepairedSymlinks = append(report.RepairedSymlinks, binWine+" (copied from "+filepath.Base(srcPath)+")")
}

func resolveExecutableCandidate(orderedCandidates []string, fallbackDir, targetName string) string {
	for _, candidate := range orderedCandidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if fallbackDir != "" && targetName != "" {
		if matched := findCaseInsensitiveFileInDir(fallbackDir, targetName); matched != "" {
			return matched
		}
	}
	return ""
}

func findCaseInsensitiveFileInDir(dir, targetName string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), targetName) {
			continue
		}
		candidate := filepath.Join(dir, entry.Name())
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func ensureDirTraversalPerm(dir string, report *RuntimeExecPrepReport) {
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	perm := info.Mode().Perm()
	want := perm | 0o755
	if perm&0o500 != 0o500 {
		if chmodErr := os.Chmod(dir, want); chmodErr != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("chmod dir %s (%o): %v", dir, want, chmodErr))
			return
		}
		report.ChmodFixedCount++
	}
}

func ensureAllFilesExecutable(dir string, report *RuntimeExecPrepReport) {
	if runtime.GOOS == "windows" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report.Warnings = append(report.Warnings, fmt.Sprintf("readdir %s: %v", dir, err))
		}
		return
	}
	for _, entry := range entries {
		full := filepath.Join(dir, entry.Name())
		info, statErr := os.Stat(full)
		if statErr != nil || info.IsDir() {
			continue
		}
		ensureSingleFileExecutable(full, report)
	}
}

func ensureSharedLibsExecutable(dir string, report *RuntimeExecPrepReport) {
	if runtime.GOOS == "windows" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			report.Warnings = append(report.Warnings, fmt.Sprintf("readdir %s: %v", dir, err))
		}
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if !isSharedLibName(strings.ToLower(entry.Name())) {
			continue
		}
		ensureSingleFileExecutable(filepath.Join(dir, entry.Name()), report)
	}
}

func ensureSingleFileExecutable(path string, report *RuntimeExecPrepReport) {
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return
	}
	perm := info.Mode().Perm()
	if perm&0o111 == 0o111 && perm&0o444 == 0o444 {
		return
	}
	// Resolve symlinks when possible so os.Chmod updates the underlying regular file reliably.
	targetPath := path
	if resolved, evalErr := filepath.EvalSymlinks(path); evalErr == nil && resolved != "" {
		targetPath = resolved
	}
	want := perm | 0o755
	if chmodErr := os.Chmod(targetPath, want); chmodErr != nil {
		report.Warnings = append(report.Warnings, fmt.Sprintf("chmod %o %s: %v", want, targetPath, chmodErr))
		return
	}
	report.ChmodFixedCount++
}

func isSharedLibName(lowerName string) bool {
	return strings.HasSuffix(lowerName, ".so") || strings.Contains(lowerName, ".so.")
}

func isELFFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() {
		_ = f.Close()
	}()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic[0] == 0x7f && magic[1] == 'E' && magic[2] == 'L' && magic[3] == 'F'
}

// isX86_64ELF reports whether path (following symlinks) is a little-endian ELF64 x86_64 binary (EM_X86_64 = 62).
func isX86_64ELF(path string) bool {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return false
	}
	f, err := os.Open(cleaned)
	if err != nil {
		return false
	}
	defer func() {
		_ = f.Close()
	}()
	var hdr [20]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return false
	}
	// EI_CLASS=2 (ELFCLASS64), EI_DATA=1 (ELFDATA2LSB), e_machine at bytes 18..19 = 62 (0x3e).
	return hdr[4] == 2 && hdr[5] == 1 && hdr[18] == 0x3e && hdr[19] == 0x00
}

// isARM64ECWineTree reports whether wineRoot contains an ARM64EC Wine runtime
// (characterized by `lib/wine/aarch64-windows/ntdll.dll`, `lib/wine/aarch64-unix/ntdll.so`
// paired with `aarch64-windows`, or BUILD_METADATA.json declaring `enableArm64ec=true`
// in the absence of an x86_64-unix tree).
func isARM64ECWineTree(wineRoot string) bool {
	cleaned := strings.TrimSpace(wineRoot)
	if cleaned == "" {
		return false
	}
	cleaned = filepath.Clean(cleaned)
	if dirExists(filepath.Join(cleaned, "lib", "wine", "x86_64-unix")) {
		return false
	}
	if info, err := os.Stat(filepath.Join(cleaned, "lib", "wine", "aarch64-windows", "ntdll.dll")); err == nil && !info.IsDir() {
		return true
	}
	if info, err := os.Stat(filepath.Join(cleaned, "lib", "wine", "aarch64-unix", "ntdll.so")); err == nil && !info.IsDir() {
		if dirExists(filepath.Join(cleaned, "lib", "wine", "aarch64-windows")) {
			return true
		}
	}
	metaPath := filepath.Join(cleaned, "BUILD_METADATA.json")
	if raw, err := os.ReadFile(metaPath); err == nil {
		var meta map[string]any
		if json.Unmarshal(raw, &meta) == nil {
			switch v := meta["enableArm64ec"].(type) {
			case bool:
				return v
			case string:
				return strings.EqualFold(strings.TrimSpace(v), "true")
			}
		}
	}
	return false
}

// EnsureWritableTempDir ensures candidate exists and is writable by the current process;
// if candidate is empty or unwritable (e.g., `/tmp` or `/data/local/tmp` inside an Android app
// sandbox), it falls back to fallbackDir and returns usedFallback=true.
func EnsureWritableTempDir(candidate, fallbackDir string) (string, bool, error) {
	cleanedCand := strings.TrimSpace(candidate)
	if cleanedCand != "" {
		cleanedCand = filepath.Clean(cleanedCand)
		if probeDirWritable(cleanedCand) == nil {
			return cleanedCand, false, nil
		}
	}

	cleanedFallback := strings.TrimSpace(fallbackDir)
	if cleanedFallback == "" {
		return "", false, fmt.Errorf("temp dir %q is not writable and no fallback dir is configured", candidate)
	}
	cleanedFallback = filepath.Clean(cleanedFallback)
	if err := probeDirWritable(cleanedFallback); err != nil {
		return "", true, fmt.Errorf("fallback temp dir %s is not writable: %w", cleanedFallback, err)
	}
	return cleanedFallback, true, nil
}

func probeDirWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".aicr-write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	rmErr := os.Remove(name)
	if closeErr != nil {
		return closeErr
	}
	if rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return rmErr
	}
	return nil
}

// DiagnoseExecError builds a concise diagnostic string when spawning a runtime binary fails
// (especially EACCES / permission denied), reporting file mode, symlink target, mount noexec
// state, and Android W^X app_data_file exec constraints without leaking secrets.
func DiagnoseExecError(binPath string, execErr error) string {
	if execErr == nil {
		return ""
	}
	cleaned := filepath.Clean(strings.TrimSpace(binPath))
	var parts []string
	parts = append(parts, fmt.Sprintf("bin=%s", cleaned))

	if linfo, lerr := os.Lstat(cleaned); lerr != nil {
		parts = append(parts, fmt.Sprintf("lstatErr=%v", lerr))
	} else {
		parts = append(parts, fmt.Sprintf("lstatMode=%o", linfo.Mode().Perm()))
		if linfo.Mode()&os.ModeSymlink != 0 {
			if target, rerr := os.Readlink(cleaned); rerr == nil {
				parts = append(parts, fmt.Sprintf("symlinkTarget=%s", target))
			}
		}
	}

	resolved := cleaned
	if eval, evalErr := filepath.EvalSymlinks(cleaned); evalErr == nil && eval != "" {
		resolved = eval
		if resolved != cleaned {
			parts = append(parts, fmt.Sprintf("resolved=%s", resolved))
		}
	}

	var resolvedPerm os.FileMode
	if info, serr := os.Stat(resolved); serr != nil {
		parts = append(parts, fmt.Sprintf("statErr=%v", serr))
	} else {
		resolvedPerm = info.Mode().Perm()
		parts = append(parts, fmt.Sprintf("mode=%o size=%d", resolvedPerm, info.Size()))
	}

	if runtime.GOOS != "windows" {
		parts = append(parts, fmt.Sprintf("euid=%d", os.Geteuid()))
		mountPoint, noexec := detectMountNoExec(resolved, filepath.Join(string(filepath.Separator)+"proc", "mounts"))
		if mountPoint != "" {
			parts = append(parts, fmt.Sprintf("mount=%s noexec=%v", mountPoint, noexec))
		}
		if errors.Is(execErr, os.ErrPermission) {
			switch {
			case noexec:
				parts = append(parts, "hint=filesystem_mounted_noexec_move_runtime_to_internal_exec_dir")
			case resolvedPerm != 0 && resolvedPerm&0o100 == 0:
				parts = append(parts, "hint=missing_execute_bit_chmod_0755_failed")
			case isAndroidAppDataPath(resolved):
				parts = append(parts, "hint=android_wx_selinux_execute_no_trans_denied_on_app_data_file_requires_targetSdk<=28_or_nativeLibraryDir")
			}
		}
	}
	return strings.Join(parts, " ")
}

func isAndroidAppDataPath(p string) bool {
	slash := filepath.ToSlash(p)
	return strings.HasPrefix(slash, "/data/user/") || strings.HasPrefix(slash, "/data/data/")
}

func detectMountNoExec(targetPath, procMountsPath string) (string, bool) {
	f, err := os.Open(procMountsPath)
	if err != nil {
		return "", false
	}
	defer func() {
		_ = f.Close()
	}()
	return parseMountNoExec(targetPath, f)
}

func parseMountNoExec(targetPath string, r io.Reader) (string, bool) {
	cleanTarget := filepath.ToSlash(filepath.Clean(targetPath))
	bestMount := ""
	bestNoExec := false

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		mountPoint := strings.ReplaceAll(fields[1], `\040`, " ")
		if !pathMatchesMount(cleanTarget, mountPoint) {
			continue
		}
		if len(mountPoint) >= len(bestMount) {
			bestMount = mountPoint
			bestNoExec = mountOptionsHaveNoExec(fields[3])
		}
	}
	return bestMount, bestNoExec
}

func pathMatchesMount(target, mountPoint string) bool {
	if mountPoint == "/" {
		return strings.HasPrefix(target, "/")
	}
	if target == mountPoint {
		return true
	}
	return strings.HasPrefix(target, strings.TrimRight(mountPoint, "/")+"/")
}

func mountOptionsHaveNoExec(opts string) bool {
	for _, opt := range strings.Split(opts, ",") {
		if strings.TrimSpace(opt) == "noexec" {
			return true
		}
	}
	return false
}
