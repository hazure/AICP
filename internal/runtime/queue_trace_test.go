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

func TestExtractWineThreadIDAndHighFreqClassification(t *testing.T) {
	tidCases := []struct {
		line string
		want string
	}{
		{"002c:err:msg:get_server_queue_handle Cannot get server thread queue", "002c"},
		{"00A8: get_msg_queue_handle() = INVALID_HANDLE", "00a8"},
		{"000001F4:trace:winstation:open_winstation WinSta0", "000001f4"},
		{"abc: too short", ""},
		{"plain log line", ""},
	}
	for _, tc := range tidCases {
		if got := ExtractWineThreadID(tc.line); got != tc.want {
			t.Errorf("ExtractWineThreadID(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}

	hfCases := []struct {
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
	for _, tc := range hfCases {
		if got := IsHighFreqWineDebugLine(tc.line); got != tc.want {
			t.Errorf("IsHighFreqWineDebugLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestQueueTraceNoiseExclusionForSharedFileAndSuccessfulMappings(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// Flood 120 noisy get_mapping_info/create_mapping success lines containing shared_file=0000.
	// None of these should enter Bucket A (winstation_queue) or Bucket B (errors_loaddll).
	for i := 0; i < 120; i++ {
		c.Observe("srv", fmt.Sprintf(`002c: create_mapping( access=000f000d, flags=01000000 ) idx=%d`, i))
		c.Observe("srv", fmt.Sprintf(`002c: create_mapping() = 0 { handle=%04x }`, i+1))
		c.Observe("srv", fmt.Sprintf(`002c: get_mapping_info( handle=%04x, access=00000004 )`, i+1))
		c.Observe("srv", fmt.Sprintf(`002c: get_mapping_info() = 0 { size=00110000, shared_file=0000, name=L"kernel32.dll" }`))
	}

	// Real Bucket A and Bucket B entries MUST still enter unimpeded.
	c.Observe("srv", `002c: open_winstation( name=L"WinSta0" ) = OBJECT_NAME_NOT_FOUND`)
	c.Observe("cli", `002c:trace:winstation:winstation_init creating default desktop`)
	c.Observe("srv", `002c: open_mapping( name=L"\\KernelObjects\\__wine_session" ) = 0`)
	c.Observe("srv", `002c: get_msg_queue_handle() = INVALID_HANDLE`)
	c.Observe("srv", `002c: create_mapping() = NO_MEMORY { handle=0000 }`)
	c.Observe("cli", `002c:trace:loaddll:build_module Loaded L"C:\\windows\\system32\\win32u.dll"`)

	c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// 4 pre-trigger Bucket A lines + trigger line itself (contains "queue_handle") = 5.
	if !strings.Contains(joined, "trigger_tid=002c winstation_queue=5 errors_loaddll=3") {
		t.Fatalf("noise lines polluted Bucket A or Bucket B; header:\n%s", emitted[0])
	}
	// Verify Bucket A contains none of shared_file=0000 or get_mapping_info.
	for _, l := range emitted {
		if strings.Contains(l, "[winstation_queue][") && (strings.Contains(l, "shared_file=") || strings.Contains(l, "get_mapping_info")) {
			t.Fatalf("Bucket A leaked noisy mapping line: %s", l)
		}
		if strings.Contains(l, "[errors_loaddll][") && strings.Contains(l, ") = 0") {
			t.Fatalf("Bucket B leaked successful mapping line: %s", l)
		}
	}
	// Verify failed create_mapping() = NO_MEMORY was preserved in Bucket B.
	if !strings.Contains(joined, "[errors_loaddll][02] [srv] 002c: create_mapping() = NO_MEMORY { handle=0000 }") {
		t.Fatalf("Bucket B missed failed create_mapping line:\n%s", joined)
	}
}

func TestQueueTraceTriggerThreadHistorySurvivesParallelThreadFlood(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// Dynamic trigger thread ID 00a8 emits 10 key dual-stream lines.
	for i := 0; i < 5; i++ {
		c.Observe("srv", fmt.Sprintf("00a8: open_desktop( name=L\"Default\" ) step=%d", i))
		c.Observe("cli", fmt.Sprintf("00a8:trace:msg:get_server_queue_handle prep=%d", i))
	}

	// Parallel noisy thread 0044 floods 200 lines — completely evicts 00a8 from global ring_before (80).
	for i := 0; i < 200; i++ {
		c.Observe("srv", fmt.Sprintf("0044: set_key_value( hkey=002c, name=L\"Font_%03d\" )", i))
	}

	// Trigger happens on 00A8 (mixed uppercase to verify normalization).
	c.Observe("cli", "00A8:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	if !strings.Contains(joined, "trigger_tid=00a8") {
		t.Fatalf("failed to dynamically extract trigger_tid=00a8:\n%s", emitted[0])
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=00a8 count=11") {
		t.Fatalf("expected 11 lines (10 pre + 1 trigger) in trigger_thread_history for 00a8:\n%s", joined)
	}
	if !strings.Contains(joined, `[trigger_thread_history][01] [srv] 00a8: open_desktop( name=L"Default" ) step=0`) {
		t.Fatalf("trigger_thread_history missing earliest 00a8 srv line")
	}
	if !strings.Contains(joined, `[trigger_thread_history][11] [cli] 00A8:err:msg:get_server_queue_handle Cannot get server thread queue`) {
		t.Fatalf("trigger_thread_history missing trigger line")
	}
	// Verify atomic dump file also includes trigger_thread_history.
	dumpPath := filepath.Join(tmpDir, QueueTraceDumpFileName)
	dumpBytes, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("read atomic dump %s: %v", dumpPath, err)
	}
	if !strings.Contains(string(dumpBytes), "[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=00a8 count=11") {
		t.Fatalf("atomic dump file missing trigger_thread_history section")
	}
}

func TestQueueTraceIsolatedBucketsNoFontStarvationAndPostFlushSilence(t *testing.T) {
	tmpDir := t.TempDir()
	var emittedMu sync.Mutex
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emittedMu.Lock()
		emitted = append(emitted, line)
		emittedMu.Unlock()
	})

	// 1. Seed 5 Bucket A and 5 Bucket B lines.
	for i := 0; i < 5; i++ {
		if fwd := c.Observe("srv", fmt.Sprintf("002c: open_winstation() idx=%d", i)); fwd {
			t.Fatalf("expected +server line intercepted")
		}
		if fwd := c.Observe("cli", fmt.Sprintf("002c:trace:loaddll:build_module loaded mod_%d.dll", i)); fwd {
			t.Fatalf("expected :trace:loaddll: line intercepted")
		}
	}

	// 2. Flood 300 font lines — must NOT starve Bucket A or Bucket B.
	for i := 0; i < 300; i++ {
		if fwd := c.Observe("cli", fmt.Sprintf("002c:trace:font:add_font freetype idx=%03d", i)); fwd {
			t.Fatalf("expected :trace:font: line intercepted")
		}
	}

	// 3. Add another Bucket A & Bucket B line AFTER the 300-line font flood.
	c.Observe("srv", "002c: get_msg_queue_handle() = INVALID_HANDLE")
	c.Observe("cli", "002c:warn:seh:unwind STATUS_NO_MEMORY")

	// 4. Trigger line.
	if fwd := c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue"); !fwd {
		t.Fatalf("expected :err: trigger line forwarded")
	}

	// 5. Feed 40 interleaved trailing lines.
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

	// 6 pre-trigger Bucket A lines + trigger line itself (contains "queue_handle") = 7.
	if !strings.Contains(joined, "trigger_tid=002c winstation_queue=7 errors_loaddll=7 font_head=25 font_tail=25 font_total=300 trigger_thread_history=80 ring_before=80 after=40") {
		t.Fatalf("unexpected snapshot header:\n%s", emitted[0])
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][01] [cli] 002c:trace:font:add_font freetype idx=000") {
		t.Fatalf("font_head missing first font line")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][25] [cli] 002c:trace:font:add_font freetype idx=299") {
		t.Fatalf("font_tail missing idx=299")
	}

	// Verify no leftover temp files in dump dir.
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("readdir tmpDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != QueueTraceDumpFileName {
		t.Fatalf("unexpected files left in dump dir: %v", entries)
	}

	// 6. Post-flush high-freq lines must remain silently intercepted and emit nothing more.
	for i := 0; i < 50; i++ {
		if fwd := c.Observe("srv", fmt.Sprintf("09a4: get_handle_fd( handle=0010 ) #%d", i)); fwd {
			t.Fatalf("expected post-flush +server line silently intercepted")
		}
		if fwd := c.Observe("cli", "002c:trace:msg:post_message flood"); fwd {
			t.Fatalf("expected post-flush :trace: line silently intercepted")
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
			c.Observe("cli", fmt.Sprintf("002c:warn:seh:after_%d", i))
		}
	}()
	wg.Wait()
	c.FlushOnEOF()

	emittedMu.Lock()
	joined := strings.Join(emitted, "\n")
	emittedMu.Unlock()

	if strings.Count(joined, "=== BEGIN snapshot ") != 1 {
		t.Fatalf("expected exactly 1 snapshot BEGIN under concurrent dual stream")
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
