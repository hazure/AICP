package runtime

import (
	"fmt"
	"strings"
	"sync"
)

const (
	// WinebootDiagnosticDebugChannels is appended exclusively to wineboot's final WINEDEBUG value
	// to capture server/winstation/font/msg/virtual/mapping/module/seh diagnostics on queue failure.
	WinebootDiagnosticDebugChannels = ",+server,+winstation,+font,+msg,warn+virtual,warn+mapping,warn+module,warn+seh"

	// QueueTraceTriggerSubstring is the exact Wine stderr marker that triggers snapshot emission.
	QueueTraceTriggerSubstring = "Cannot get server thread queue"

	defaultQueueTraceMilestoneCap = 80
	defaultQueueTraceRingCap      = 120
	defaultQueueTraceAfterCap     = 30
)

var queueTraceMilestoneKeywords = []string{
	"font",
	"freetype",
	"winstation",
	"desktop",
	"shared",
	"create_msg_queue",
	"virtual",
	"mapping",
	"seh",
	"status_",
	"access_",
	"invalid_",
	"no_memory",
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

func isQueueTraceMilestone(line string) bool {
	lower := strings.ToLower(line)
	for _, kw := range queueTraceMilestoneKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// QueueTraceCollector intercepts high-frequency wineboot:err diagnostic lines in bounded memory
// buffers and emits a single three-section [BIONIC][QUEUE_TRACE] snapshot (milestones, ring_before,
// after) when QueueTraceTriggerSubstring is first observed.
type QueueTraceCollector struct {
	mu           sync.Mutex
	milestoneCap int
	ringCap      int
	afterCap     int
	emit         func(string)

	milestones []string
	ring       []string
	ringHead   int
	ringCount  int

	triggered       bool
	flushed         bool
	frozenMilestone []string
	frozenBefore    []string
	after           []string

	triggerOnce sync.Once
	flushOnce   sync.Once
}

// NewQueueTraceCollector creates a collector with standard bounds (80 milestones, 120 ring, 30 after).
func NewQueueTraceCollector(emit func(string)) *QueueTraceCollector {
	return NewQueueTraceCollectorWithCaps(
		defaultQueueTraceMilestoneCap,
		defaultQueueTraceRingCap,
		defaultQueueTraceAfterCap,
		emit,
	)
}

// NewQueueTraceCollectorWithCaps creates a collector with custom bounded capacities (for testing).
func NewQueueTraceCollectorWithCaps(milestoneCap, ringCap, afterCap int, emit func(string)) *QueueTraceCollector {
	if milestoneCap <= 0 {
		milestoneCap = defaultQueueTraceMilestoneCap
	}
	if ringCap <= 0 {
		ringCap = defaultQueueTraceRingCap
	}
	if afterCap <= 0 {
		afterCap = defaultQueueTraceAfterCap
	}
	return &QueueTraceCollector{
		milestoneCap: milestoneCap,
		ringCap:      ringCap,
		afterCap:     afterCap,
		emit:         emit,
		milestones:   make([]string, 0, milestoneCap),
		ring:         make([]string, ringCap),
		after:        make([]string, 0, afterCap),
	}
}

// Observe processes one wineboot:err line and returns true if the line should be forwarded
// to normal stderr/UI logging, or false if it was intercepted as a high-frequency diagnostic line.
func (c *QueueTraceCollector) Observe(line string) bool {
	if c == nil {
		return true
	}
	highFreq := IsHighFreqWineDebugLine(line)

	var shouldFlush bool
	var snapMilestones, snapBefore, snapAfter []string

	c.mu.Lock()
	if c.flushed {
		// Snapshot already emitted; discard all subsequent high-freq lines immediately.
		c.mu.Unlock()
		return !highFreq
	}

	if !c.triggered {
		if len(c.milestones) < c.milestoneCap && isQueueTraceMilestone(line) {
			c.milestones = append(c.milestones, line)
		}
		c.pushRingLocked(line)

		if strings.Contains(line, QueueTraceTriggerSubstring) {
			c.triggerOnce.Do(func() {
				c.triggered = true
				c.frozenMilestone = append([]string(nil), c.milestones...)
				c.frozenBefore = c.snapshotRingLocked()
			})
		}
	} else {
		c.after = append(c.after, line)
		if len(c.after) >= c.afterCap {
			shouldFlush = true
			c.flushed = true
			snapMilestones = c.frozenMilestone
			snapBefore = c.frozenBefore
			snapAfter = append([]string(nil), c.after...)
			// Release buffered slices once captured for emission.
			c.milestones = nil
			c.ring = nil
			c.frozenMilestone = nil
			c.frozenBefore = nil
			c.after = nil
		}
	}
	c.mu.Unlock()

	if shouldFlush {
		c.emitSnapshot(snapMilestones, snapBefore, snapAfter, "after_cap")
	}
	return !highFreq
}

// FlushOnEOF emits the snapshot if QueueTraceTriggerSubstring was seen before EOF
// with fewer than afterCap trailing lines. No-op if never triggered or already flushed.
func (c *QueueTraceCollector) FlushOnEOF() {
	if c == nil {
		return
	}
	var shouldFlush bool
	var snapMilestones, snapBefore, snapAfter []string

	c.mu.Lock()
	if c.triggered && !c.flushed {
		shouldFlush = true
		c.flushed = true
		snapMilestones = c.frozenMilestone
		snapBefore = c.frozenBefore
		snapAfter = append([]string(nil), c.after...)
		c.milestones = nil
		c.ring = nil
		c.frozenMilestone = nil
		c.frozenBefore = nil
		c.after = nil
	}
	c.mu.Unlock()

	if shouldFlush {
		c.emitSnapshot(snapMilestones, snapBefore, snapAfter, "eof")
	}
}

func (c *QueueTraceCollector) pushRingLocked(line string) {
	c.ring[c.ringHead] = line
	c.ringHead = (c.ringHead + 1) % c.ringCap
	if c.ringCount < c.ringCap {
		c.ringCount++
	}
}

func (c *QueueTraceCollector) snapshotRingLocked() []string {
	out := make([]string, 0, c.ringCount)
	if c.ringCount == 0 {
		return out
	}
	start := (c.ringHead - c.ringCount + c.ringCap) % c.ringCap
	for i := 0; i < c.ringCount; i++ {
		idx := (start + i) % c.ringCap
		out = append(out, c.ring[idx])
	}
	return out
}

func (c *QueueTraceCollector) emitSnapshot(milestones, before, after []string, reason string) {
	c.flushOnce.Do(func() {
		if c.emit == nil {
			return
		}
		c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=%s milestones=%d ring_before=%d after=%d ===",
			reason, len(milestones), len(before), len(after)))
		c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][milestones] count=%d", len(milestones)))
		for i, line := range milestones {
			c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][milestones][%02d] %s", i+1, line))
		}
		c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][ring_before] count=%d", len(before)))
		for i, line := range before {
			c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][ring_before][%03d] %s", i+1, line))
		}
		c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][after] count=%d", len(after)))
		for i, line := range after {
			c.emit(fmt.Sprintf("[BIONIC][QUEUE_TRACE][after][%02d] %s", i+1, line))
		}
		c.emit("[BIONIC][QUEUE_TRACE] === END snapshot ===")
	})
}
