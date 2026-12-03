package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// WinebootDiagnosticDebugChannels is appended exclusively to wineboot's final WINEDEBUG value
	// to capture server/winstation/font/msg/loaddll/virtual/mapping/module/seh diagnostics.
	WinebootDiagnosticDebugChannels = ",+server,+winstation,+font,+msg,+loaddll,warn+virtual,warn+mapping,warn+module,warn+seh"

	// QueueTraceTriggerSubstring is the exact Wine stderr marker that triggers snapshot emission.
	QueueTraceTriggerSubstring = "Cannot get server thread queue"

	// QueueTraceDumpFileName is the atomic snapshot log written inside TMPDIR.
	QueueTraceDumpFileName = "aicl_queue_trace.log"

	defaultBucketWinstationCap = 60
	defaultBucketErrorsCap     = 60
	defaultBucketFontHeadCap   = 25
	defaultBucketFontTailCap   = 25
	defaultQueueTraceRingCap   = 80
	defaultQueueTraceAfterCap  = 40

	defaultRepeatedLineMaxForward = 20
)

var bucketWinstationKeywords = []string{
	"init_first_thread",
	"init_process_done",
	"winstation",
	"desktop",
	"msg_queue",
	"shared",
	"set_keyboard_repeat",
}

var bucketErrorsLoaddllKeywords = []string{
	":loaddll:",
	"invalid_handle",
	"access_denied",
	"no_memory",
	"status_",
	":warn:",
	"seh",
	"invalid frame",
	"exception",
	"virtual",
	"mapping",
}

var bucketFontKeywords = []string{
	":font:",
	"freetype",
	"__wine_font_mutex__",
	"fontlink",
}

var defaultSuppressedPatterns = []string{
	"Cannot get server thread queue",
	"failed to create desktop window",
	"wayland_process_init",
	"_r_debug not found in ld.so",
}

// AppendWinebootDebugChannels returns a copy of env with the final WINEDEBUG value
// augmented by WinebootDiagnosticDebugChannels. Any existing WINEDEBUG entries (including
// values overridden via ExtraEnv) are consolidated and replaced so the channels cannot be clobbered.
func AppendWinebootDebugChannels(env []string) []string {
	out := make([]string, 0, len(env)+1)
	var baseDebug string
	for _, entry := range env {
		if strings.HasPrefix(entry, "WINEDEBUG=") {
			baseDebug = strings.TrimSpace(strings.TrimPrefix(entry, "WINEDEBUG="))
			continue
		}
		out = append(out, entry)
	}
	if baseDebug == "" {
		baseDebug = "err+all,fixme-all"
	}
	finalDebug := baseDebug
	if !strings.Contains(finalDebug, WinebootDiagnosticDebugChannels) {
		finalDebug += WinebootDiagnosticDebugChannels
	}
	out = append(out, "WINEDEBUG="+finalDebug)
	return out
}

func extractEnvValue(env []string, key string) string {
	prefix := key + "="
	var val string
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			val = strings.TrimSpace(strings.TrimPrefix(entry, prefix))
		}
	}
	return val
}

// IsHighFreqWineDebugLine reports whether line is a high-frequency Wine diagnostic line
// that should be intercepted in memory instead of forwarded to regular stderr/UI logs:
//   - contains ":trace:" or ":warn:"
//   - starts with a >=4-hex-digit thread ID followed by ": " (Wine +server protocol trace)
func IsHighFreqWineDebugLine(line string) bool {
	if strings.Contains(line, ":trace:") || strings.Contains(line, ":warn:") {
		return true
	}
	return hasServerHexThreadPrefix(line)
}

func hasServerHexThreadPrefix(line string) bool {
	i := 0
	n := len(line)
	for i < n && isASCIIHexDigit(line[i]) {
		i++
	}
	if i < 4 || i+1 >= n {
		return false
	}
	return line[i] == ':' && line[i+1] == ' '
}

func isASCIIHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') ||
		(b >= 'a' && b <= 'f') ||
		(b >= 'A' && b <= 'F')
}

func matchesAnyKeyword(lowerLine string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(lowerLine, kw) {
			return true
		}
	}
	return false
}

