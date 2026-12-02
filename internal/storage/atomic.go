package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/hazure/aicp/internal/perf"
)

// ErrCircuitBreaker indicates that pre-write byte verification at a target offset failed.
var ErrCircuitBreaker = errors.New("pre-write signature mismatch")

// PatchRegion represents an equal-length, non-overlapping in-place replacement slice.
type PatchRegion struct {
	Offset      int64
	Expected    []byte
	Replacement []byte
}

// AtomicPatchOutcome captures hashes and backup status of an atomic region replacement.
type AtomicPatchOutcome struct {
	OriginalSHA256 string
	PatchedSHA256  string
	FileSize       int64
	BackupPath     string
	CreatedBackup  bool
}

// CopyFileAtomic streams srcPath to a temporary file in dstPath's directory, syncs it,
// verifies byte-count and SHA-256 parity, and atomically renames it onto dstPath.
func CopyFileAtomic(srcPath, dstPath string, mode os.FileMode) (written int64, shaHex string, err error) {
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return 0, "", fmt.Errorf("stat source %q: %w", srcPath, err)
	}
	if !srcInfo.Mode().IsRegular() {
		return 0, "", fmt.Errorf("source %q is not a regular file", srcPath)
	}
	if mode == 0 {
		mode = srcInfo.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
	}

	srcFile, err := os.Open(srcPath)
	if err != nil {
		return 0, "", fmt.Errorf("open source %q: %w", srcPath, err)
	}
	defer func() {
		if closeErr := srcFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close source %q: %w", srcPath, closeErr)
		}
	}()

	srcHash := sha256.New()
	written, shaHex, err = WriteFileAtomicStream(dstPath, mode, func(w io.Writer) error {
		pool := perf.DefaultPool()
		bufPtr := pool.Acquire()
		defer pool.Release(bufPtr)

		mw := io.MultiWriter(w, srcHash)
		n, copyErr := io.CopyBuffer(mw, srcFile, *bufPtr)
		if copyErr != nil {
			return fmt.Errorf("stream copy %q: %w", srcPath, copyErr)
		}
		if n != srcInfo.Size() {
			return fmt.Errorf("copied byte count mismatch for %q: expected %d, got %d", srcPath, srcInfo.Size(), n)
		}
		return nil
	})
	if err != nil {
		return 0, "", err
	}
	expectedHash := hex.EncodeToString(srcHash.Sum(nil))
	if shaHex != expectedHash {
		return 0, "", fmt.Errorf("atomic copy checksum mismatch for %q: expected %s, got %s", dstPath, expectedHash, shaHex)
	}
	return written, shaHex, nil
}

// WriteFileAtomicStream creates a same-directory temp file, calls writeFn, syncs to disk,
// verifies the final file size equals bytes written, and atomically renames onto dstPath.
func WriteFileAtomicStream(dstPath string, mode os.FileMode, writeFn func(w io.Writer) error) (written int64, shaHex string, err error) {
	if writeFn == nil {
		return 0, "", fmt.Errorf("write callback is nil")
	}
	if mode == 0 {
		mode = 0o644
	}
	cleanDst := filepath.Clean(dstPath)
	dir := filepath.Dir(cleanDst)
	base := filepath.Base(cleanDst)

	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		return 0, "", fmt.Errorf("create parent directory %q: %w", dir, mkErr)
	}

	tmpFile, err := os.CreateTemp(dir, fmt.Sprintf(".%s.*.tmp", base))
	if err != nil {
		return 0, "", fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpName := tmpFile.Name()
	tmpClosed := false
	renamed := false
	defer func() {
		if !tmpClosed {
			if closeErr := tmpFile.Close(); closeErr != nil && err == nil {
				err = fmt.Errorf("close temp file %q: %w", tmpName, closeErr)
			}
		}
		if !renamed {
			if rmErr := os.Remove(tmpName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && err == nil {
				err = fmt.Errorf("remove temp file %q: %w", tmpName, rmErr)
			}
		}
	}()

	if chmodErr := tmpFile.Chmod(mode); chmodErr != nil {
		return 0, "", fmt.Errorf("chmod temp file %q: %w", tmpName, chmodErr)
	}

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(tmpFile, hasher)}
	if writeErr := writeFn(cw); writeErr != nil {
		return 0, "", writeErr
	}
	if syncErr := tmpFile.Sync(); syncErr != nil {
		return 0, "", fmt.Errorf("sync temp file %q: %w", tmpName, syncErr)
	}
	if closeErr := tmpFile.Close(); closeErr != nil {
		tmpClosed = true
		return 0, "", fmt.Errorf("close temp file %q: %w", tmpName, closeErr)
	}
	tmpClosed = true

	tmpInfo, statErr := os.Stat(tmpName)
	if statErr != nil {
		return 0, "", fmt.Errorf("stat temp file %q: %w", tmpName, statErr)
	}
	if tmpInfo.Size() != cw.n {
		return 0, "", fmt.Errorf("size verification failed for %q: wrote %d bytes, stat reports %d", tmpName, cw.n, tmpInfo.Size())
	}

	if renameErr := os.Rename(tmpName, cleanDst); renameErr != nil {
		return 0, "", fmt.Errorf("atomic rename %q -> %q: %w", tmpName, cleanDst, renameErr)
	}
	renamed = true
	return cw.n, hex.EncodeToString(hasher.Sum(nil)), nil
}

