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

func TestAppendWinebootDebugChannelsUsesWin32uFontAndOverridesExtraEnv(t *testing.T) {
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
	want := "fixme-all,+ntuser,+sysparams,+gdi,+user,+driver,+waylanddrv,+winstation,+win,+msg,+font,warn+seh,warn+virtual"
	if finalVal != want {
		t.Fatalf("expected WINEDEBUG=%q, got %q", want, finalVal)
	}
	if strings.Contains(finalVal, "+module") {
		t.Fatalf("expected +module removed from WINEDEBUG, got %q", finalVal)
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
		{"002c:trace:ntuser:get_desktop_window ()", true},
		{"002c:trace:font:add_font_face L\"DejaVu\"", true},
		{"002c:warn:font:load_font fallback", true},
		{"002c:warn:virtual:alloc_virtual_memory STATUS_NO_MEMORY", true},
		{"002c: create_msg_queue() = STATUS_ACCESS_DENIED", true},
		{"0000002c: get_msg_queue_handle() = 0", true},
		{"002c:err:msg:get_server_queue_handle Cannot get server thread queue", false},
		{"004c:err:win:get_desktop_window failed to create desktop window", false},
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

func TestQueueTraceFontIsolation500LinesZeroStarvationAndFontTail60(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// 1. Flood 500 ordinary font lines (250 :trace:font: + 250 :warn:font:) containing bait tokens
	// (desktop/winstation/user/win/msg/status_) that must NEVER enter win32u_init, winstation_queue,
	// or per-thread trigger_thread_history.
	for i := 0; i < 250; i++ {
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:trace:font:add_font_face idx=%03d desktop win user :err: bait`, i)); fwd {
			t.Fatalf("expected :trace:font: line intercepted")
		}
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:warn:font:load_font_entry idx=%03d winstation msg status_pending`, i)); fwd {
			t.Fatalf("expected :warn:font: line intercepted")
		}
	}

	// 2. Also flood module import and mapping noise that must remain filtered out of buckets.
	for i := 0; i < 50; i++ {
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:find_dll_file searching L"win32u_%02d.dll"`, i))
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:import_dll Loading L"user32_%02d.dll"`, i))
		c.Observe("srv", `0099: get_mapping_info() = 0 { size=00110000, shared_file=0000, name=L"kernel32.dll" }`)
	}

	// 3. Emit exact Bucket B (win32u_init) categories + the 3 allowed font entries
	// (init_freetype, font_init, :err:font:).
	win32uEvents := []string{
		`002c:trace:ntuser:NtUserCreateWindowEx desktop init`,
		`002c:trace:sysparams:update_display_cache refresh`,
		`002c:trace:gdi:gdi_init initializing GDI`,
		`002c:trace:user:user_process_attach started`,
		`002c:trace:driver:load_driver L"wayland"`,
		`002c:trace:waylanddrv:wayland_process_init connected display`,
		`002c:trace:winstation:winstation_init opening WinSta0`,
		`002c:trace:win:create_desktop_window Default desktop setup`,
		`002c:trace:msg:get_server_queue_handle querying queue`,
		`002c:trace:font:init_freetype loaded libfreetype.so handle=0x1`,
		`002c:trace:font:font_init completed system font scan`,
		`002c:err:font:load_system_fonts missing fallback font`,
		`002c:warn:seh:unwind invalid frame at 0x1234`,
		`002c:warn:virtual:map_image STATUS_CONFLICTING_ADDRESSES`,
		`002c:err:seh:dispatch exception 0xc0000005`,
	}
	for _, ev := range win32uEvents {
		c.Observe("cli", ev)
	}

	// 4. Trigger primary queue snapshot.
	if fwd := c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue"); !fwd {
		t.Fatalf("expected :err: trigger line forwarded")
	}
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// Expected counts:
	// - winstation_queue: ntuser(desktop) + winstation + win(desktop) + trace:msg + trigger(queue_handle) = 5
	// - win32u_init: 15 seeded events + 1 trigger (:msg:/:err:) = 16
	// - trigger_thread_history: 15 seeded events + 1 trigger = 16 (zero ordinary :trace:font:/:warn:font:/find_dll_file/import_dll)
	// - font_head: 30, font_tail: 60, font_total: 500 + 3 = 503
	wantHeader := "trigger_tid=002c winstation_queue=5 win32u_init=16 font_head=30 font_tail=60 font_total=503 trigger_thread_history=16"
	if !strings.Contains(joined, wantHeader) {
		t.Fatalf("unexpected snapshot header:\ngot:  %s\nwant substring: %s", emitted[0], wantHeader)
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

	// Verify allowed font milestones/errors ARE present in both win32u_init and trigger_thread_history.
	for _, mustKeep := range []string{
		"002c:trace:font:init_freetype loaded libfreetype.so handle=0x1",
		"002c:trace:font:font_init completed system font scan",
		"002c:err:font:load_system_fonts missing fallback font",
	} {
		if !strings.Contains(joined, "[win32u_init][") || !strings.Contains(joined, mustKeep) {
			t.Fatalf("expected allowed font event %q in snapshot", mustKeep)
		}
	}

	// Verify font_head retains first 30 entries and font_tail retains final 60 entries (including font_init & err:font).
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][01] [cli] 002c:trace:font:add_font_face idx=000") {
		t.Fatalf("font_head missing first font entry")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_head][30] [cli] 002c:warn:font:load_font_entry idx=014") {
		t.Fatalf("font_head missing 30th font entry")
	}
	// Total 503 font lines: 0..499 are alternating trace/warn pairs (idx=000..249), 500=init_freetype, 501=font_init, 502=err:font.
	// Final 60 entries start at global index 443 (503-60=443 -> odd -> warn idx=221) and end at 502 (err:font).
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][01] [cli] 002c:warn:font:load_font_entry idx=221") {
		t.Fatalf("font_tail[01] did not preserve exact 60-entry tail start:\n%s", joined)
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][58] [cli] 002c:trace:font:init_freetype loaded libfreetype.so handle=0x1") {
		t.Fatalf("font_tail[58] missing init_freetype")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][59] [cli] 002c:trace:font:font_init completed system font scan") {
		t.Fatalf("font_tail[59] missing font_init")
	}
	if !strings.Contains(joined, "[BIONIC][QUEUE_TRACE][font_tail][60] [cli] 002c:err:font:load_system_fonts missing fallback font") {
		t.Fatalf("font_tail[60] missing err:font")
	}
}