// RepeatedLineSuppressor caps forwarded repetitions of noisy stderr lines per category
// and generates a single summary string when the stream closes.
type RepeatedLineSuppressor struct {
	mu          sync.Mutex
	maxForward  int
	patterns    []string
	forwarded   []int
	suppressed  []int
	totalHidden int
}

// NewRepeatedLineSuppressor constructs a suppressor with the standard 4 Wine flood patterns.
func NewRepeatedLineSuppressor(maxForward int) *RepeatedLineSuppressor {
	if maxForward <= 0 {
		maxForward = defaultRepeatedLineMaxForward
	}
	pats := append([]string(nil), defaultSuppressedPatterns...)
	return &RepeatedLineSuppressor{
		maxForward: maxForward,
		patterns:   pats,
		forwarded:  make([]int, len(pats)),
		suppressed: make([]int, len(pats)),
	}
}

// Allow returns true if line should be forwarded, or false if its matched category has
// already reached maxForward emissions.
func (r *RepeatedLineSuppressor) Allow(line string) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, pat := range r.patterns {
		if strings.Contains(line, pat) {
			if r.forwarded[i] < r.maxForward {
				r.forwarded[i]++
				return true
			}
			r.suppressed[i]++
			r.totalHidden++
			return false
		}
	}
	return true
}

// Summary returns a single-line suppression report if any lines were suppressed, or "" otherwise.
func (r *RepeatedLineSuppressor) Summary(tag string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.totalHidden == 0 {
		return ""
	}
	parts := make([]string, 0, len(r.patterns))
	for i, pat := range r.patterns {
		if r.suppressed[i] > 0 {
			parts = append(parts, fmt.Sprintf("%q=%d", pat, r.suppressed[i]))
		}
	}
	return fmt.Sprintf("[BIONIC][LOG_SUPPRESS] tag=%s limit=%d suppressed_total=%d breakdown=[%s]",
		tag, r.maxForward, r.totalHidden, strings.Join(parts, ", "))
}

type queueTraceSnapshot struct {
	winstation []string
	errors     []string
	fontHead   []string
	fontTail   []string
	ringBefore []string
	after      []string
	fontTotal  int
}

// QueueTraceCollector concurrently intercepts high-frequency diagnostic lines from both
// wineserver:err ("srv") and wineboot:err ("cli") into isolated bounded buckets, and emits
// a single snapshot (to stderr/emitter and atomically to TMPDIR/aicl_queue_trace.log)
// once QueueTraceTriggerSubstring is observed. After flush, all subsequent high-frequency
// lines continue to be silently intercepted so persistent wineserver logs cannot flood UI.
type QueueTraceCollector struct {
	mu            sync.Mutex
	winstationCap int
	errorsCap     int
	fontHeadCap   int
	fontTailCap   int
	ringCap       int
	afterCap      int
	dumpDir       string
	emit          func(string)

	winstation []string
	errors     []string
	fontHead   []string
	fontTail   []string
	fontTailHd int
	fontTailCt int
	fontTotal  int

	ring      []string
	ringHead  int
	ringCount int

	triggered bool
	flushed   bool
	frozen    queueTraceSnapshot
	after     []string

	triggerOnce sync.Once
	flushOnce   sync.Once
}

// NewQueueTraceCollector creates a concurrent collector with standard bounded capacities:
// Bucket A winstation_queue (60), Bucket B errors_loaddll (60),
// Bucket C font_head (25) + font_tail (25), ring_before (80), after (40).
func NewQueueTraceCollector(dumpDir string, emit func(string)) *QueueTraceCollector {
	return &QueueTraceCollector{
		winstationCap: defaultBucketWinstationCap,
		errorsCap:     defaultBucketErrorsCap,
		fontHeadCap:   defaultBucketFontHeadCap,
		fontTailCap:   defaultBucketFontTailCap,
		ringCap:       defaultQueueTraceRingCap,
		afterCap:      defaultQueueTraceAfterCap,
		dumpDir:       strings.TrimSpace(dumpDir),
		emit:          emit,
		winstation:    make([]string, 0, defaultBucketWinstationCap),
		errors:        make([]string, 0, defaultBucketErrorsCap),
		fontHead:      make([]string, 0, defaultBucketFontHeadCap),
		fontTail:      make([]string, defaultBucketFontTailCap),
		ring:          make([]string, defaultQueueTraceRingCap),
		after:         make([]string, 0, defaultQueueTraceAfterCap),
	}
}

