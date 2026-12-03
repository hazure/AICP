package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hazure/aicp/internal/version"
)

func TestAppendWinebootDebugChannelsUsesRealWineChannelsAndOverridesExtraEnv(t *testing.T) {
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
	want := "fixme-all,+wineboot,+explorer,+system,+driver,+seh,+winstation,+win,+msg,+gdi,+waylanddrv,warn+font,warn+virtual"
	if finalVal != want {
		t.Fatalf("expected WINEDEBUG=%q, got %q", want, finalVal)
	}
	for _, forbidden := range []string{"+module", "+ntuser", "+sysparams", "+user", ",+font"} {
		if strings.Contains(finalVal, forbidden) {
			t.Fatalf("expected %q absent from WINEDEBUG, got %q", forbidden, finalVal)
		}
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
		{"002c:trace:wineboot:main starting wineboot", true},
		{"004c:trace:explorer:manage_desktop creating desktop", true},
		{"002c:trace:font:add_font_face L\"DejaVu\"", true},
		{"002c:warn:font:load_font fallback", true},
		{"002c:warn:virtual:alloc_virtual_memory STATUS_NO_MEMORY", true},
		{"002c: create_msg_queue() = STATUS_ACCESS_DENIED", true},
		{"0000002c: get_msg_queue_handle() = 0", true},
		{"002c:err:msg:get_server_queue_handle Cannot get server thread queue", false},
		{"004c:err:win:get_desktop_window failed to create desktop window", false},
		{"0054:err:explorer:manage_desktop CreateWindow failed with error 6", false},
		{"002c:err:font:init_freetype cannot load libfreetype.so", false},
		{"abc: not enough hex digits", false},
		{"plain log line", false},
	}
	for _, tc := range hfCases {
		if got := IsHighFreqWineDebugLine(tc.line); got != tc.want {
			t.Errorf("IsHighFreqWineDebugLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestQueueTraceDropsRtlInitializeExtendedContext2AndIsolatesFonts(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// 1. Flood 300 RtlInitializeExtendedContext2 lines (including trace/warn/err variants with bait tokens)
	// — every single one must be silently dropped (Observe returns false) and enter ZERO buckets.
	for i := 0; i < 100; i++ {
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:trace:seh:RtlInitializeExtendedContext2 flags=0x%x desktop win`, i)); fwd {
			t.Fatalf("expected trace RtlInitializeExtendedContext2 silently dropped")
		}
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:warn:seh:RtlInitializeExtendedContext2 unsupported flags=0x%x`, i)); fwd {
			t.Fatalf("expected warn RtlInitializeExtendedContext2 silently dropped")
		}
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:err:seh:RtlInitializeExtendedContext2 unexpected err idx=%d`, i)); fwd {
			t.Fatalf("expected err RtlInitializeExtendedContext2 silently dropped")
		}
	}

	// 2. Flood 500 ordinary font lines (250 :trace:font: + 250 :warn:font:) containing bait tokens
	// that must NEVER enter win32u_init, winstation_queue, or per-thread trigger_thread_history.
	for i := 0; i < 250; i++ {
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:trace:font:add_font_face idx=%03d desktop win :explorer: :err: bait`, i)); fwd {
			t.Fatalf("expected :trace:font: line intercepted")
		}
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:warn:font:load_font_entry idx=%03d winstation msg :wineboot: bait`, i)); fwd {
			t.Fatalf("expected :warn:font: line intercepted")
		}
	}

	// 3. Emit exact Bucket B (win32u_init) categories covering all real Wine channels + allowed font entries.
	win32uEvents := []string{
		`002c:trace:wineboot:main updating prefix`,
		`002c:trace:explorer:manage_desktop initializing desktop manager`,
		`002c:trace:system:SystemParametersInfoW action=0x14`,
		`002c:trace:driver:load_driver L"wayland"`,
		`002c:trace:seh:dispatch_exception code=0xc0000005`,
		`002c:trace:winstation:winstation_init opening WinSta0`,
		`002c:trace:win:create_desktop_window Default desktop setup`,
		`002c:trace:msg:get_server_queue_handle querying queue`,
		`002c:trace:gdi:gdi_init initializing GDI`,
		`002c:trace:waylanddrv:wayland_process_init connected display`,
		`002c:trace:font:init_freetype loaded libfreetype.so handle=0x1`,
		`002c:trace:font:font_init completed system font scan`,
		`002c:err:font:load_system_fonts missing fallback font`,
		`002c:warn:virtual:map_image STATUS_CONFLICTING_ADDRESSES`,
		`002c:err:seh:raise_status status=0xc0000017`,
	}
	for _, ev := range win32uEvents {
		c.Observe("cli", ev)
	}

	// 4. Trigger primary queue snapshot.
	if fwd := c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue"); !fwd {
		t.Fatalf("expected :err: trigger line forwarded")
	}
	// Also feed an RtlInitializeExtendedContext2 line into the after window — must NOT enter after bucket either.
	if fwd := c.Observe("cli", "002c:trace:seh:RtlInitializeExtendedContext2 after_noise"); fwd {
		t.Fatalf("expected post-trigger RtlInitializeExtendedContext2 silently dropped")
	}
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// Expected counts:
	// - winstation_queue: explorer(desktop) + winstation + win(desktop) + trace:msg + trigger(queue_handle) = 5
	// - win32u_init: 15 seeded events + 1 trigger = 16
	// - trigger_thread_history: 15 seeded events + 1 trigger = 16
	// - font_head: 30, font_tail: 60, font_total: 503
	// - after: 0 (the single RtlInitializeExtendedContext2 line was dropped before entering after)
	wantHeader := "trigger_tid=002c winstation_queue=5 win32u_init=16 font_head=30 font_tail=60 font_total=503 trigger_thread_history=16 ring_before=80 after=0"
	if !strings.Contains(joined, wantHeader) {
		t.Fatalf("unexpected snapshot header:\ngot:  %s\nwant substring: %s", emitted[0], wantHeader)
	}

	for _, l := range emitted {
		if !strings.Contains(l, "snapshot saved atomically to ") && strings.Contains(l, "RtlInitializeExtendedContext2") {
			t.Fatalf("RtlInitializeExtendedContext2 leaked into snapshot line: %s", l)
		}
	}

	for _, l := range emitted {
		if strings.Contains(l, "[win32u_init][") &&
			(strings.Contains(l, "add_font_face") || strings.Contains(l, "load_font_entry")) {
			t.Fatalf("ordinary font line leaked into win32u_init: %s", l)
		}
		if strings.Contains(l, "[trigger_thread_history][") &&
			(strings.Contains(l, "add_font_face") || strings.Contains(l, "load_font_entry")) {
			t.Fatalf("ordinary font line leaked into trigger_thread_history: %s", l)
		}
		if strings.Contains(l, "[winstation_queue][") &&
			(strings.Contains(l, "add_font_face") || strings.Contains(l, "load_font_entry")) {
			t.Fatalf("ordinary font line leaked into winstation_queue: %s", l)
		}
	}

	// Verify all real Wine channels + allowed font milestones/errors ARE present in win32u_init.
	for _, mustKeep := range []string{
		"002c:trace:wineboot:main updating prefix",
		"002c:trace:explorer:manage_desktop initializing desktop manager",
		"002c:trace:system:SystemParametersInfoW action=0x14",
		"002c:trace:driver:load_driver L\"wayland\"",
		"002c:trace:seh:dispatch_exception code=0xc0000005",
		"002c:trace:gdi:gdi_init initializing GDI",
		"002c:trace:waylanddrv:wayland_process_init connected display",
		"002c:trace:font:init_freetype loaded libfreetype.so handle=0x1",
		"002c:trace:font:font_init completed system font scan",
		"002c:err:font:load_system_fonts missing fallback font",
		"002c:warn:virtual:map_image STATUS_CONFLICTING_ADDRESSES",
	} {
		if !strings.Contains(joined, mustKeep) {
			t.Fatalf("expected event %q in snapshot", mustKeep)
		}
	}

	// Verify font_head retains first 30 entries and font_tail retains final 60 entries.
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][01] [cli] 002c:trace:font:add_font_face idx=000") {
		t.Fatalf("font_head missing first font entry")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][30] [cli] 002c:warn:font:load_font_entry idx=014") {
		t.Fatalf("font_head missing 30th font entry")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][58] [cli] 002c:trace:font:init_freetype loaded libfreetype.so handle=0x1") ||
		!strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][59] [cli] 002c:trace:font:font_init completed system font scan") ||
		!strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][60] [cli] 002c:err:font:load_system_fonts missing fallback font") {
		t.Fatalf("font_tail did not preserve final 60 entries")
	}
}

func TestQueueTraceWin32uInitCap200AndTriggerThreadHistoryCap250(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	for i := 0; i < 280; i++ {
		c.Observe("cli", fmt.Sprintf(`002c:trace:seh:RtlInitializeExtendedContext2 drop_%03d`, i))
		c.Observe("cli", fmt.Sprintf(`002c:trace:font:enum_font_families noise_trace_%03d`, i))
		if i < 220 {
			c.Observe("cli", fmt.Sprintf(`002c:warn:font:enum_font_families noise_warn_%03d`, i))
		}
		c.Observe("cli", fmt.Sprintf(`002c:trace:wineboot:step_%03d ok`, i))
	}
	for i := 0; i < 200; i++ {
		c.Observe("cli", fmt.Sprintf(`0044:trace:win:enumerate_window idx=%03d`, i))
	}

	c.Observe("cli", "002C:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	if !strings.Contains(joined, "trigger_tid=002c ") ||
		!strings.Contains(joined, "win32u_init=200 ") ||
		!strings.Contains(joined, "font_head=30 font_tail=60 font_total=500 ") ||
		!strings.Contains(joined, "trigger_thread_history=250 ") {
		t.Fatalf("unexpected caps in header:\n%s", emitted[0])
	}
	if !strings.Contains(joined, `[win32u_init][001] [cli] 002c:trace:wineboot:step_000 ok`) ||
		!strings.Contains(joined, `[win32u_init][200] [cli] 002c:trace:wineboot:step_199 ok`) {
		t.Fatalf("win32u_init missing expected 000..199 range")
	}
	if !strings.Contains(joined, `[trigger_thread_history][001] [cli] 002c:trace:wineboot:step_031 ok`) ||
		!strings.Contains(joined, `[trigger_thread_history][249] [cli] 002c:trace:wineboot:step_279 ok`) ||
		!strings.Contains(joined, `[trigger_thread_history][250] [cli] 002C:err:msg:get_server_queue_handle Cannot get server thread queue`) {
		t.Fatalf("trigger_thread_history did not preserve exact 250-entry tail")
	}
	for _, l := range emitted {
		if !strings.Contains(l, "snapshot saved atomically to ") && strings.Contains(l, "RtlInitializeExtendedContext2") {
			t.Fatalf("RtlInitializeExtendedContext2 leaked into snapshot line: %s", l)
		}
	}
}

func TestQueueTraceThreeTriggersDesktopAndExplorerTraceAtomicAppend(t *testing.T) {
	t.Run("QueueThenDesktopThenExplorer120Lines", func(t *testing.T) {
		tmpDir := t.TempDir()
		var emittedMu sync.Mutex
		var emitted []string
		c := NewQueueTraceCollector(tmpDir, func(line string) {
			emittedMu.Lock()
			emitted = append(emitted, line)
			emittedMu.Unlock()
		})

		// 1. Primary thread 002c triggers QUEUE_TRACE and flushes via 40 after lines.
		c.Observe("cli", "002c:trace:wineboot:init_session start")
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		for i := 0; i < 40; i++ {
			c.Observe("cli", fmt.Sprintf("002c:trace:seh:after_%02d", i))
		}

		// 2. Thread 004c emits 120 non-font traces + font & RtlInitializeExtendedContext2 noise, then triggers DESKTOP_TRACE.
		for i := 0; i < 120; i++ {
			c.Observe("cli", fmt.Sprintf("004c:trace:seh:RtlInitializeExtendedContext2 drop_%03d", i))
			c.Observe("cli", fmt.Sprintf("004c:trace:font:add_font_face noise_%03d", i))
			c.Observe("cli", fmt.Sprintf("004c:trace:waylanddrv:desktop_step_%03d", i))
		}
		if fwd := c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window"); !fwd {
			t.Fatalf("expected desktop window error forwarded")
		}
		// Second occurrence must NOT re-trigger DESKTOP_TRACE.
		c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window")

		// 3. Thread 0054 (explorer.exe) emits 160 non-font traces + font & RtlInitializeExtendedContext2 noise,
		// then triggers EXPLORER_TRACE via "CreateWindow failed with error 6".
		for i := 0; i < 160; i++ {
			c.Observe("cli", fmt.Sprintf("0054:trace:seh:RtlInitializeExtendedContext2 drop_%03d", i))
			c.Observe("cli", fmt.Sprintf("0054:warn:font:load_font noise_%03d", i))
			c.Observe("cli", fmt.Sprintf("0054:trace:explorer:window_step_%03d", i))
		}
		if fwd := c.Observe("cli", "0054:err:explorer:manage_desktop CreateWindow failed with error 6"); !fwd {
			t.Fatalf("expected CreateWindow failed with error 6 forwarded")
		}
		// Second occurrence must NOT re-trigger EXPLORER_TRACE.
		c.Observe("cli", "0054:err:explorer:manage_desktop CreateWindow failed with error 6")

		// 4. After all 3 triggers completed, high-freq lines remain silently intercepted.
		if fwd := c.Observe("cli", "0054:trace:explorer:post_all_silence"); fwd {
			t.Fatalf("expected post-all high-freq line intercepted")
		}
		c.FlushOnEOF()

		emittedMu.Lock()
		joined := strings.Join(emitted, "\n")
		emittedMu.Unlock()

		if strings.Count(joined, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot ") != 1 {
			t.Fatalf("expected exactly 1 QUEUE_TRACE BEGIN")
		}
		if strings.Count(joined, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace ") != 1 {
			t.Fatalf("expected exactly 1 DESKTOP_TRACE BEGIN (sync.Once)")
		}
		if strings.Count(joined, "[BIONIC][EXPLORER_TRACE] === BEGIN explorer_trace ") != 1 {
			t.Fatalf("expected exactly 1 EXPLORER_TRACE BEGIN (sync.Once)")
		}

		// Verify DESKTOP_TRACE captured exact last 80 lines for 004c (desktop_step_041..desktop_step_119 + trigger).
		if !strings.Contains(joined, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=80 ===") ||
			!strings.Contains(joined, "[BIONIC][DESKTOP_TRACE][001] [cli] 004c:trace:waylanddrv:desktop_step_041") ||
			!strings.Contains(joined, "[BIONIC][DESKTOP_TRACE][080] [cli] 004c:err:win:get_desktop_window failed to create desktop window") {
			t.Fatalf("DESKTOP_TRACE did not preserve exact 80-entry tail for 004c")
		}

		// Verify EXPLORER_TRACE captured exact last 120 lines for 0054:
		// 160 non-font lines (000..159) + 1 trigger = 161 -> last 120 are window_step_041..window_step_159 + trigger.
		if !strings.Contains(joined, "[BIONIC][EXPLORER_TRACE] === BEGIN explorer_trace trigger_tid=0054 count=120 ===") ||
			!strings.Contains(joined, "[BIONIC][EXPLORER_TRACE][001] [cli] 0054:trace:explorer:window_step_041") ||
			!strings.Contains(joined, "[BIONIC][EXPLORER_TRACE][119] [cli] 0054:trace:explorer:window_step_159") ||
			!strings.Contains(joined, "[BIONIC][EXPLORER_TRACE][120] [cli] 0054:err:explorer:manage_desktop CreateWindow failed with error 6") {
			t.Fatalf("EXPLORER_TRACE did not preserve exact 120-entry tail for 0054")
		}

		for _, l := range emitted {
			if !strings.Contains(l, "snapshot saved atomically to ") && strings.Contains(l, "RtlInitializeExtendedContext2") {
				t.Fatalf("RtlInitializeExtendedContext2 leaked into emitted trace line: %s", l)
			}
		}
		for _, l := range emitted {
			if (strings.Contains(l, "[BIONIC][DESKTOP_TRACE][") || strings.Contains(l, "[BIONIC][EXPLORER_TRACE][")) &&
				(strings.Contains(l, "add_font_face") || strings.Contains(l, "load_font")) {
				t.Fatalf("ordinary font line leaked into thread trace: %s", l)
			}
		}

		// Verify dump file contains all 3 snapshots in order with zero leftover temp files.
		dumpBytes, err := os.ReadFile(filepath.Join(tmpDir, QueueTraceDumpFileName))
		if err != nil {
			t.Fatalf("read dump file: %v", err)
		}
		dumpText := string(dumpBytes)
		qIdx := strings.Index(dumpText, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot ")
		dIdx := strings.Index(dumpText, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=80 ===")
		eIdx := strings.Index(dumpText, "[BIONIC][EXPLORER_TRACE] === BEGIN explorer_trace trigger_tid=0054 count=120 ===")
		if qIdx < 0 || dIdx <= qIdx || eIdx <= dIdx {
			t.Fatalf("expected QUEUE_TRACE -> DESKTOP_TRACE -> EXPLORER_TRACE in dump file (q=%d d=%d e=%d)", qIdx, dIdx, eIdx)
		}
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatalf("readdir tmpDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != QueueTraceDumpFileName {
			t.Fatalf("unexpected temp files left in dump dir: %v", entries)
		}
	})

	t.Run("ExplorerFirstThenDesktopThenQueuePreservesAllThreeInDump", func(t *testing.T) {
		tmpDir := t.TempDir()
		var emitted []string
		c := NewQueueTraceCollector(tmpDir, func(line string) {
			emitted = append(emitted, line)
		})

		c.Observe("cli", "0054:trace:explorer:init_desktop attempt=1")
		c.Observe("cli", "0054:err:explorer:manage_desktop CreateWindow failed with error 6")
		c.Observe("cli", "004c:trace:win:create_desktop attempt=1")
		c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window")
		c.Observe("cli", "002c:trace:wineboot:init_queue attempt=1")
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		c.FlushOnEOF()

		dumpBytes, err := os.ReadFile(filepath.Join(tmpDir, QueueTraceDumpFileName))
		if err != nil {
			t.Fatalf("read dump file: %v", err)
		}
		dumpText := string(dumpBytes)
		if !strings.Contains(dumpText, "[BIONIC][EXPLORER_TRACE] === BEGIN explorer_trace trigger_tid=0054 count=2 ===") ||
			!strings.Contains(dumpText, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=2 ===") ||
			!strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=eof trigger_tid=002c ") {
			t.Fatalf("dump missing one or more snapshots in reverse trigger order:\n%s", dumpText)
		}
	})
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
			c.Observe("cli", fmt.Sprintf("002c:trace:wineboot:step_%d", i))
			c.Observe("cli", fmt.Sprintf("004c:trace:win:desktop_prep_%d", i))
			c.Observe("cli", fmt.Sprintf("0054:trace:explorer:create_prep_%d", i))
			c.Observe("cli", fmt.Sprintf("0054:trace:seh:RtlInitializeExtendedContext2 drop_%d", i))
		}
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window")
		c.Observe("cli", "0054:err:explorer:manage_desktop CreateWindow failed with error 6")
		for i := 0; i < 60; i++ {
			c.Observe("cli", fmt.Sprintf("002c:trace:seh:after_%d", i))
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
	if strings.Count(joined, "=== BEGIN desktop_trace ") != 1 {
		t.Fatalf("expected exactly 1 desktop_trace BEGIN under concurrent dual stream")
	}
	if strings.Count(joined, "=== BEGIN explorer_trace ") != 1 {
		t.Fatalf("expected exactly 1 explorer_trace BEGIN under concurrent dual stream")
	}
	if !strings.Contains(joined, "=== END snapshot ===") ||
		!strings.Contains(joined, "=== END desktop_trace ===") ||
		!strings.Contains(joined, "=== END explorer_trace ===") {
		t.Fatalf("missing snapshot END markers")
	}
}

func TestRepeatedLineSuppressorAndBuildBannerPureStdout(t *testing.T) {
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
		lines = append(lines, "004c:err:win:get_desktop_window failed to create desktop window")
	}
	for i := 0; i < 22; i++ {
		lines = append(lines, "02b8:err:waylanddrv:wayland_process_init optional protocol missing")
	}
	for i := 0; i < 21; i++ {
		lines = append(lines, "_r_debug not found in ld.so")
	}
	lines = append(lines, "0054:err:explorer:manage_desktop CreateWindow failed with error 6")
	lines = append(lines, "0054:trace:seh:RtlInitializeExtendedContext2 flags=0x1")
	lines = append(lines, "002c:trace:font:add_font_face L\"DejaVu\"")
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
	if got := strings.Count(logs, "[wineboot:err] 004c:err:win:get_desktop_window failed to create desktop window"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded desktop error lines, got %d", got)
	}
	if got := strings.Count(logs, "[wineboot:err] 02b8:err:waylanddrv:wayland_process_init optional protocol missing"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded wayland_process_init lines, got %d", got)
	}
	if got := strings.Count(logs, "[wineboot:err] _r_debug not found in ld.so"); got != 20 {
		t.Fatalf("expected exactly 20 forwarded _r_debug lines, got %d", got)
	}
	if strings.Contains(logs, "[wineboot:err] 0980: get_handle_fd") ||
		strings.Contains(logs, "[wineboot:err] 002c:trace:font:add_font_face") ||
		strings.Contains(logs, "RtlInitializeExtendedContext2") {
		t.Fatalf("high-freq or RtlInitializeExtendedContext2 line leaked into regular [wineboot:err] stream")
	}
	if !strings.Contains(logs, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c ") {
		t.Fatalf("missing DESKTOP_TRACE emission in stderr")
	}
	if !strings.Contains(logs, "[BIONIC][EXPLORER_TRACE] === BEGIN explorer_trace trigger_tid=0054 ") {
		t.Fatalf("missing EXPLORER_TRACE emission in stderr")
	}
	if !strings.Contains(logs, `[BIONIC][LOG_SUPPRESS] tag=wineboot:err limit=20 suppressed_total=23 breakdown=["Cannot get server thread queue"=15, "failed to create desktop window"=5, "wayland_process_init"=2, "_r_debug not found in ld.so"=1]`) {
		t.Fatalf("missing or unexpected suppression summary in logs:\n%s", logs)
	}
}

func TestSupervisorLaunchEmitsBuildBannerToStderrWithPureJSONStdout(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "wine")
	prefixDir := filepath.Join(tmp, "prefix")
	gameDir := filepath.Join(tmp, "game")
	exePath := filepath.Join(gameDir, "stub.exe")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, gameDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	for _, f := range []string{
		filepath.Join(prefixDir, ".update-timestamp"),
		filepath.Join(prefixDir, "system.reg"),
		exePath,
	} {
		if err := os.WriteFile(f, []byte("ok\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	emitter := NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true)
	runner := &fakeCommandRunner{}
	probe := fakeProbe{files: map[string]bool{}}
	sup := NewSupervisor(runner, probe, NewRegistry(), emitter)

	_, err := sup.Launch(context.Background(), SessionConfig{
		SessionID:      "build-banner-check",
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exePath,
	}, map[string]string{"TMPDIR": tmp})
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}

	for _, line := range strings.Split(strings.TrimSpace(stdoutBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var obj map[string]any
		if jsonErr := json.Unmarshal([]byte(line), &obj); jsonErr != nil {
			t.Fatalf("non-JSON content leaked to stdout: %q (err=%v)", line, jsonErr)
		}
	}

	info := version.Current()
	wantBanner := fmt.Sprintf("[BIONIC][BUILD] version=%s buildNumber=%s commit=%s", info.Version, info.BuildNumber, info.Commit)
	stderrLines := strings.Split(strings.TrimSpace(stderrBuf.String()), "\n")
	if len(stderrLines) == 0 || !strings.Contains(stderrLines[0], wantBanner) {
		t.Fatalf("expected first stderr launch line to contain %q, got first line %q", wantBanner, stderrLines[0])
	}
}
