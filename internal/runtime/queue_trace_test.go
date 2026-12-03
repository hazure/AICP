package runtime

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestAppendWinebootDebugChannelsOverridesExtraEnv(t *testing.T) {
	base := []string{
		"WINEPREFIX=/tmp/pfx",
		"WINEDEBUG=err+all,fixme-all",
		"WINEDEBUG=fixme-all", // simulates ExtraEnv override
		"LANG=C.UTF-8",
	}
	got := AppendWinebootDebugChannels(base)
	debugCount := 0
	var finalVal string
	for _, entry := range got {
		if strings.HasPrefix(entry, "WINEDEBUG=") {
			debugCount++
			finalVal = strings.TrimPrefix(entry, "WINEDEBUG=")
		}
	}
	if debugCount != 1 {
		t.Fatalf("expected exactly 1 WINEDEBUG entry, got %d (%v)", debugCount, got)
	}
	want := "fixme-all" + WinebootDiagnosticDebugChannels
	if finalVal != want {
		t.Fatalf("expected WINEDEBUG=%q, got %q", want, finalVal)
	}

	// Empty base WINEDEBUG falls back to err+all,fixme-all + channels.
	gotEmpty := AppendWinebootDebugChannels([]string{"FOO=bar"})
	found := false
	for _, entry := range gotEmpty {
		if entry == "WINEDEBUG=err+all,fixme-all"+WinebootDiagnosticDebugChannels {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected fallback WINEDEBUG with diagnostic channels, got %v", gotEmpty)
	}
}

func TestIsHighFreqWineDebugLine(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"002c:trace:font:font_init loading /system/fonts", true},
		{"002c:warn:virtual:alloc_virtual_memory STATUS_NO_MEMORY", true},
		{"002c: create_msg_queue() = STATUS_ACCESS_DENIED", true},
		{"0000002c: get_msg_queue_handle() = 0", true},
		{"002c:err:msg:get_server_queue_handle Cannot get server thread queue", false},
		{"0024:err:win:get_desktop_window failed to create desktop window", false},
		{"abc: not enough hex digits", false},
		{"plain log line", false},
	}
	for _, tc := range cases {
		if got := IsHighFreqWineDebugLine(tc.line); got != tc.want {
			t.Errorf("IsHighFreqWineDebugLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestQueueTraceCollectorFullSnapshotAndDiscardAfter(t *testing.T) {
	var emitted []string
	c := NewQueueTraceCollector(func(line string) {
		emitted = append(emitted, line)
	})

	// Feed 150 pre-trigger lines: milestones capped at 80, ring capped at 120.
	for i := 0; i < 150; i++ {
		line := fmt.Sprintf("002c:trace:font:load idx=%03d freetype", i)
		if forward := c.Observe(line); forward {
			t.Fatalf("expected high-freq trace line to be intercepted")
		}
	}
	if len(emitted) != 0 {
		t.Fatalf("expected no snapshot emitted before trigger, got %d lines", len(emitted))
	}

	// Trigger line (non-high-freq :err: should still be forwarded).
	triggerLine := "002c:err:msg:get_server_queue_handle Cannot get server thread queue"
	if forward := c.Observe(triggerLine); !forward {
		t.Fatalf("expected :err: trigger line to be forwarded")
	}

	// Second trigger line should not re-trigger or emit prematurely.
	for i := 0; i < 29; i++ {
		line := fmt.Sprintf("002c: create_msg_queue() = STATUS_NO_MEMORY #%02d", i)
		if forward := c.Observe(line); forward {
			t.Fatalf("expected +server line to be intercepted")
		}
		if len(emitted) != 0 {
			t.Fatalf("unexpected early emission at after line %d", i)
		}
	}

	// 30th trailing line completes after buffer and flushes once.
	if forward := c.Observe("002c:warn:seh:raise_exception last_after"); forward {
		t.Fatalf("expected :warn: line to be intercepted")
	}
	if len(emitted) == 0 {
		t.Fatalf("expected snapshot to be emitted on 30th after line")
	}

	joined := strings.Join(emitted, "\n")
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=after_cap milestones=80 ring_before=120 after=30 ===") {
		t.Fatalf("missing or malformed BEGIN header:\n%s", emitted[0])
	}
	if strings.Count(joined, "[BIONIC][QUEUE_TRACE][milestones][") != 80 {
		t.Fatalf("expected 80 milestone lines")
	}
	if strings.Count(joined, "[BIONIC][QUEUE_TRACE][ring_before][") != 120 {
		t.Fatalf("expected 120 ring_before lines")
	}
	if strings.Count(joined, "[BIONIC][QUEUE_TRACE][after][") != 30 {
		t.Fatalf("expected 30 after lines")
	}
	// Ring should have kept the latest 119 pre-trigger lines + the trigger line itself (starting at idx=031).
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][ring_before][001] 002c:trace:font:load idx=031 freetype") {
		t.Fatalf("ring buffer did not evict oldest entries as expected")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][ring_before][120] "+triggerLine) {
		t.Fatalf("ring buffer last entry should be the trigger line")
	}

	// Subsequent high-freq lines must be discarded without emitting again; EOF must be no-op.
	beforeCount := len(emitted)
	if forward := c.Observe("002c:trace:msg:post_message discarded"); forward {
		t.Fatalf("expected post-flush trace line to be discarded")
	}
	c.FlushOnEOF()
	if len(emitted) != beforeCount {
		t.Fatalf("expected no duplicate emission after flush, got %d vs %d", len(emitted), beforeCount)
	}
}

