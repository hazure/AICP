package compat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hazure/aicp/internal/perf"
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

// SHAOptions controls concurrency and progress reporting for _sha.txt operations.
type SHAOptions struct {
	Concurrency int
	Progress    *perf.ProgressReporter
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
// using bounded concurrent workers, path traversal defense, and case-insensitive file lookup.
func RefreshAllSHA(ctx context.Context, dataDir, shaFilePath string, createPrevBackup bool) (SHASyncResult, error) {
	return RefreshAllSHAWithOptions(ctx, dataDir, shaFilePath, createPrevBackup, SHAOptions{})
}

// RefreshAllSHAWithOptions refreshes all _sha.txt entries with configurable worker concurrency and progress reporting.
func RefreshAllSHAWithOptions(ctx context.Context, dataDir, shaFilePath string, createPrevBackup bool, opts SHAOptions) (SHASyncResult, error) {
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

	segments, tasks, err := parseSHASegments(lines)
	if err != nil {
		return SHASyncResult{}, err
	}

	res := SHASyncResult{
		ManifestPath:   cleanSHA,
		UpdatedEntries: []string{},
		MatchedEntries: make([]string, 0, len(tasks)),
		SkippedMissing: []string{},
		TotalEntries:   len(tasks),
	}

	taskResults, err := evaluateSHATasksParallel(ctx, cleanData, tasks, opts, true)
	if err != nil {
		return SHASyncResult{}, err
	}

	outLines := make([]string, 0, len(lines))
	changed := false
	for _, seg := range segments {
		if seg.taskIdx < 0 {
			outLines = append(outLines, seg.rawLine)
			continue
		}
		t := tasks[seg.taskIdx]
		tr := taskResults[seg.taskIdx]
		res.MatchedEntries = append(res.MatchedEntries, t.relPath)

		if tr.missing {
			res.SkippedMissing = append(res.SkippedMissing, t.relPath)
			if t.twoLine {
				outLines = append(outLines, t.pathLine.raw, t.hashLine.raw)
			} else {
				outLines = append(outLines, t.pathLine.raw)
			}
			continue
		}

		if t.twoLine {
			outLines = append(outLines, t.pathLine.raw)
			if !strings.EqualFold(tr.newHash, t.oldHash) {
				eol := t.hashLine.eol
				if eol == "" {
					eol = t.pathLine.eol
					if eol == "" {
						eol = "\n"
					}
				}
				outLines = append(outLines, tr.newHash+eol)
				res.UpdatedEntries = append(res.UpdatedEntries, t.relPath)
				changed = true
			} else {
				outLines = append(outLines, t.hashLine.raw)
			}
		} else {
			if !strings.EqualFold(tr.newHash, t.oldHash) {
				eol := t.pathLine.eol
				if eol == "" {
					eol = "\n"
				}
				outLines = append(outLines, tr.newHash+"  "+t.relPath+eol)
				res.UpdatedEntries = append(res.UpdatedEntries, t.relPath)
				changed = true
			} else {
				outLines = append(outLines, t.pathLine.raw)
			}
		}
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
	return ValidateSHAManifestWithOptions(ctx, dataDir, shaFilePath, SHAOptions{})
}

// ValidateSHAManifestWithOptions validates _sha.txt syntax and entry existence concurrently.
func ValidateSHAManifestWithOptions(ctx context.Context, dataDir, shaFilePath string, opts SHAOptions) (SHASyncResult, error) {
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

	_, tasks, err := parseSHASegmentsStrict(lines)
	if err != nil {
		return SHASyncResult{}, err
	}
	res.TotalEntries = len(tasks)
	for _, t := range tasks {
		res.MatchedEntries = append(res.MatchedEntries, t.relPath)
	}

	cleanData := strings.TrimSpace(dataDir)
	if cleanData != "" && len(tasks) > 0 {
		results, evalErr := evaluateSHATasksParallel(ctx, cleanData, tasks, opts, false)
		if evalErr != nil {
			return SHASyncResult{}, evalErr
		}
		for i, tr := range results {
			if tr.missing {
				res.SkippedMissing = append(res.SkippedMissing, tasks[i].relPath)
			}
		}
	}
	return res, nil
}

type shaSegment struct {
	taskIdx int
	rawLine string
}

type shaTask struct {
	twoLine  bool
	relPath  string
	oldHash  string
	pathLine shaLine
	hashLine shaLine
}

type shaTaskResult struct {
	newHash string
	missing bool
	err     error
}

func parseSHASegments(lines []shaLine) ([]shaSegment, []shaTask, error) {
	return parseSHASegmentsCore(lines, false)
}

func parseSHASegmentsStrict(lines []shaLine) ([]shaSegment, []shaTask, error) {
	return parseSHASegmentsCore(lines, true)
}

func parseSHASegmentsCore(lines []shaLine, strict bool) ([]shaSegment, []shaTask, error) {
	var segments []shaSegment
	var tasks []shaTask
	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line.content)
		if trimmed == "" {
			segments = append(segments, shaSegment{taskIdx: -1, rawLine: line.raw})
			i++
			continue
		}
		if !strings.ContainsAny(trimmed, " \t") && i+1 < len(lines) {
			next := lines[i+1]
			if _, err := storage.ValidateRelativePath(trimmed); err != nil {
				return nil, nil, fmt.Errorf("unsafe path in _sha.txt entry %q: %w", trimmed, err)
			}
			idx := len(tasks)
			tasks = append(tasks, shaTask{
				twoLine:  true,
				relPath:  trimmed,
				oldHash:  strings.TrimSpace(next.content),
				pathLine: line,
				hashLine: next,
			})
			segments = append(segments, shaSegment{taskIdx: idx})
			i += 2
			continue
		}
		if oldHash, relPath, ok := splitSingleLineSHA(trimmed); ok {
			if _, err := storage.ValidateRelativePath(relPath); err != nil {
				return nil, nil, fmt.Errorf("unsafe path in _sha.txt entry %q: %w", relPath, err)
			}
			idx := len(tasks)
			tasks = append(tasks, shaTask{
				twoLine:  false,
				relPath:  relPath,
				oldHash:  oldHash,
				pathLine: line,
			})
			segments = append(segments, shaSegment{taskIdx: idx})
			i++
			continue
		}
		if strict {
			return nil, nil, fmt.Errorf("malformed _sha.txt line: %q", trimmed)
		}
		segments = append(segments, shaSegment{taskIdx: -1, rawLine: line.raw})
		i++
	}
	return segments, tasks, nil
}

