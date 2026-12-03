package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// WinebootDiagnosticDebugChannels is appended exclusively to wineboot's final WINEDEBUG value
	// using real Wine debug channels to capture wineboot/explorer/system/driver/seh/winstation/win/msg/gdi/waylanddrv
	// plus warn-level font/virtual diagnostics without +module or +server protocol overhead.
	WinebootDiagnosticDebugChannels = ",+wineboot,+explorer,+system,+driver,+seh,+winstation,+win,+msg,+gdi,+waylanddrv,warn+font,warn+virtual"

	// QueueTraceTriggerSubstring is the exact Wine stderr marker that triggers the primary queue snapshot emission.
	QueueTraceTriggerSubstring = "Cannot get server thread queue"

	// DesktopTraceTriggerSubstring is the exact Wine stderr marker that triggers the secondary desktop trace emission.
	DesktopTraceTriggerSubstring = "failed to create desktop window"

	// ExplorerTraceTriggerSubstring is the exact Wine stderr marker that triggers the tertiary explorer trace emission.
	ExplorerTraceTriggerSubstring = "CreateWindow failed with error 6"

	// QueueTraceDumpFileName is the atomic snapshot log written inside TMPDIR.
	QueueTraceDumpFileName = "aicl_queue_trace.log"

	sehExtendedContextNoiseSubstring = "RtlInitializeExtendedContext2"

	defaultBucketWinstationCap   = 100
	defaultBucketWin32uInitCap   = 200
	defaultBucketFontHeadCap     = 30
	defaultBucketFontTailCap     = 60
	defaultQueueTraceRingCap     = 80
	defaultQueueTraceAfterCap    = 40
	defaultMaxTrackedThreads     = 64
	defaultPerThreadRingCap      = 250
	defaultDesktopTraceMaxLines  = 80
	defaultExplorerTraceMaxLines = 120

	defaultRepeatedLineMaxForward = 20
)

var bucketWinstationKeywords = []string{
	"winstation",
	"desktop",
	"msg_queue",
	"queue_handle",
	"set_keyboard_repeat",
	":trace:msg:",
	":trace:winstation:",
	"__wine_session",
	"session_shared",
}

var bucketWin32uInitKeywords = []string{
	":wineboot:",
	":explorer:",
	":system:",
	":driver:",
	":seh:",
	":winstation:",
	":win:",
	":msg:",
	":gdi:",
	":waylanddrv:",
	"init_freetype",
	"font_init",
	":err:",
	":warn:virtual:",
}