// Observe records one line tagged with source (e.g. "srv" or "cli") and returns true
// if the line should be forwarded to normal stderr/UI logging, or false if it was
// intercepted as a high-frequency diagnostic line.
func (c *QueueTraceCollector) Observe(source, line string) bool {
	if c == nil {
		return true
	}
	highFreq := IsHighFreqWineDebugLine(line)

	var shouldFlush bool
	var snap queueTraceSnapshot

	tagged := formatTaggedTraceLine(source, line)

	c.mu.Lock()
	if c.flushed {
		// Snapshot already emitted: continue silently dropping all high-freq lines.
		c.mu.Unlock()
		return !highFreq
	}

	if !c.triggered {
		c.recordBucketsLocked(line, tagged)
		c.pushRingLocked(tagged)

		if strings.Contains(line, QueueTraceTriggerSubstring) {
			c.triggerOnce.Do(func() {
				c.triggered = true
				c.frozen = queueTraceSnapshot{
					winstation: append([]string(nil), c.winstation...),
					errors:     append([]string(nil), c.errors...),
					fontHead:   append([]string(nil), c.fontHead...),
					fontTail:   c.snapshotFontTailLocked(),
					ringBefore: c.snapshotRingLocked(),
					fontTotal:  c.fontTotal,
				}
			})
		}
	} else {
		c.after = append(c.after, tagged)
		if len(c.after) >= c.afterCap {
			shouldFlush = true
			c.flushed = true
			snap = c.frozen
			snap.after = append([]string(nil), c.after...)
			c.releaseBuffersLocked()
		}
	}
	c.mu.Unlock()

	if shouldFlush {
		c.emitAndDumpSnapshot(snap, "after_cap")
	}
	return !highFreq
}

// FlushOnEOF emits the snapshot if QueueTraceTriggerSubstring was seen before stream EOF
// with fewer than afterCap trailing lines. Safe to call multiple times across streams.
func (c *QueueTraceCollector) FlushOnEOF() {
	if c == nil {
		return
	}
	var shouldFlush bool
	var snap queueTraceSnapshot

	c.mu.Lock()
	if c.triggered && !c.flushed {
		shouldFlush = true
		c.flushed = true
		snap = c.frozen
		snap.after = append([]string(nil), c.after...)
		c.releaseBuffersLocked()
	}
	c.mu.Unlock()

	if shouldFlush {
		c.emitAndDumpSnapshot(snap, "eof")
	}
}

func formatTaggedTraceLine(source, line string) string {
	s := strings.TrimSpace(source)
	if s == "" {
		return line
	}
	return "[" + s + "] " + line
}

func (c *QueueTraceCollector) recordBucketsLocked(rawLine, taggedLine string) {
	lower := strings.ToLower(rawLine)
	if len(c.winstation) < c.winstationCap && matchesAnyKeyword(lower, bucketWinstationKeywords) {
		c.winstation = append(c.winstation, taggedLine)
	}
	if len(c.errors) < c.errorsCap && matchesAnyKeyword(lower, bucketErrorsLoaddllKeywords) {
		c.errors = append(c.errors, taggedLine)
	}
	if matchesAnyKeyword(lower, bucketFontKeywords) {
		c.fontTotal++
		if len(c.fontHead) < c.fontHeadCap {
			c.fontHead = append(c.fontHead, taggedLine)
		} else {
			c.fontTail[c.fontTailHd] = taggedLine
			c.fontTailHd = (c.fontTailHd + 1) % c.fontTailCap
			if c.fontTailCt < c.fontTailCap {
				c.fontTailCt++
			}
		}
	}
}

func (c *QueueTraceCollector) pushRingLocked(line string) {
	c.ring[c.ringHead] = line
	c.ringHead = (c.ringHead + 1) % c.ringCap
	if c.ringCount < c.ringCap {
		c.ringCount++
	}
}