func TestQueueTraceCollectorFlushOnEarlyEOF(t *testing.T) {
	var emitted []string
	c := NewQueueTraceCollector(func(line string) {
		emitted = append(emitted, line)
	})

	c.Observe("002c:trace:winstation:open desktop=Default")
	c.Observe("002c:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.Observe("002c: create_msg_queue() = STATUS_ACCESS_DENIED")
	if len(emitted) != 0 {
		t.Fatalf("expected no emission before EOF with <30 after lines")
	}

	c.FlushOnEOF()
	if len(emitted) == 0 {
		t.Fatalf("expected FlushOnEOF to emit partial after snapshot")
	}
	joined := strings.Join(emitted, "\n")
	if !strings.Contains(joined, "reason=eof milestones=1 ring_before=2 after=1") {
		t.Fatalf("unexpected EOF snapshot header:\n%s", emitted[0])
	}

	// Calling FlushOnEOF again must be a no-op.
	count := len(emitted)
	c.FlushOnEOF()
	if len(emitted) != count {
		t.Fatalf("FlushOnEOF emitted twice")
	}
}

func TestQueueTraceNoOutputWhenNeverTriggered(t *testing.T) {
	var emitted []string
	c := NewQueueTraceCollector(func(line string) {
		emitted = append(emitted, line)
	})
	c.Observe("002c:trace:font:init ok")
	c.FlushOnEOF()
	if len(emitted) != 0 {
		t.Fatalf("expected zero emissions when trigger never occurred, got %d", len(emitted))
	}
}

func TestSupervisorStreamLinesWithQueueTraceKeepsStdoutPure(t *testing.T) {
	var stdoutBuf, stderrBuf bytes.Buffer
	emitter := NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true)
	sup := NewSupervisor(nil, nil, nil, emitter)
	sup.resetQueueDiagOnce()

	traceCollector := NewQueueTraceCollector(func(msg string) {
		sup.logf("%s", msg)
	})

	input := strings.Join([]string{
		"002c:trace:font:init loading freetype",
		"002c: create_msg_queue() = STATUS_INVALID_HANDLE",
		"002c:err:msg:get_server_queue_handle Cannot get server thread queue",
		"002c:warn:mapping:create_section failed",
	}, "\n") + "\n"

	var wg sync.WaitGroup
	wg.Add(1)
	sup.streamLinesWithTrace("wineboot:err", strings.NewReader(input), &wg, traceCollector)
	wg.Wait()

	if stdoutBuf.Len() != 0 {
		t.Fatalf("expected pure stdout in --json mode, got %q", stdoutBuf.String())
	}
	logs := stderrBuf.String()
	// High-freq lines must NOT appear as regular [wineboot:err] lines.
	if strings.Contains(logs, "[wineboot:err] 002c:trace:font:init") {
		t.Fatalf("high-freq trace line leaked to regular stderr stream:\n%s", logs)
	}
	if strings.Contains(logs, "[wineboot:err] 002c: create_msg_queue()") {
		t.Fatalf("high-freq +server line leaked to regular stderr stream:\n%s", logs)
	}
	if strings.Contains(logs, "[wineboot:err] 002c:warn:mapping:create_section") {
		t.Fatalf("high-freq warn line leaked to regular stderr stream:\n%s", logs)
	}
	// Regular :err: line and [BIONIC][QUEUE_TRACE] EOF snapshot must be present.
	if !strings.Contains(logs, "[wineboot:err] 002c:err:msg:get_server_queue_handle Cannot get server thread queue") {
		t.Fatalf("missing regular :err: line in stderr:\n%s", logs)
	}
	if !strings.Contains(logs, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=eof") {
		t.Fatalf("missing [BIONIC][QUEUE_TRACE] snapshot in stderr:\n%s", logs)
	}
}
