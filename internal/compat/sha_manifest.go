package compat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hazure/aicp/internal/storage"
)

// SHASyncResult summarizes an update or verification pass over StreamingAssets/_sha.txt.
type SHASyncResult struct {
	ManifestPath   string   `json:"manifestPath"`
	Updated        bool     `json:"updated"`
	BackupPath     string   `json:"backupPath,omitempty"`
	UpdatedEntries []string `json:"updatedEntries"`
	MatchedEntries []string `json:"matchedEntries"`
	SkippedMissing []string `json:"skippedMissing"`
	TotalEntries   int      `json:"totalEntries"`
}

type shaLine struct {
	raw     string
	content string
	eol     string
}

func readSHALines(path string) (lines []shaLine, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open sha manifest %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close sha manifest %q: %w", path, closeErr)
		}
	}()

	reader := bufio.NewReader(f)
	for {
		raw, readErr := reader.ReadString('\n')
		if raw != "" {
			eol := ""
			body := raw
			switch {
			case strings.HasSuffix(raw, "\r\n"):
				eol = "\r\n"
				body = strings.TrimSuffix(raw, "\r\n")
			case strings.HasSuffix(raw, "\n"):
				eol = "\n"
				body = strings.TrimSuffix(raw, "\n")
			}
			lines = append(lines, shaLine{
				raw:     raw,
				content: body,
				eol:     eol,
			})
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, fmt.Errorf("read sha manifest %q: %w", path, readErr)
		}
	}
	return lines, nil
}

// SyncTargetSHA atomically updates SHA-256 entries matching targetName in _sha.txt,
// supporting both two-line (`<path>\n<hash>`) and single-line (`<hash>  <path>`) formats
// while preserving original CRLF/LF line endings.
func SyncTargetSHA(ctx context.Context, shaFilePath, targetName, newHash string, createPrevBackup bool) (SHASyncResult, error) {
	if err := ctx.Err(); err != nil {
		return SHASyncResult{}, err
	}
	cleanHash := strings.ToLower(strings.TrimSpace(newHash))
	if cleanHash == "" {
		return SHASyncResult{}, fmt.Errorf("new sha256 hash is empty")
	}
	cleanPath := filepath.Clean(shaFilePath)
	lines, err := readSHALines(cleanPath)
	if err != nil {
		return SHASyncResult{}, err
	}

	res := SHASyncResult{
		ManifestPath:   cleanPath,
		UpdatedEntries: []string{},
		MatchedEntries: []string{},
		SkippedMissing: []string{},
	}

	var outLines []string
	changed := false
	for i := 0; i < len(lines); {
		if err := ctx.Err(); err != nil {
			return SHASyncResult{}, err
		}
		line := lines[i]
		trimmed := strings.TrimSpace(line.content)

		// Two-line format: <relative_path>\n<sha256>
		if trimmed != "" && !strings.ContainsAny(trimmed, " \t") &&
			storage.MatchManifestEntry(trimmed, targetName) &&
			i+1 < len(lines) {
			next := lines[i+1]
			nextTrimmed := strings.TrimSpace(next.content)
			res.TotalEntries++
			res.MatchedEntries = append(res.MatchedEntries, trimmed)
			outLines = append(outLines, line.raw)
			if !strings.EqualFold(nextTrimmed, cleanHash) {
				eol := next.eol
				if eol == "" {
					eol = line.eol
					if eol == "" {
						eol = "\n"
					}
				}
				outLines = append(outLines, cleanHash+eol)
				res.UpdatedEntries = append(res.UpdatedEntries, trimmed)
				changed = true
			} else {
				outLines = append(outLines, next.raw)
			}
			i += 2
			continue
		}

		// Single-line format: <sha256>  <relative_path>
		if oldHash, entryPath, ok := splitSingleLineSHA(trimmed); ok && storage.MatchManifestEntry(entryPath, targetName) {
			res.TotalEntries++
			res.MatchedEntries = append(res.MatchedEntries, entryPath)
			if !strings.EqualFold(oldHash, cleanHash) {
				eol := line.eol
				if eol == "" {
					eol = "\n"
				}
				changed = true
				res.UpdatedEntries = append(res.UpdatedEntries, entryPath)
				outLines = append(outLines, cleanHash+"  "+entryPath+eol)
			} else {
				outLines = append(outLines, line.raw)
			}
			i++
			continue
		}

		outLines = append(outLines, line.raw)
		i++
	}

	if !changed {
		return res, nil
	}

	if err := writeSHAManifestAtomic(cleanPath, outLines, createPrevBackup, &res); err != nil {
		return SHASyncResult{}, err
	}
	res.Updated = true
	return res, nil
}

