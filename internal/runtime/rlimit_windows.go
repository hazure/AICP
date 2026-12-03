//go:build windows

package runtime

import "errors"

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

// RaiseOpenFilesLimit is unsupported on Windows targets.
func RaiseOpenFilesLimit(maxCap uint64) (OpenFilesLimitReport, error) {
	return OpenFilesLimitReport{TargetCur: maxCap}, errors.New("RLIMIT_NOFILE is not supported on windows")
}

// InspectProcessOpenFiles is unsupported on Windows targets.
func InspectProcessOpenFiles(pid int) (ProcessOpenFilesInfo, error) {
	return ProcessOpenFilesInfo{PID: pid, OpenFDs: -1}, errors.New("procfs open-files inspection is not supported on windows")
}
