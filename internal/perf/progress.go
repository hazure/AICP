package perf

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// ProgressReporter emits throttled, strictly monotonic `[PROGRESS] <pct>%` updates to stderr.
type ProgressReporter struct {
	mu          sync.Mutex
	writer      io.Writer
	minInterval time.Duration
	now         func() time.Time
	lastPct     int
	lastEmit    time.Time
	started     bool
	err         error
}

// NewProgressReporter constructs a stderr progress reporter.
// If writer is nil, Report becomes a zero-cost no-op.
func NewProgressReporter(writer io.Writer, minInterval time.Duration) *ProgressReporter {
	if minInterval < 0 {
		minInterval = 0
	}
	return &ProgressReporter{
		writer:      writer,
		minInterval: minInterval,
		now:         func() time.Time { return time.Now().UTC() },
		lastPct:     -1,
	}
}

// Report emits `[PROGRESS] <pct>% (<detail>)` when pct advances past thresholds or completes.
func (r *ProgressReporter) Report(pct int, detail string) error {
	if r == nil || r.writer == nil {
		return nil
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if pct < r.lastPct {
		pct = r.lastPct
	}
	now := r.now()
	if r.started && pct == r.lastPct {
		return r.err
	}
	if r.started && pct > 0 && pct < 100 && r.minInterval > 0 {
		if now.Sub(r.lastEmit) < r.minInterval && pct-r.lastPct < 5 {
			return r.err
		}
	}

	cleanDetail := strings.TrimSpace(detail)
	var line string
	if cleanDetail != "" {
		line = fmt.Sprintf("[PROGRESS] %d%% (%s)\n", pct, cleanDetail)
	} else {
		line = fmt.Sprintf("[PROGRESS] %d%%\n", pct)
	}
	if _, err := io.WriteString(r.writer, line); err != nil {
		r.err = err
		return err
	}
	r.started = true
	r.lastPct = pct
	r.lastEmit = now
	return nil
}

// ReportFraction computes percentage from completed/total and reports progress.
func (r *ProgressReporter) ReportFraction(completed, total int, detail string) error {
	if r == nil || r.writer == nil {
		return nil
	}
	pct := 0
	if total > 0 {
		pct = (completed * 100) / total
		if completed >= total {
			pct = 100
		}
	}
	return r.Report(pct, detail)
}
