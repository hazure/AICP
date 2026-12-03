//go:build !windows

package runtime

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// OpenFilesLimitReport captures before/after RLIMIT_NOFILE values for RaiseOpenFilesLimit.
type OpenFilesLimitReport struct {
	BeforeCur uint64 `json:"beforeCur"`
	BeforeMax uint64 `json:"beforeMax"`
	TargetCur uint64 `json:"targetCur"`
	AfterCur  uint64 `json:"afterCur"`
	AfterMax  uint64 `json:"afterMax"`
}

// ProcessOpenFilesInfo captures open FD count and Max open files limits line from procfs.
type ProcessOpenFilesInfo struct {
	PID          int    `json:"pid"`
	OpenFDs      int    `json:"openFds"`
	MaxOpenFiles string `json:"maxOpenFiles"`
	FDErr        string `json:"fdErr,omitempty"`
	LimitsErr    string `json:"limitsErr,omitempty"`
}

// RaiseOpenFilesLimit queries RLIMIT_NOFILE, computes targetCur = min(Max, maxCap),
// unconditionally invokes syscall.Setrlimit(syscall.RLIMIT_NOFILE, &target) to clear
// Go's internal origRlimitNofile child-process restore cache, and re-reads Getrlimit.
func RaiseOpenFilesLimit(maxCap uint64) (OpenFilesLimitReport, error) {
	var report OpenFilesLimitReport

	var before syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &before); err != nil {
		return report, fmt.Errorf("getrlimit RLIMIT_NOFILE: %w", err)
	}
	report.BeforeCur = before.Cur
	report.BeforeMax = before.Max

	targetCur := before.Max
	if maxCap > 0 && targetCur > maxCap {
		targetCur = maxCap
	}
	if targetCur < before.Cur && before.Cur <= before.Max {
		targetCur = before.Cur
	}
	report.TargetCur = targetCur

	target := syscall.Rlimit{
		Cur: targetCur,
		Max: before.Max,
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &target); err != nil {
		var afterErrCheck syscall.Rlimit
		if getErr := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &afterErrCheck); getErr == nil {
			report.AfterCur = afterErrCheck.Cur
			report.AfterMax = afterErrCheck.Max
		}
		return report, fmt.Errorf("setrlimit RLIMIT_NOFILE (target=%d max=%d): %w", target.Cur, target.Max, err)
	}

	var after syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &after); err != nil {
		return report, fmt.Errorf("re-read getrlimit RLIMIT_NOFILE: %w", err)
	}
	report.AfterCur = after.Cur
	report.AfterMax = after.Max
	return report, nil
}

// InspectProcessOpenFiles inspects procfs for pid to count open FDs and read the
// "Max open files" line from limits. File handles are closed strictly via defer.
func InspectProcessOpenFiles(pid int) (ProcessOpenFilesInfo, error) {
	info := ProcessOpenFilesInfo{
		PID:     pid,
		OpenFDs: -1,
	}
	if pid <= 0 {
		return info, fmt.Errorf("invalid pid %d", pid)
	}

	procRoot := filepath.Join(string(filepath.Separator), "proc")
	pidDir := filepath.Join(procRoot, strconv.Itoa(pid))
	fdDir := filepath.Join(pidDir, "fd")
	limitsPath := filepath.Join(pidDir, "limits")

	var errs []error

	fdCount, fdErr := countDirEntries(fdDir)
	if fdErr != nil {
		info.FDErr = fdErr.Error()
		errs = append(errs, fmt.Errorf("read %s: %w", fdDir, fdErr))
	} else {
		info.OpenFDs = fdCount
	}

	maxLine, limErr := readMaxOpenFilesLine(limitsPath)
	if limErr != nil {
		info.LimitsErr = limErr.Error()
		errs = append(errs, fmt.Errorf("read %s: %w", limitsPath, limErr))
	} else {
		info.MaxOpenFiles = maxLine
	}

	return info, errors.Join(errs...)
}

func countDirEntries(dirPath string) (int, error) {
	f, err := os.Open(dirPath)
	if err != nil {
		return -1, err
	}
	defer func() {
		_ = f.Close()
	}()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return -1, err
	}
	return len(names), nil
}

func readMaxOpenFilesLine(limitsPath string) (string, error) {
	f, err := os.Open(limitsPath)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = f.Close()
	}()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(strings.ToLower(line), "max open files") {
			return line, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("max open files entry not found in %s", limitsPath)
}
