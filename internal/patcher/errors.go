package patcher

import "errors"

var (
	// ErrIncompatibleVersion indicates malformed PE/CLI metadata or missing target code patterns.
	ErrIncompatibleVersion = errors.New("incompatible target assembly version or structure")
	// ErrSecurityVerification indicates a pre-write circuit breaker mismatch.
	ErrSecurityVerification = errors.New("security verification failed")
	// ErrPatchConflict indicates conflicting or overlapping patch state.
	ErrPatchConflict = errors.New("patch conflict")
	// ErrBackupNotFound indicates no rollback metadata or .orig backup exists.
	ErrBackupNotFound = errors.New("rollback backup not found")
	// ErrCompatMismatch indicates the target game version does not match manifest rules.
	ErrCompatMismatch = errors.New("game version compatibility mismatch")
	// ErrMissingGameAsset indicates a required game directory, DLL, or SHA manifest is missing.
	ErrMissingGameAsset = errors.New("required game asset not found")
	// ErrModuleUnavailable indicates no enabled and available module handles the requested action type.
	ErrModuleUnavailable = errors.New("required patch module unavailable or disabled")
	// ErrHookBlocked indicates a blocking lifecycle hook aborted pipeline execution.
	ErrHookBlocked = errors.New("execution blocked by lifecycle hook")
	// ErrSandboxViolation indicates a manifest target violated path traversal, symlink, or protected-path rules.
	ErrSandboxViolation = errors.New("sandbox policy violation")
)
