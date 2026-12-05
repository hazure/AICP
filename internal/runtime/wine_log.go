package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// WineLogFileName is the canonical container runtime log filename.
	WineLogFileName = "wine.log"

	// DefaultWineLogMaxBackups caps rotated historical logs (wine.1.log .. wine.3.log).
	DefaultWineLogMaxBackups = 3

	// EnvWineLogDir optionally provides the sandbox log directory when SessionConfig.LogDir is empty.
	EnvWineLogDir = "AICL_LOGS_DIR"

	// EnvWineLogRotated flags that the host launcher already rotated wine.log for this launch.
	EnvWineLogRotated = "AICL_LOG_ROTATED"
)

// WineLogBackupName returns the indexed backup filename (e.g. "wine.1.log").
func WineLogBackupName(index int) string {
	return fmt.Sprintf("wine.%d.log", index)
}

// RotateWineLogs rotates runtime log files in reverse index order before a new launch:
// wine.(N-1).log -> wine.N.log ... wine.2.log -> wine.3.log, wine.1.log -> wine.2.log, wine.log -> wine.1.log.
// Any existing file at the upper retention bound wine.N.log is removed first to enforce the cap and avoid overwrite errors.
func RotateWineLogs(logDir string, maxBackups int) error {
	cleanDir := strings.TrimSpace(logDir)
	if cleanDir == "" {
		return errors.New("logDir is required")
	}
	if maxBackups <= 0 {
		maxBackups = DefaultWineLogMaxBackups
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return fmt.Errorf("create log dir %s: %w", cleanDir, err)
	}

	oldestPath := filepath.Join(cleanDir, WineLogBackupName(maxBackups))
	if err := os.Remove(oldestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove oldest log %s: %w", oldestPath, err)
	}

	for i := maxBackups - 1; i >= 1; i-- {
		src := filepath.Join(cleanDir, WineLogBackupName(i))
		dst := filepath.Join(cleanDir, WineLogBackupName(i+1))
		if err := renameIfExists(src, dst); err != nil {
			return err
		}
	}

	currentPath := filepath.Join(cleanDir, WineLogFileName)
	firstBackup := filepath.Join(cleanDir, WineLogBackupName(1))
	if err := renameIfExists(currentPath, firstBackup); err != nil {
		return err
	}
	return nil
}

// RotateAndOpenWineLog performs reverse-index rotation and opens a fresh wine.log for the new launch.
func RotateAndOpenWineLog(logDir string, maxBackups int) (*os.File, string, error) {
	if err := RotateWineLogs(logDir, maxBackups); err != nil {
		return nil, "", err
	}
	return OpenWineLogFile(logDir, false)
}

// OpenWineLogFile opens wine.log in logDir (append=true when host already rotated for this launch).
func OpenWineLogFile(logDir string, appendMode bool) (*os.File, string, error) {
	cleanDir := strings.TrimSpace(logDir)
	if cleanDir == "" {
		return nil, "", errors.New("logDir is required")
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return nil, "", fmt.Errorf("create log dir %s: %w", cleanDir, err)
	}
	target := filepath.Join(cleanDir, WineLogFileName)
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(target, flags, 0o644)
	if err != nil {
		return nil, "", fmt.Errorf("open wine log %s: %w", target, err)
	}
	return f, target, nil
}

func renameIfExists(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat log %s: %w", src, err)
	}
	if info.IsDir() {
		return fmt.Errorf("refusing to rotate directory %s", src)
	}
	if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("remove rotation target %s: %w", dst, rmErr)
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("rotate %s -> %s: %w", src, dst, err)
	}
	return nil
}