// PatchRegionsAtomic verifies pre-write expectations, optionally writes an atomic backup,
// streams targetPath into a same-directory temp file with exact equal-length replacements,
// verifies file-size invariance, and atomically replaces targetPath.
func PatchRegionsAtomic(targetPath string, regions []PatchRegion, backupPath string) (outcome AtomicPatchOutcome, err error) {
	if len(regions) == 0 {
		return AtomicPatchOutcome{}, fmt.Errorf("no patch regions supplied")
	}

	cleanTarget := filepath.Clean(targetPath)
	info, err := os.Stat(cleanTarget)
	if err != nil {
		return AtomicPatchOutcome{}, fmt.Errorf("stat target %q: %w", cleanTarget, err)
	}
	if !info.Mode().IsRegular() {
		return AtomicPatchOutcome{}, fmt.Errorf("target %q is not a regular file", cleanTarget)
	}
	fileSize := info.Size()

	sorted := make([]PatchRegion, len(regions))
	copy(sorted, regions)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Offset < sorted[j].Offset
	})

	var prevEnd int64
	for _, reg := range sorted {
		if len(reg.Expected) == 0 || len(reg.Expected) != len(reg.Replacement) {
			return AtomicPatchOutcome{}, fmt.Errorf("patch invariant violated at offset 0x%X: replacement length mismatch", reg.Offset)
		}
		if reg.Offset < 0 || reg.Offset+int64(len(reg.Replacement)) > fileSize {
			return AtomicPatchOutcome{}, fmt.Errorf("patch offset 0x%X (len=%d) exceeds file bounds (%d)", reg.Offset, len(reg.Replacement), fileSize)
		}
		if reg.Offset < prevEnd {
			return AtomicPatchOutcome{}, fmt.Errorf("overlapping patch region detected near offset 0x%X", reg.Offset)
		}
		prevEnd = reg.Offset + int64(len(reg.Replacement))
	}

	// Pre-write verification BEFORE creating backup or touching target directory.
	if err := verifyExpectedRegions(cleanTarget, sorted); err != nil {
		return AtomicPatchOutcome{}, err
	}

	createdBackup := false
	if backupPath != "" {
		cleanBak := filepath.Clean(backupPath)
		if _, statErr := os.Stat(cleanBak); errors.Is(statErr, os.ErrNotExist) {
			if _, _, copyErr := CopyFileAtomic(cleanTarget, cleanBak, info.Mode().Perm()); copyErr != nil {
				return AtomicPatchOutcome{}, fmt.Errorf("create backup %q: %w", cleanBak, copyErr)
			}
			createdBackup = true
		} else if statErr != nil {
			return AtomicPatchOutcome{}, fmt.Errorf("stat backup %q: %w", cleanBak, statErr)
		}
		outcome.BackupPath = cleanBak
	}
	outcome.CreatedBackup = createdBackup
	outcome.FileSize = fileSize

	defer func() {
		if err != nil && createdBackup && outcome.BackupPath != "" {
			if rmErr := os.Remove(outcome.BackupPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("cleanup backup %q after failure: %w", outcome.BackupPath, rmErr))
			}
		}
	}()

	srcFile, err := os.Open(cleanTarget)
	if err != nil {
		return AtomicPatchOutcome{}, fmt.Errorf("open target %q for patching: %w", cleanTarget, err)
	}
	srcClosed := false
	defer func() {
		if !srcClosed {
			if closeErr := srcFile.Close(); closeErr != nil && err == nil {
				err = fmt.Errorf("close target %q: %w", cleanTarget, closeErr)
			}
		}
	}()

	origHash := sha256.New()
	maxRegLen := 0
	for _, reg := range sorted {
		if len(reg.Expected) > maxRegLen {
			maxRegLen = len(reg.Expected)
		}
	}
	written, patchedSHA, err := WriteFileAtomicStream(cleanTarget, info.Mode().Perm(), func(w io.Writer) error {
		pool := perf.DefaultPool()
		bufPtr := pool.Acquire()
		defer pool.Release(bufPtr)
		buf := *bufPtr

		var scratchBuf []byte
		if maxRegLen <= len(buf) {
			scratchBuf = buf
		} else {
			scratchBuf = make([]byte, maxRegLen)
		}

		var cursor int64
		for _, reg := range sorted {
			gap := reg.Offset - cursor
			if gap > 0 {
				gapReader := io.LimitReader(srcFile, gap)
				if _, copyErr := io.CopyBuffer(io.MultiWriter(w, origHash), gapReader, buf); copyErr != nil {
					return fmt.Errorf("stream pre-patch gap: %w", copyErr)
				}
			}
			origSlice := scratchBuf[:len(reg.Expected)]
			if _, readErr := io.ReadFull(srcFile, origSlice); readErr != nil {
				return fmt.Errorf("read target region at 0x%X: %w", reg.Offset, readErr)
			}
			if !bytes.Equal(origSlice, reg.Expected) {
				return fmt.Errorf("%w at offset 0x%X during stream write", ErrCircuitBreaker, reg.Offset)
			}
			if _, hashErr := origHash.Write(origSlice); hashErr != nil {
				return fmt.Errorf("hash original slice: %w", hashErr)
			}
			if _, wErr := w.Write(reg.Replacement); wErr != nil {
				return fmt.Errorf("write replacement at 0x%X: %w", reg.Offset, wErr)
			}
			cursor = reg.Offset + int64(len(reg.Replacement))
		}
		if _, copyErr := io.CopyBuffer(io.MultiWriter(w, origHash), srcFile, buf); copyErr != nil {
			return fmt.Errorf("stream trailing bytes: %w", copyErr)
		}
		// Close srcFile BEFORE WriteFileAtomicStream executes os.Rename(tmpPath, cleanTarget)
		// to prevent Windows/Wine file-handle lock conflicts (Access is denied).
		srcClosed = true
		if closeErr := srcFile.Close(); closeErr != nil {
			return fmt.Errorf("close target %q before atomic rename: %w", cleanTarget, closeErr)
		}
		return nil
	})
	if err != nil {
		return AtomicPatchOutcome{}, err
	}
	if written != fileSize {
		return AtomicPatchOutcome{}, fmt.Errorf("zero-shift size invariant violated for %q: expected %d, got %d", cleanTarget, fileSize, written)
	}

	outcome.OriginalSHA256 = hex.EncodeToString(origHash.Sum(nil))
	outcome.PatchedSHA256 = patchedSHA
	return outcome, nil
}

func verifyExpectedRegions(targetPath string, regions []PatchRegion) (err error) {
	f, err := os.Open(targetPath)
	if err != nil {
		return fmt.Errorf("open %q for pre-write verification: %w", targetPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q after verification: %w", targetPath, closeErr)
		}
	}()

	maxLen := 0
	for _, reg := range regions {
		if len(reg.Expected) > maxLen {
			maxLen = len(reg.Expected)
		}
	}
	pool := perf.DefaultPool()
	bufPtr := pool.Acquire()
	defer pool.Release(bufPtr)
	scratch := *bufPtr
	if maxLen > len(scratch) {
		scratch = make([]byte, maxLen)
	}

	for _, reg := range regions {
		buf := scratch[:len(reg.Expected)]
		if _, readErr := f.ReadAt(buf, reg.Offset); readErr != nil {
			return fmt.Errorf("read %q at offset 0x%X: %w", targetPath, reg.Offset, readErr)
		}
		if !bytes.Equal(buf, reg.Expected) {
			return fmt.Errorf("%w at offset 0x%X (circuit breaker triggered)", ErrCircuitBreaker, reg.Offset)
		}
	}
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (cw *countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	return n, err
}
