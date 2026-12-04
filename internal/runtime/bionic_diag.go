package runtime

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// TargetExecutableReport captures read-only PE architecture and sibling mod-loader probes
// for the target Windows executable before launching Bionic Wine.
type TargetExecutableReport struct {
	ExePath          string `json:"exePath"`
	Machine          string `json:"machine"`
	SizeBytes        int64  `json:"sizeBytes"`
	HasWinhttpDLL    bool   `json:"hasWinhttpDll"`
	HasDoorstopIni   bool   `json:"hasDoorstopIni"`
	HasBepInExDir    bool   `json:"hasBepInExDir"`
	ProbeUnavailable bool   `json:"probeUnavailable,omitempty"`
}

// InspectTargetExecutable performs a streaming read-only inspection of the PE header
// Machine field, file size, and sibling mod-loader files (`winhttp.dll`, `doorstop_config.ini`, `BepInEx`).
func InspectTargetExecutable(exePath, gameRootDir string) TargetExecutableReport {
	report := TargetExecutableReport{
		ExePath: exePath,
		Machine: "N/A",
	}
	cleanedExe := strings.TrimSpace(exePath)
	if cleanedExe == "" {
		report.ProbeUnavailable = true
		return report
	}

	resolvedExe := cleanedExe
	if !filepath.IsAbs(resolvedExe) && strings.TrimSpace(gameRootDir) != "" {
		candidate := filepath.Join(gameRootDir, resolvedExe)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			resolvedExe = candidate
		}
	}

	info, err := os.Stat(resolvedExe)
	if err != nil || info.IsDir() {
		report.ProbeUnavailable = true
		return report
	}
	report.SizeBytes = info.Size()
	report.Machine = readPEMachineLabel(resolvedExe)

	parentDir := filepath.Dir(resolvedExe)
	if entries, readErr := os.ReadDir(parentDir); readErr == nil {
		for _, entry := range entries {
			lower := strings.ToLower(entry.Name())
			switch lower {
			case "winhttp.dll":
				if !entry.IsDir() {
					report.HasWinhttpDLL = true
				}
			case "doorstop_config.ini":
				if !entry.IsDir() {
					report.HasDoorstopIni = true
				}
			case "bepinex":
				if entry.IsDir() {
					report.HasBepInExDir = true
				}
			}
		}
	}
	return report
}

func readPEMachineLabel(exePath string) string {
	f, err := os.Open(exePath)
	if err != nil {
		return "UNREADABLE"
	}
	defer func() { _ = f.Close() }()

	var dosHdr [64]byte
	if _, err := io.ReadFull(f, dosHdr[:]); err != nil {
		return "NON_PE"
	}
	if dosHdr[0] != 'M' || dosHdr[1] != 'Z' {
		return "NON_PE"
	}
	peOffset := int64(binary.LittleEndian.Uint32(dosHdr[0x3C:0x40]))
	if peOffset < 64 || peOffset > 16*1024*1024 {
		return "INVALID_PE_OFFSET"
	}
	if _, err := f.Seek(peOffset, io.SeekStart); err != nil {
		return "INVALID_PE_OFFSET"
	}
	var peSigAndMachine [6]byte
	if _, err := io.ReadFull(f, peSigAndMachine[:]); err != nil {
		return "TRUNCATED_PE"
	}
	if peSigAndMachine[0] != 'P' || peSigAndMachine[1] != 'E' || peSigAndMachine[2] != 0 || peSigAndMachine[3] != 0 {
		return "NON_PE_SIG"
	}
	machine := binary.LittleEndian.Uint16(peSigAndMachine[4:6])
	switch machine {
	case 0x8664:
		return "AMD64/0x8664"
	case 0x014c:
		return "i386/0x014c"
	case 0xaa64:
		return "ARM64/0xaa64"
	case 0xa641:
		return "ARM64EC/0xa641"
	default:
		return fmt.Sprintf("UNKNOWN/0x%04x", machine)
	}
}

func isSignalCrashExit(waitErr error, exitCode int) bool {
	if waitErr == nil {
		return false
	}
	if exitCode >= 128 {
		return true
	}
	lower := strings.ToLower(waitErr.Error())
	return strings.Contains(lower, "signal:") ||
		strings.Contains(lower, "segmentation fault") ||
		strings.Contains(lower, "sigsegv") ||
		strings.Contains(lower, "sigabrt") ||
		strings.Contains(lower, "sigbus") ||
		strings.Contains(lower, "sigill") ||
		strings.Contains(lower, "sigsys")
}

// defaultLogcatBinaryPath uses an explicit absolute path so Go's os/exec never calls
// exec.LookPath (which invokes faccessat2(0x1b7) and triggers Android seccomp SIGSYS).
const defaultLogcatBinaryPath = "/system/bin/logcat"

// CaptureCrashLogcatLines runs `/system/bin/logcat -d -t 120` with a 2-second timeout and returns
// up to maxLines native crash/backtrace lines. Errors are silently ignored so caller exit codes are unaffected.
func CaptureCrashLogcatLines(parentCtx context.Context, maxLines int) []string {
	if maxLines <= 0 {
		maxLines = 40
	}
	if _, statErr := os.Stat(defaultLogcatBinaryPath); statErr != nil {
		return nil
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, defaultLogcatBinaryPath, "-d", "-t", "120")
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil
	}
	return filterCrashLogcatLines(string(out), maxLines)
}

var crashLogcatKeywords = []string{
	"Fatal signal",
	"SIGSEGV",
	"backtrace",
	"#00",
	"#01",
	"#02",
	"#03",
	"#04",
	"pc ",
	"ntdll",
	"box64",
	"wine",
	"DEBUG",
}

func filterCrashLogcatLines(raw string, maxLines int) []string {
	if maxLines <= 0 {
		maxLines = 40
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	matched := make([]string, 0, maxLines)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		hit := false
		for _, kw := range crashLogcatKeywords {
			if strings.Contains(trimmed, kw) || strings.Contains(lower, strings.ToLower(kw)) {
				hit = true
				break
			}
		}
		if hit {
			matched = append(matched, trimmed)
			if len(matched) >= maxLines {
				break
			}
		}
	}
	return matched
}
