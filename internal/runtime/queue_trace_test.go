package runtime

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAppendWinebootDebugChannelsIncludesLoaddllAndOverridesExtraEnv(t *testing.T) {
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
	want := "fixme-all,+server,+winstation,+font,+msg,+loaddll,warn+virtual,warn+mapping,warn+module,warn+seh"
	if finalVal != want {
		t.Fatalf("expected WINEDEBUG=%q, got %q", want, finalVal)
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

func TestQueueTraceIsolatedBucketsNoFontStarvationAndAtomicDump(t *testing.T) {
	tmpDir := t.TempDir()
	var emittedMu sync.Mutex
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emittedMu.Lock()
		emitted = append(emitted, line)
		emittedMu.Unlock()
	})

	// 1. Seed 5 Bucket A (winstation_queue) and 5 Bucket B (errors_loaddll) lines.
	for i := 0; i < 5; i++ {
		if fwd := c.Observe("srv", fmt.Sprintf("002c: init_first_thread() winstation idx=%d", i)); fwd {
			t.Fatalf("expected +server line intercepted")
		}
		if fwd := c.Observe("cli", fmt.Sprintf("002c:trace:loaddll:build_module loaded mod_%d.dll", i)); fwd {
			t.Fatalf("expected :trace:loaddll: line intercepted")
		}
	}

	// 2. Flood 300 font lines — must NOT starve Bucket A or Bucket B.
	for i := 0; i < 300; i++ {
		line := fmt.Sprintf("002c:trace:font:add_font freetype idx=%03d", i)
		if fwd := c.Observe("cli", line); fwd {
			t.Fatalf("expected :trace:font: line intercepted")
		}
	}

	// 3. Add another Bucket A & Bucket B line AFTER the 300-line font flood to verify headroom.
	c.Observe("srv", "002c: get_msg_queue_handle() = INVALID_HANDLE")
	c.Observe("cli", "002c:warn:virtual:map_section STATUS_NO_MEMORY")

	// 4. Trigger line (regular :err: must be forwarded).
	triggerLine := "002c:err:msg:get_server_queue_handle Cannot get server thread queue"
	if fwd := c.Observe("cli", triggerLine); !fwd {
		t.Fatalf("expected :err: trigger line to be forwarded")
	}

	// 5. Feed 40 interleaved trailing lines from srv and cli.
	for i := 0; i < 40; i++ {
		src := "srv"
		line := fmt.Sprintf("002c: get_desktop_window() = INVALID_HANDLE #%02d", i)
		if i%2 == 1 {
			src = "cli"
			line = fmt.Sprintf("002c:warn:seh:raise_exception after_%02d", i)
		}
		if fwd := c.Observe(src, line); fwd {
			t.Fatalf("expected high-freq after line intercepted")
		}
	}

	emittedMu.Lock()
	joined := strings.Join(emitted, "\n")
	countBeforePostFlood := len(emitted)
	emittedMu.Unlock()

	if !strings.Contains(joined, "winstation_queue=6 errors_loaddll=7 font_head=25 font_tail=25 font_total=300 ring_before=80 after=40") {
		t.Fatalf("unexpected snapshot header:\n%s", emitted[0])
	}
	// Verify font_head kept idx=000..024 and font_tail kept idx=275..299.
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][01] [cli] 002c:trace:font:add_font freetype idx=000") {
		t.Fatalf("font_head missing first font line")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][25] [cli] 002c:trace:font:add_font freetype idx=024") {
		t.Fatalf("font_head missing 25th font line")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][01] [cli] 002c:trace:font:add_font freetype idx=275") {
		t.Fatalf("font_tail missing idx=275")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][25] [cli] 002c:trace:font:add_font freetype idx=299") {
		t.Fatalf("font_tail missing idx=299")
	}
	// Verify Bucket A and Bucket B captured both pre-flood and post-flood lines.
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][winstation_queue][06] [srv] 002c: get_msg_queue_handle() = INVALID_HANDLE") {
		t.Fatalf("Bucket A was starved by font flood")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][errors_loaddll][07] [cli] 002c:warn:virtual:map_section STATUS_NO_MEMORY") {
		t.Fatalf("Bucket B was starved by font flood")
	}

	// Verify atomic dump file TMPDIR/aicl_queue_trace.log exists and no temp files remain.
	dumpPath := filepath.Join(tmpDir, QueueTraceDumpFileName)
	dumpBytes, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("expected atomic dump at %s: %v", dumpPath, err)
	}
	if !strings.Contains(string(dumpBytes), "=== END snapshot ===") {
		t.Fatalf("atomic dump file truncated or incomplete")
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("readdir tmpDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != QueueTraceDumpFileName {
		t.Fatalf("unexpected files left in dump dir: %v", entries)
	}

	// 6. After flush, subsequent +server / :trace: / :warn: lines must continue to be silently dropped.
	for i := 0; i < 50; i++ {
		if fwd := c.Observe("srv", fmt.Sprintf("09a4: get_handle_fd( handle=0010 ) #%d", i)); fwd {
			t.Fatalf("expected post-flush +server line to remain silently intercepted")
		}
		if fwd := c.Observe("cli", "002c:trace:msg:post_message flood"); fwd {
			t.Fatalf("expected post-flush :trace: line to remain silently intercepted")
		}
	}
	c.FlushOnEOF()

	emittedMu.Lock()
	countAfterPostFlood := len(emitted)
	emittedMu.Unlock()
	if countAfterPostFlood != countBeforePostFlood {
		t.Fatalf("expected no additional snapshot emissions after flush (%d vs %d)", countAfterPostFlood, countBeforePostFlood)
	}
}