// RefreshAllSHA recalculates SHA-256 digests for all entries listed in StreamingAssets/_sha.txt
// using path traversal defense and case-insensitive file lookup inside dataDir.
func RefreshAllSHA(ctx context.Context, dataDir, shaFilePath string, createPrevBackup bool) (SHASyncResult, error) {
	if err := ctx.Err(); err != nil {
		return SHASyncResult{}, err
	}
	cleanData := filepath.Clean(strings.TrimSpace(dataDir))
	cleanSHA := filepath.Clean(strings.TrimSpace(shaFilePath))
	if cleanData == "" {
		return SHASyncResult{}, fmt.Errorf("data directory is empty")
	}

	lines, err := readSHALines(cleanSHA)
	if err != nil {
		return SHASyncResult{}, err
	}

	res := SHASyncResult{
		ManifestPath:   cleanSHA,
		UpdatedEntries: []string{},
		MatchedEntries: []string{},
		SkippedMissing: []string{},
	}

	verifier := SHA256Verifier{}
	var outLines []string
	changed := false

	for i := 0; i < len(lines); {
		if err := ctx.Err(); err != nil {
			return SHASyncResult{}, err
		}
		line := lines[i]
		trimmed := strings.TrimSpace(line.content)
		if trimmed == "" {
			outLines = append(outLines, line.raw)
			i++
			continue
		}

		// Two-line entry: <relPath>\n<oldHash>
		if !strings.ContainsAny(trimmed, " \t") && i+1 < len(lines) {
			next := lines[i+1]
			oldHash := strings.TrimSpace(next.content)
			if _, err := storage.ValidateRelativePath(trimmed); err != nil {
				return SHASyncResult{}, fmt.Errorf("unsafe path in _sha.txt entry %q: %w", trimmed, err)
			}
			res.TotalEntries++
			res.MatchedEntries = append(res.MatchedEntries, trimmed)

			resolvedFile, findErr := storage.ResolveExistingRelative(cleanData, trimmed)
			if findErr != nil {
				if errors.Is(findErr, os.ErrNotExist) {
					res.SkippedMissing = append(res.SkippedMissing, trimmed)
					outLines = append(outLines, line.raw, next.raw)
					i += 2
					continue
				}
				return SHASyncResult{}, fmt.Errorf("resolve _sha.txt entry %q: %w", trimmed, findErr)
			}

			newHash, hashErr := verifier.ComputeFile(ctx, resolvedFile)
			if hashErr != nil {
				return SHASyncResult{}, hashErr
			}
			outLines = append(outLines, line.raw)
			if !strings.EqualFold(newHash, oldHash) {
				eol := next.eol
				if eol == "" {
					eol = line.eol
					if eol == "" {
						eol = "\n"
					}
				}
				outLines = append(outLines, newHash+eol)
				res.UpdatedEntries = append(res.UpdatedEntries, trimmed)
				changed = true
			} else {
				outLines = append(outLines, next.raw)
			}
			i += 2
			continue
		}

		// Single-line entry: <oldHash>  <relPath>
		if oldHash, relPath, ok := splitSingleLineSHA(trimmed); ok {
			if _, err := storage.ValidateRelativePath(relPath); err != nil {
				return SHASyncResult{}, fmt.Errorf("unsafe path in _sha.txt entry %q: %w", relPath, err)
			}
			res.TotalEntries++
			res.MatchedEntries = append(res.MatchedEntries, relPath)

			resolvedFile, findErr := storage.ResolveExistingRelative(cleanData, relPath)
			if findErr != nil {
				if errors.Is(findErr, os.ErrNotExist) {
					res.SkippedMissing = append(res.SkippedMissing, relPath)
					outLines = append(outLines, line.raw)
					i++
					continue
				}
				return SHASyncResult{}, fmt.Errorf("resolve _sha.txt entry %q: %w", relPath, findErr)
			}

			newHash, hashErr := verifier.ComputeFile(ctx, resolvedFile)
			if hashErr != nil {
				return SHASyncResult{}, hashErr
			}
			if !strings.EqualFold(newHash, oldHash) {
				eol := line.eol
				if eol == "" {
					eol = "\n"
				}
				outLines = append(outLines, newHash+"  "+relPath+eol)
				res.UpdatedEntries = append(res.UpdatedEntries, relPath)
				changed = true
			} else {
				outLines = append(outLines, line.raw)
			}
			i++
			continue
		}

		outLines = append(outLines, line.raw)
		i++
	}

	if !changed {
		return res, nil
	}

	if err := writeSHAManifestAtomic(cleanSHA, outLines, createPrevBackup, &res); err != nil {
		return SHASyncResult{}, err
	}
	res.Updated = true
	return res, nil
}