func TestQueueTraceWin32uInitCap200AndTriggerThreadHistoryCap250(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// Emit 280 real win32u_init events on thread 002c interleaved with 500 ordinary font noise lines,
	// plus 200 lines from another thread 0044 (evicting 002c from global ring_before of 80).
	for i := 0; i < 280; i++ {
		c.Observe("cli", fmt.Sprintf(`002c:trace:font:enum_font_families noise_trace_%03d`, i))
		if i < 220 {
			c.Observe("cli", fmt.Sprintf(`002c:warn:font:enum_font_families noise_warn_%03d`, i))
		}
		c.Observe("cli", fmt.Sprintf(`002c:trace:ntuser:step_%03d ok`, i))
	}
	for i := 0; i < 200; i++ {
		c.Observe("cli", fmt.Sprintf(`0044:trace:win:enumerate_window idx=%03d`, i))
	}

	// Trigger on 002C (uppercase to verify lowercase TID normalization).
	c.Observe("cli", "002C:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// Bucket B win32u_init caps at 200 (step_000..step_199).
	// trigger_thread_history caps at 250 (280 non-font lines + 1 trigger = 281 -> step_031..step_279 + trigger).
	if !strings.Contains(joined, "trigger_tid=002c ") ||
		!strings.Contains(joined, "win32u_init=200 ") ||
		!strings.Contains(joined, "font_head=30 font_tail=60 font_total=500 ") ||
		!strings.Contains(joined, "trigger_thread_history=250 ") {
		t.Fatalf("unexpected caps in header:\n%s", emitted[0])
	}
	if !strings.Contains(joined, `[win32u_init][001] [cli] 002c:trace:ntuser:step_000 ok`) {
		t.Fatalf("win32u_init missing first entry step_000")
	}
	if !strings.Contains(joined, `[win32u_init][200] [cli] 002c:trace:ntuser:step_199 ok`) {
		t.Fatalf("win32u_init missing 200th entry step_199")
	}
	if !strings.Contains(joined, `[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=002c count=250`) {
		t.Fatalf("missing trigger_thread_history header count=250")
	}
	if !strings.Contains(joined, `[trigger_thread_history][001] [cli] 002c:trace:ntuser:step_031 ok`) {
		t.Fatalf("trigger_thread_history did not preserve exact 250-entry tail starting at step_031")
	}
	if !strings.Contains(joined, `[trigger_thread_history][249] [cli] 002c:trace:ntuser:step_279 ok`) {
		t.Fatalf("trigger_thread_history missing step_279 at slot 249")
	}
	if !strings.Contains(joined, `[trigger_thread_history][250] [cli] 002C:err:msg:get_server_queue_handle Cannot get server thread queue`) {
		t.Fatalf("trigger_thread_history missing trigger line at slot 250")
	}

	// Verify atomic dump file and no leftover temporary files.
	dumpPath := filepath.Join(tmpDir, QueueTraceDumpFileName)
	dumpBytes, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("read atomic dump %s: %v", dumpPath, err)
	}
	dumpText := string(dumpBytes)
	if !strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE][win32u_init] count=200") ||
		!strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=002c count=250") {
		t.Fatalf("atomic dump missing expected win32u_init/trigger_thread_history counts")
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("readdir tmpDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != QueueTraceDumpFileName {
		t.Fatalf("unexpected files left in dump dir: %v", entries)
	}
}