func TestQueueTraceConcurrentDualStream(t *testing.T) {
	tmpDir := t.TempDir()
	var emittedMu sync.Mutex
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emittedMu.Lock()
		emitted = append(emitted, line)
		emittedMu.Unlock()
	})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			c.Observe("srv", fmt.Sprintf("002c: get_thread_desktop( tid=002c ) #%d", i))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			c.Observe("cli", fmt.Sprintf("002c:trace:font:load freetype_%d", i))
		}
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		for i := 0; i < 60; i++ {
			c.Observe("cli", fmt.Sprintf("002c:warn:mapping:after_%d", i))
		}
	}()
	wg.Wait()
	c.FlushOnEOF()

	emittedMu.Lock()
	joined := strings.Join(emitted, "\n")
	emittedMu.Unlock()

	if strings.Count(joined, "=== BEGIN snapshot ") != 1 {
		t.Fatalf("expected exactly 1 snapshot BEGIN under concurrent dual stream, got:\n%s", joined)
	}
	if !strings.Contains(joined, "=== END snapshot ===") {
		t.Fatalf("missing snapshot END marker")
	}
}

func TestRepeatedLineSuppressorAndPureStdout(t *testing.T) {
	var stdoutBuf, stderrBuf bytes.Buffer
	emitter := NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true)
	sup := NewSupervisor(nil, nil, nil, emitter)
	sup.resetQueueDiagOnce()

	traceCollector := NewQueueTraceCollector(t.TempDir(), func(msg string) {
		sup.logf("%s", msg)
	})
	suppressor := NewRepeatedLineSuppressor(20)

	var lines []string
	for i := 0; i < 35; i++ {
		lines = append(lines, "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
	}
	for i := 0; i < 25; i++ {
		lines = append(lines, "0024:err:win:get_desktop_window failed to create desktop window")
	}
	for i := 0; i < 22; i++ {
		lines = append(lines, "02b8:err:waylanddrv:wayland_process_init optional protocol missing")
	}
	for i := 0; i < 21; i++ {
		lines = append(lines, "_r_debug not found in ld.so")
	}
	// Interleaved +server high-freq lines that must never reach regular output.
	lines = append(lines, "0980: get_handle_fd( handle=000c )")

	var wg sync.WaitGroup
	wg.Add(1)
	sup.streamLinesWithTrace("wineboot:err", strings.NewReader(strings.Join(lines, "\n")+"\n"), &wg, traceCollector, "cli", suppressor)
	wg.Wait()

	if stdoutBuf.Len() != 0 {
		t.Fatalf("expected pure stdout in --json mode, got %q", stdoutBuf.String())
	}
	logs := stderrBuf.String()

	if got := strings.Count(logs, "[wineboot:err] 002c:err:msg:get_server_queue_handle Cannot get server thread queue"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded queue error lines, got %d", got)
	}
	if got := strings.Count(logs, "[wineboot:err] 0024:err:win:get_desktop_window failed to create desktop window"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded desktop error lines, got %d", got)
	}
	if got := strings.Count(logs, "[wineboot:err] 02b8:err:waylanddrv:wayland_process_init optional protocol missing"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded wayland_process_init lines, got %d", got)
	}
	if got := strings.Count(logs, "[wineboot:err] _r_debug not found in ld.so"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded _r_debug lines, got %d", got)
	}
	if strings.Contains(logs, "[wineboot:err] 0980: get_handle_fd") {
		t.Fatalf("+server line leaked into regular [wineboot:err] stream")
	}
	if !strings.Contains(logs, `[BIONIC][LOG_SUPPRESS] tag=wineboot:err limit=20 suppressed_total=23 breakdown=["Cannot get server thread queue"=15, "failed to create desktop window"=5, "wayland_process_init"=2, "_r_debug not found in ld.so"=1]`) {
		t.Fatalf("missing or unexpected suppression summary in logs:\n%s", logs)
	}
}