func (c *QueueTraceCollector) snapshotFontTailLocked() []string {
	out := make([]string, 0, c.fontTailCt)
	if c.fontTailCt == 0 {
		return out
	}
	start := (c.fontTailHd - c.fontTailCt + c.fontTailCap) % c.fontTailCap
	for i := 0; i < c.fontTailCt; i++ {
		out = append(out, c.fontTail[(start+i)%c.fontTailCap])
	}
	return out
}

func (c *QueueTraceCollector) snapshotRingLocked() []string {
	out := make([]string, 0, c.ringCount)
	if c.ringCount == 0 {
		return out
	}
	start := (c.ringHead - c.ringCount + c.ringCap) % c.ringCap
	for i := 0; i < c.ringCount; i++ {
		out = append(out, c.ring[(start+i)%c.ringCap])
	}
	return out
}

func (c *QueueTraceCollector) releaseBuffersLocked() {
	c.winstation = nil
	c.errors = nil
	c.fontHead = nil
	c.fontTail = nil
	c.ring = nil
	c.after = nil
	c.frozen = queueTraceSnapshot{}
}

func (c *QueueTraceCollector) emitAndDumpSnapshot(snap queueTraceSnapshot, reason string) {
	c.flushOnce.Do(func() {
		lines := buildQueueTraceSnapshotLines(snap, reason)
		if c.emit != nil {
			for _, l := range lines {
				c.emit(l)
			}
		}
		if c.dumpDir != "" {
			dumpPath, err := writeQueueTraceDumpAtomic(c.dumpDir, lines)
			if err != nil {
				if c.emit != nil {
					c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][WARN] atomic dump to %s failed: %v",
						filepath.Join(c.dumpDir, QueueTraceDumpFileName), err))
				}
			} else if c.emit != nil {
				c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE] snapshot saved atomically to %s", dumpPath))
			}
		}
	})
}

func buildQueueTraceSnapshotLines(snap queueTraceSnapshot, reason string) []string {
	totalCap := 10 + len(snap.winstation) + len(snap.errors) + len(snap.fontHead) + len(snap.fontTail) + len(snap.ringBefore) + len(snap.after)
	lines := make([]string, 0, totalCap)

	lines = append(lines, fmt.Sprintf(
		"[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=%s winstation_queue=%d errors_loaddll=%d font_head=%d font_tail=%d font_total=%d ring_before=%d after=%d ===",
		reason, len(snap.winstation), len(snap.errors), len(snap.fontHead), len(snap.fontTail), snap.fontTotal, len(snap.ringBefore), len(snap.after),
	))

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][winstation_queue] count=%d", len(snap.winstation)))
	for i, l := range snap.winstation {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][winstation_queue][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][errors_loaddll] count=%d", len(snap.errors)))
	for i, l := range snap.errors {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][errors_loaddll][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_head] count=%d (total_matched=%d)", len(snap.fontHead), snap.fontTotal))
	for i, l := range snap.fontHead {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_head][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_tail] count=%d", len(snap.fontTail)))
	for i, l := range snap.fontTail {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_tail][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][ring_before] count=%d", len(snap.ringBefore)))
	for i, l := range snap.ringBefore {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][ring_before][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][after] count=%d", len(snap.after)))
	for i, l := range snap.after {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][after][%02d] %s", i+1, l))
	}

	lines = append(lines, "[BIONIC][QUEUE_TRACE] === END snapshot ===")
	return lines
}

func writeQueueTraceDumpAtomic(dir string, lines []string) (string, error) {
	cleanedDir := filepath.Clean(dir)
	if err := os.MkdirAll(cleanedDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", cleanedDir, err)
	}
	tmpFile, err := os.CreateTemp(cleanedDir, ".aicl_queue_trace.*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp file in %s: %w", cleanedDir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	payload := strings.Join(lines, "\n") + "\n"
	if _, err := tmpFile.WriteString(payload); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}
	dstPath := filepath.Join(cleanedDir, QueueTraceDumpFileName)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return "", fmt.Errorf("rename %s -> %s: %w", tmpPath, dstPath, err)
	}
	cleanupTmp = false
	return dstPath, nil
}