// ValidateSHAManifest checks _sha.txt syntax and verifies that no entry contains traversal paths.
func ValidateSHAManifest(ctx context.Context, dataDir, shaFilePath string) (SHASyncResult, error) {
	if err := ctx.Err(); err != nil {
		return SHASyncResult{}, err
	}
	cleanSHA := filepath.Clean(strings.TrimSpace(shaFilePath))
	lines, err := readSHALines(cleanSHA)
	if err != nil {
		return SHASyncResult{}, err
	}

	res := SHASyncResult{
		ManifestPath:   cleanSHA,
		UpdatedEntries: []string{},
		MatchedEntries: []string{},
		SkippedMissing: []string{},
	}
	for i := 0; i < len(lines); {
		if err := ctx.Err(); err != nil {
			return SHASyncResult{}, err
		}
		trimmed := strings.TrimSpace(lines[i].content)
		if trimmed == "" {
			i++
			continue
		}
		var relPath string
		step := 1
		if !strings.ContainsAny(trimmed, " \t") && i+1 < len(lines) {
			relPath = trimmed
			step = 2
		} else if _, p, ok := splitSingleLineSHA(trimmed); ok {
			relPath = p
		} else {
			return SHASyncResult{}, fmt.Errorf("malformed _sha.txt line: %q", trimmed)
		}
		if _, err := storage.ValidateRelativePath(relPath); err != nil {
			return SHASyncResult{}, fmt.Errorf("unsafe path in _sha.txt entry %q: %w", relPath, err)
		}
		res.TotalEntries++
		res.MatchedEntries = append(res.MatchedEntries, relPath)
		if strings.TrimSpace(dataDir) != "" {
			if _, findErr := storage.ResolveExistingRelative(dataDir, relPath); findErr != nil {
				if errors.Is(findErr, os.ErrNotExist) {
					res.SkippedMissing = append(res.SkippedMissing, relPath)
				} else {
					return SHASyncResult{}, fmt.Errorf("resolve _sha.txt entry %q: %w", relPath, findErr)
				}
			}
		}
		i += step
	}
	return res, nil
}

func splitSingleLineSHA(trimmed string) (hashPart, pathPart string, ok bool) {
	idx := strings.IndexAny(trimmed, " \t")
	if idx <= 0 {
		return "", "", false
	}
	hashPart = strings.TrimSpace(trimmed[:idx])
	pathPart = strings.TrimSpace(trimmed[idx+1:])
	if hashPart == "" || pathPart == "" {
		return "", "", false
	}
	return hashPart, pathPart, true
}

func writeSHAManifestAtomic(shaPath string, outLines []string, createPrevBackup bool, res *SHASyncResult) error {
	info, err := os.Stat(shaPath)
	if err != nil {
		return fmt.Errorf("stat sha manifest %q: %w", shaPath, err)
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if createPrevBackup {
		prevPath := shaPath + ".prev"
		if _, _, copyErr := storage.CopyFileAtomic(shaPath, prevPath, mode); copyErr != nil {
			return fmt.Errorf("create _sha.txt backup %q: %w", prevPath, copyErr)
		}
		res.BackupPath = prevPath
	}
	_, _, writeErr := storage.WriteFileAtomicStream(shaPath, mode, func(w io.Writer) error {
		for _, l := range outLines {
			if _, err := io.WriteString(w, l); err != nil {
				return fmt.Errorf("write _sha.txt line: %w", err)
			}
		}
		return nil
	})
	return writeErr
}