func TestQueueTraceDesktopTraceSecondaryTriggerAndAtomicAppend(t *testing.T) {
	t.Run("QueueTraceFirstThenDesktopTraceAfterFlush", func(t *testing.T) {
		tmpDir := t.TempDir()
		var emittedMu sync.Mutex
		var emitted []string
		c := NewQueueTraceCollector(tmpDir, func(line string) {
			emittedMu.Lock()
			emitted = append(emitted, line)
			emittedMu.Unlock()
		})

		// 1. Primary thread 002c triggers QUEUE_TRACE and flushes via 40 after lines.
		c.Observe("cli", "002c:trace:ntuser:init_thread_queue start")
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		for i := 0; i < 40; i++ {
			c.Observe("cli", fmt.Sprintf("002c:warn:seh:after_%02d", i))
		}

		// 2. Explorer thread 004c emits 120 non-font traces interleaved with 150 ordinary font noise lines.
		for i := 0; i < 120; i++ {
			c.Observe("cli", fmt.Sprintf("004c:trace:font:add_font_face noise_%03d", i))
			if i < 30 {
				c.Observe("cli", fmt.Sprintf("004c:warn:font:load_font noise_warn_%03d", i))
			}
			c.Observe("cli", fmt.Sprintf("004c:trace:waylanddrv:desktop_step_%03d", i))
		}

		// 3. First "failed to create desktop window" triggers DESKTOP_TRACE once; second must NOT re-trigger.
		if fwd := c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window"); !fwd {
			t.Fatalf("expected desktop window error forwarded")
		}
		if fwd := c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window"); !fwd {
			t.Fatalf("expected second desktop window error forwarded")
		}

		// 4. After both triggers completed, subsequent high-freq lines remain silently intercepted.
		if fwd := c.Observe("cli", "004c:trace:ntuser:post_both_silence"); fwd {
			t.Fatalf("expected post-both high-freq line intercepted")
		}
		c.FlushOnEOF()

		emittedMu.Lock()
		joined := strings.Join(emitted, "\n")
		emittedMu.Unlock()

		if strings.Count(joined, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot ") != 1 {
			t.Fatalf("expected exactly 1 QUEUE_TRACE BEGIN")
		}
		if strings.Count(joined, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace ") != 1 {
			t.Fatalf("expected exactly 1 DESKTOP_TRACE BEGIN (sync.Once), got:\n%s", joined)
		}
		if !strings.Contains(joined, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=80 ===") {
			t.Fatalf("missing expected DESKTOP_TRACE header with tid=004c count=80")
		}
		// 120 non-font lines (000..119) + 1 trigger = 121 -> last 80 are desktop_step_041..desktop_step_119 + trigger.
		if !strings.Contains(joined, "[BIONIC][DESKTOP_TRACE][001] [cli] 004c:trace:waylanddrv:desktop_step_041") {
			t.Fatalf("DESKTOP_TRACE[001] did not retain exact last-80 start desktop_step_041")
		}
		if !strings.Contains(joined, "[BIONIC][DESKTOP_TRACE][079] [cli] 004c:trace:waylanddrv:desktop_step_119") {
			t.Fatalf("DESKTOP_TRACE[079] missing desktop_step_119")
		}
		if !strings.Contains(joined, "[BIONIC][DESKTOP_TRACE][080] [cli] 004c:err:win:get_desktop_window failed to create desktop window") {
			t.Fatalf("DESKTOP_TRACE[080] missing desktop error trigger line")
		}
		for _, l := range emitted {
			if strings.Contains(l, "[BIONIC][DESKTOP_TRACE][") &&
				(strings.Contains(l, "add_font_face") || strings.Contains(l, "load_font")) {
				t.Fatalf("ordinary font line leaked into DESKTOP_TRACE: %s", l)
			}
		}

		// Verify dump file contains BOTH QUEUE_TRACE and appended DESKTOP_TRACE atomically.
		dumpBytes, err := os.ReadFile(filepath.Join(tmpDir, QueueTraceDumpFileName))
		if err != nil {
			t.Fatalf("read dump file: %v", err)
		}
		dumpText := string(dumpBytes)
		qIdx := strings.Index(dumpText, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot ")
		dIdx := strings.Index(dumpText, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=80 ===")
		if qIdx < 0 || dIdx < 0 || dIdx <= qIdx {
			t.Fatalf("expected DESKTOP_TRACE appended after QUEUE_TRACE in dump file (qIdx=%d dIdx=%d)", qIdx, dIdx)
		}
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatalf("readdir tmpDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != QueueTraceDumpFileName {
			t.Fatalf("unexpected temp files left in dump dir: %v", entries)
		}
	})

	t.Run("DesktopTraceFirstThenQueueTracePreservesBothInDump", func(t *testing.T) {
		tmpDir := t.TempDir()
		var emitted []string
		c := NewQueueTraceCollector(tmpDir, func(line string) {
			emitted = append(emitted, line)
		})

		c.Observe("cli", "004c:trace:win:create_desktop attempt=1")
		c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window")
		c.Observe("cli", "002c:trace:ntuser:init_queue attempt=1")
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		c.FlushOnEOF()

		dumpBytes, err := os.ReadFile(filepath.Join(tmpDir, QueueTraceDumpFileName))
		if err != nil {
			t.Fatalf("read dump file: %v", err)
		}
		dumpText := string(dumpBytes)
		if !strings.Contains(dumpText, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c count=2 ===") {
			t.Fatalf("dump missing earlier DESKTOP_TRACE after QUEUE_TRACE flush")
		}
		if !strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE] === BEGIN snapshot reason=eof trigger_tid=002c ") {
			t.Fatalf("dump missing subsequent QUEUE_TRACE")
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
			c.Observe("cli", fmt.Sprintf("002c:trace:ntuser:step_%d", i))
			c.Observe("cli", fmt.Sprintf("004c:trace:win:desktop_prep_%d", i))
		}
		c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
		c.Observe("cli", "004c:err:win:get_desktop_window failed to create desktop window")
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
	if strings.Count(joined, "=== BEGIN desktop_trace ") != 1 {
		t.Fatalf("expected exactly 1 desktop_trace BEGIN under concurrent dual stream")
	}
	if !strings.Contains(joined, "=== END snapshot ===") || !strings.Contains(joined, "=== END desktop_trace ===") {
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
	if strings.Contains(logs, "[wineboot:err] 0980: get_handle_fd") || strings.Contains(logs, "[wineboot:err] 002c:trace:font:add_font_face") {
		t.Fatalf("high-freq trace/+server line leaked into regular [wineboot:err] stream")
	}
	if !strings.Contains(logs, "[BIONIC][DESKTOP_TRACE] === BEGIN desktop_trace trigger_tid=004c ") {
		t.Fatalf("missing DESKTOP_TRACE emission in stderr")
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

	// Stdout in --json mode must contain ONLY valid NDJSON lines (or be empty), never plain logs.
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