func evaluateSHATasksParallel(
	ctx context.Context,
	dataDir string,
	tasks []shaTask,
	opts SHAOptions,
	computeHashes bool,
) ([]shaTaskResult, error) {
	results := make([]shaTaskResult, len(tasks))
	if len(tasks) == 0 {
		return results, nil
	}

	workers := opts.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
		if workers < 1 {
			workers = 1
		}
	}
	if workers > len(tasks) {
		workers = len(tasks)
	}

	if opts.Progress != nil {
		if err := opts.Progress.Report(0, fmt.Sprintf("sha-check 0/%d", len(tasks))); err != nil {
			return nil, err
		}
	}

	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobCh := make(chan int, len(tasks))
	for i := range tasks {
		jobCh <- i
	}
	close(jobCh)

	var doneCount atomic.Int64
	total := len(tasks)
	verifier := SHA256Verifier{}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobCh {
				if err := workerCtx.Err(); err != nil {
					results[idx].err = err
					continue
				}
				t := tasks[idx]
				resolvedFile, findErr := storage.ResolveExistingRelative(dataDir, t.relPath)
				if findErr != nil {
					if errors.Is(findErr, os.ErrNotExist) {
						results[idx].missing = true
					} else {
						results[idx].err = fmt.Errorf("resolve _sha.txt entry %q: %w", t.relPath, findErr)
						cancel()
						return
					}
				} else if computeHashes {
					hashHex, hashErr := verifier.ComputeFile(workerCtx, resolvedFile)
					if hashErr != nil {
						results[idx].err = hashErr
						cancel()
						return
					}
					results[idx].newHash = hashHex
				}

				completed := int(doneCount.Add(1))
				if opts.Progress != nil {
					if pErr := opts.Progress.ReportFraction(completed, total, fmt.Sprintf("sha-check %d/%d", completed, total)); pErr != nil {
						results[idx].err = pErr
						cancel()
						return
					}
				}
			}
		}()
	}
	wg.Wait()

	var firstErr error
	for _, r := range results {
		if r.err == nil {
			continue
		}
		if firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(r.err, context.Canceled)) {
			firstErr = r.err
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return results, nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func splitSingleLineSHA(trimmed string) (hashPart, pathPart string, ok bool) {
	idx := strings.IndexAny(trimmed, " \t")
	if idx <= 0 {
		return "", "", false
	}
	hashPart = strings.TrimSpace(trimmed[:idx])
	pathPart = strings.TrimSpace(trimmed[idx+1:])
	if !isHexSHA256(hashPart) || pathPart == "" {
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