var bucketFontKeywords = []string{
	":font:",
	"freetype",
	"font_init",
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

// ExtractWineThreadID extracts a leading >=4-hex-digit Wine thread ID followed by ':'
// (covering both `+server` lines like "002c: ..." and client lines like "002c:err:...").
// Returns lowercase hex thread ID or "" if not present.
func ExtractWineThreadID(line string) string {
	i := 0
	n := len(line)
	for i < n && isASCIIHexDigit(line[i]) {
		i++
	}
	if i < 4 || i >= n || line[i] != ':' {
		return ""
	}
	return strings.ToLower(line[:i])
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

func isWinstationBucketNoise(lowerLine string) bool {
	return strings.Contains(lowerLine, "get_mapping_info") ||
		strings.Contains(lowerLine, "shared_file=")
}

func isModuleImportNoise(lowerLine string) bool {
	return strings.Contains(lowerLine, "find_dll_file") ||
		strings.Contains(lowerLine, "import_dll")
}

func isSuccessfulMappingLine(lowerLine string) bool {
	if !strings.Contains(lowerLine, "get_mapping_info") && !strings.Contains(lowerLine, "create_mapping") {
		return false
	}
	return strings.Contains(lowerLine, ") = 0") || strings.HasSuffix(strings.TrimSpace(lowerLine), "= 0")
}

func isTraceOrWarnFontLine(lowerLine string) bool {
	return strings.Contains(lowerLine, ":trace:font:") ||
		strings.Contains(lowerLine, ":warn:font:")
}

func isFontMilestoneOrErrLine(lowerLine string) bool {
	return strings.Contains(lowerLine, "init_freetype") ||
		strings.Contains(lowerLine, "font_init") ||
		strings.Contains(lowerLine, ":err:font:")
}

// isPlainFontNoise identifies ordinary :trace:font: / :warn:font: enumeration lines that must
// be strictly routed only into font_head/font_tail and kept out of win32u_init and thread rings.
func isPlainFontNoise(lowerLine string) bool {
	return isTraceOrWarnFontLine(lowerLine) && !isFontMilestoneOrErrLine(lowerLine)
}

// isSilentDropNoise identifies ultra-noisy Wine trace lines that must be silently dropped
// without entering any diagnostic bucket or forwarding to regular stderr.
func isSilentDropNoise(rawLine string) bool {
	return strings.Contains(rawLine, sehExtendedContextNoiseSubstring)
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

type boundedStringRing struct {
	items []string
	head  int
	count int
}

func newBoundedStringRing(capacity int) *boundedStringRing {
	return &boundedStringRing{
		items: make([]string, capacity),
	}
}

func (r *boundedStringRing) push(line string) {
	if r == nil || len(r.items) == 0 {
		return
	}
	r.items[r.head] = line
	r.head = (r.head + 1) % len(r.items)
	if r.count < len(r.items) {
		r.count++
	}
}

func (r *boundedStringRing) snapshot() []string {
	if r == nil || r.count == 0 {
		return nil
	}
	capLen := len(r.items)
	out := make([]string, 0, r.count)
	start := (r.head - r.count + capLen) % capLen
	for i := 0; i < r.count; i++ {
		out = append(out, r.items[(start+i)%capLen])
	}
	return out
}

type queueTraceSnapshot struct {
	winstation           []string
	win32uInit           []string
	fontHead             []string
	fontTail             []string
	triggerThreadID      string
	triggerThreadHistory []string
	ringBefore           []string
	after                []string
	fontTotal            int
}

type threadTraceSnapshot struct {
	triggerThreadID string
	history         []string
}

// QueueTraceCollector concurrently intercepts high-frequency diagnostic lines from both
// wineserver:err ("srv") and wineboot:err ("cli") into isolated bounded buckets plus
// per-thread ring buffers. It supports three independent sync.Once snapshot triggers:
//  1. QueueTraceTriggerSubstring ("Cannot get server thread queue") -> emits [BIONIC][QUEUE_TRACE]
//  2. DesktopTraceTriggerSubstring ("failed to create desktop window") -> emits [BIONIC][DESKTOP_TRACE]
//  3. ExplorerTraceTriggerSubstring ("CreateWindow failed with error 6") -> emits [BIONIC][EXPLORER_TRACE]
//
// All snapshots are written/appended atomically to TMPDIR/aicl_queue_trace.log while keeping
// high-frequency lines silently intercepted after flush so persistent wineserver logs cannot flood UI.
type QueueTraceCollector struct {
	mu                sync.Mutex
	winstationCap     int
	win32uInitCap     int
	fontHeadCap       int
	fontTailCap       int
	ringCap           int
	afterCap          int
	maxTrackedThreads int
	perThreadRingCap  int
	desktopTraceCap   int
	explorerTraceCap  int
	dumpDir           string
	emit              func(string)

	winstation  []string
	win32uInit  []string
	fontHead    []string
	fontTail    *boundedStringRing
	fontTotal   int
	ring        *boundedStringRing
	threadRings map[string]*boundedStringRing

	triggered         bool
	flushed           bool
	desktopTriggered  bool
	explorerTriggered bool
	frozen            queueTraceSnapshot
	after             []string

	triggerOnce         sync.Once
	flushOnce           sync.Once
	desktopTriggerOnce  sync.Once
	explorerTriggerOnce sync.Once

	dumpMu          sync.Mutex
	dumpInitialized bool
}

// NewQueueTraceCollector creates a concurrent collector with standard bounded capacities:
// Bucket A winstation_queue (100), Bucket B win32u_init (200),
// Bucket C font_head (30) + font_tail (60), per-thread ring (64 threads x 250 non-font lines),
// global ring_before (80), after (40), secondary DESKTOP_TRACE tail (80 non-font lines),
// and tertiary EXPLORER_TRACE tail (120 non-font lines).
func NewQueueTraceCollector(dumpDir string, emit func(string)) *QueueTraceCollector {
	return &QueueTraceCollector{
		winstationCap:     defaultBucketWinstationCap,
		win32uInitCap:     defaultBucketWin32uInitCap,
		fontHeadCap:       defaultBucketFontHeadCap,
		fontTailCap:       defaultBucketFontTailCap,
		ringCap:           defaultQueueTraceRingCap,
		afterCap:          defaultQueueTraceAfterCap,
		maxTrackedThreads: defaultMaxTrackedThreads,
		perThreadRingCap:  defaultPerThreadRingCap,
		desktopTraceCap:   defaultDesktopTraceMaxLines,
		explorerTraceCap:  defaultExplorerTraceMaxLines,
		dumpDir:           strings.TrimSpace(dumpDir),
		emit:              emit,
		winstation:        make([]string, 0, defaultBucketWinstationCap),
		win32uInit:        make([]string, 0, defaultBucketWin32uInitCap),
		fontHead:          make([]string, 0, defaultBucketFontHeadCap),
		fontTail:          newBoundedStringRing(defaultBucketFontTailCap),
		ring:              newBoundedStringRing(defaultQueueTraceRingCap),
		threadRings:       make(map[string]*boundedStringRing, 16),
		after:             make([]string, 0, defaultQueueTraceAfterCap),
	}
}

// Observe records one line tagged with source (e.g. "srv" or "cli") and returns true
// if the line should be forwarded to normal stderr/UI logging, or false if it was
// intercepted as a high-frequency diagnostic line or silently dropped noise.
func (c *QueueTraceCollector) Observe(source, line string) bool {
	if c == nil {
		return true
	}
	if isSilentDropNoise(line) {
		return false
	}
	highFreq := IsHighFreqWineDebugLine(line)

	var shouldFlushQueue bool
	var queueSnap queueTraceSnapshot
	var shouldEmitDesktop bool
	var desktopSnap threadTraceSnapshot
	var shouldEmitExplorer bool
	var explorerSnap threadTraceSnapshot

	tagged := formatTaggedTraceLine(source, line)

	c.mu.Lock()
	if c.flushed && c.desktopTriggered && c.explorerTriggered {
		// All snapshots emitted: continue silently dropping all high-freq lines.
		c.mu.Unlock()
		return !highFreq
	}

	if !c.triggered || !c.desktopTriggered || !c.explorerTriggered {
		c.recordThreadRingLocked(line, tagged)
	}

	if !c.triggered {
		c.recordBucketsLocked(line, tagged)
		c.ring.push(tagged)

		if strings.Contains(line, QueueTraceTriggerSubstring) {
			c.triggerOnce.Do(func() {
				c.triggered = true
				triggerTID := ExtractWineThreadID(line)
				var tidHistory []string
				if triggerTID != "" {
					if tr, ok := c.threadRings[triggerTID]; ok {
						tidHistory = tr.snapshot()
					}
				}
				c.frozen = queueTraceSnapshot{
					winstation:           append([]string(nil), c.winstation...),
					win32uInit:           append([]string(nil), c.win32uInit...),
					fontHead:             append([]string(nil), c.fontHead...),
					fontTail:             c.fontTail.snapshot(),
					triggerThreadID:      triggerTID,
					triggerThreadHistory: tidHistory,
					ringBefore:           c.ring.snapshot(),
					fontTotal:            c.fontTotal,
				}
				c.maybeReleaseThreadRingsLocked()
			})
		}
	} else if !c.flushed {
		c.after = append(c.after, tagged)
		if len(c.after) >= c.afterCap {
			shouldFlushQueue = true
			c.flushed = true
			queueSnap = c.frozen
			queueSnap.after = append([]string(nil), c.after...)
			c.releaseQueueBuffersLocked()
		}
	}

	if !c.desktopTriggered && strings.Contains(line, DesktopTraceTriggerSubstring) {
		c.desktopTriggerOnce.Do(func() {
			c.desktopTriggered = true
			desktopTID := ExtractWineThreadID(line)
			var hist []string
			if desktopTID != "" {
				if tr, ok := c.threadRings[desktopTID]; ok {
					hist = tailSlice(tr.snapshot(), c.desktopTraceCap)
				}
			}
			desktopSnap = threadTraceSnapshot{
				triggerThreadID: desktopTID,
				history:         hist,
			}
			shouldEmitDesktop = true
			c.maybeReleaseThreadRingsLocked()
		})
	}

	if !c.explorerTriggered && strings.Contains(line, ExplorerTraceTriggerSubstring) {
		c.explorerTriggerOnce.Do(func() {
			c.explorerTriggered = true
			explorerTID := ExtractWineThreadID(line)
			var hist []string
			if explorerTID != "" {
				if tr, ok := c.threadRings[explorerTID]; ok {
					hist = tailSlice(tr.snapshot(), c.explorerTraceCap)
				}
			}
			explorerSnap = threadTraceSnapshot{
				triggerThreadID: explorerTID,
				history:         hist,
			}
			shouldEmitExplorer = true
			c.maybeReleaseThreadRingsLocked()
		})
	}
	c.mu.Unlock()

	if shouldFlushQueue {
		c.emitAndDumpSnapshot(queueSnap, "after_cap")
	}
	if shouldEmitDesktop {
		c.emitAndAppendThreadTrace("DESKTOP_TRACE", "desktop_trace", desktopSnap)
	}
	if shouldEmitExplorer {
		c.emitAndAppendThreadTrace("EXPLORER_TRACE", "explorer_trace", explorerSnap)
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
		c.releaseQueueBuffersLocked()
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

func tailSlice(items []string, maxLen int) []string {
	if len(items) == 0 || maxLen <= 0 {
		return nil
	}
	if len(items) <= maxLen {
		return append([]string(nil), items...)
	}
	return append([]string(nil), items[len(items)-maxLen:]...)
}

func (c *QueueTraceCollector) recordThreadRingLocked(rawLine, taggedLine string) {
	if c.threadRings == nil {
		return
	}
	lower := strings.ToLower(rawLine)
	if isModuleImportNoise(lower) || isPlainFontNoise(lower) {
		return
	}
	tid := ExtractWineThreadID(rawLine)
	if tid == "" {
		return
	}
	tr, ok := c.threadRings[tid]
	if !ok {
		if len(c.threadRings) >= c.maxTrackedThreads {
			return
		}
		tr = newBoundedStringRing(c.perThreadRingCap)
		c.threadRings[tid] = tr
	}
	tr.push(taggedLine)
}

func (c *QueueTraceCollector) recordBucketsLocked(rawLine, taggedLine string) {
	lower := strings.ToLower(rawLine)
	moduleNoise := isModuleImportNoise(lower)
	plainFontNoise := isPlainFontNoise(lower)

	if isTraceOrWarnFontLine(lower) || matchesAnyKeyword(lower, bucketFontKeywords) {
		c.fontTotal++
		if len(c.fontHead) < c.fontHeadCap {
			c.fontHead = append(c.fontHead, taggedLine)
		} else {
			c.fontTail.push(taggedLine)
		}
	}
	if plainFontNoise {
		return
	}

	if len(c.winstation) < c.winstationCap &&
		!moduleNoise &&
		!isWinstationBucketNoise(lower) &&
		matchesAnyKeyword(lower, bucketWinstationKeywords) {
		c.winstation = append(c.winstation, taggedLine)
	}
	if len(c.win32uInit) < c.win32uInitCap &&
		!moduleNoise &&
		!isSuccessfulMappingLine(lower) &&
		matchesAnyKeyword(lower, bucketWin32uInitKeywords) {
		c.win32uInit = append(c.win32uInit, taggedLine)
	}
}

func (c *QueueTraceCollector) maybeReleaseThreadRingsLocked() {
	if c.triggered && c.desktopTriggered && c.explorerTriggered {
		c.threadRings = nil
	}
}

func (c *QueueTraceCollector) releaseQueueBuffersLocked() {
	c.winstation = nil
	c.win32uInit = nil
	c.fontHead = nil
	c.fontTail = nil
	c.ring = nil
	c.after = nil
	c.frozen = queueTraceSnapshot{}
	c.maybeReleaseThreadRingsLocked()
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
			dumpPath, err := c.persistDumpLinesAtomic(lines)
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

func (c *QueueTraceCollector) emitAndAppendThreadTrace(tag, label string, snap threadTraceSnapshot) {
	lines := buildThreadTraceLines(tag, label, snap)
	if c.emit != nil {
		for _, l := range lines {
			c.emit(l)
		}
	}
	if c.dumpDir != "" {
		dumpPath, err := c.persistDumpLinesAtomic(lines)
		if err != nil {
			if c.emit != nil {
				c.emit(fmt.Sprintf("[BIONIC][%s][WARN] atomic append to %s failed: %v",
					tag, filepath.Join(c.dumpDir, QueueTraceDumpFileName), err))
			}
		} else if c.emit != nil {
			c.emit(fmt.Sprintf("[BIONIC][%s] snapshot saved atomically to %s", tag, dumpPath))
		}
	}
}

func (c *QueueTraceCollector) persistDumpLinesAtomic(lines []string) (string, error) {
	c.dumpMu.Lock()
	defer c.dumpMu.Unlock()

	appendExisting := c.dumpInitialized
	dumpPath, err := writeQueueTraceDumpAtomic(c.dumpDir, lines, appendExisting)
	if err != nil {
		return "", err
	}
	c.dumpInitialized = true
	return dumpPath, nil
}

func buildQueueTraceSnapshotLines(snap queueTraceSnapshot, reason string) []string {
	totalCap := 12 + len(snap.winstation) + len(snap.win32uInit) + len(snap.fontHead) + len(snap.fontTail) +
		len(snap.triggerThreadHistory) + len(snap.ringBefore) + len(snap.after)
	lines := make([]string, 0, totalCap)

	tidLabel := snap.triggerThreadID
	if tidLabel == "" {
		tidLabel = "unknown"
	}

	lines = append(lines, fmt.Sprintf(
		"[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=%s trigger_tid=%s winstation_queue=%d win32u_init=%d font_head=%d font_tail=%d font_total=%d trigger_thread_history=%d ring_before=%d after=%d ===",
		reason, tidLabel, len(snap.winstation), len(snap.win32uInit), len(snap.fontHead), len(snap.fontTail),
		snap.fontTotal, len(snap.triggerThreadHistory), len(snap.ringBefore), len(snap.after),
	))

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][winstation_queue] count=%d", len(snap.winstation)))
	for i, l := range snap.winstation {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][winstation_queue][%03d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][win32u_init] count=%d", len(snap.win32uInit)))
	for i, l := range snap.win32uInit {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][win32u_init][%03d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_head] count=%d (total_matched=%d)", len(snap.fontHead), snap.fontTotal))
	for i, l := range snap.fontHead {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_head][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_tail] count=%d", len(snap.fontTail)))
	for i, l := range snap.fontTail {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][font_tail][%02d] %s", i+1, l))
	}

	lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=%s count=%d", tidLabel, len(snap.triggerThreadHistory)))
	for i, l := range snap.triggerThreadHistory {
		lines = append(lines, fmt.Sprintf("[BIONIC][QUEUE_TRACE][trigger_thread_history][%03d] %s", i+1, l))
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

func buildThreadTraceLines(tag, label string, snap threadTraceSnapshot) []string {
	tidLabel := snap.triggerThreadID
	if tidLabel == "" {
		tidLabel = "unknown"
	}
	lines := make([]string, 0, len(snap.history)+2)
	lines = append(lines, fmt.Sprintf(
		"[BIONIC][%s] === BEGIN %s trigger_tid=%s count=%d ===",
		tag, label, tidLabel, len(snap.history),
	))
	for i, l := range snap.history {
		lines = append(lines, fmt.Sprintf("[BIONIC][%s][%03d] %s", tag, i+1, l))
	}
	lines = append(lines, fmt.Sprintf("[BIONIC][%s] === END %s ===", tag, label))
	return lines
}

func writeQueueTraceDumpAtomic(dir string, lines []string, appendExisting bool) (string, error) {
	cleanedDir := filepath.Clean(dir)
	if err := os.MkdirAll(cleanedDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", cleanedDir, err)
	}
	dstPath := filepath.Join(cleanedDir, QueueTraceDumpFileName)

	var existing []byte
	if appendExisting {
		raw, err := os.ReadFile(dstPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read existing dump %s: %w", dstPath, err)
		}
		existing = raw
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

	if len(existing) > 0 {
		if _, err := tmpFile.Write(existing); err != nil {
			_ = tmpFile.Close()
			return "", fmt.Errorf("write existing content to %s: %w", tmpPath, err)
		}
		if existing[len(existing)-1] != '\n' {
			if _, err := tmpFile.WriteString("\n"); err != nil {
				_ = tmpFile.Close()
				return "", fmt.Errorf("write newline separator to %s: %w", tmpPath, err)
			}
		}
	}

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
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return "", fmt.Errorf("rename %s -> %s: %w", tmpPath, dstPath, err)
	}
	cleanupTmp = false
	return dstPath, nil
}
