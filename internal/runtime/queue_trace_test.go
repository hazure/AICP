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

func TestAppendWinebootDebugChannelsUsesModuleWinMsgAndOverridesExtraEnv(t *testing.T) {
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
	want := "fixme-all,+module,+winstation,+win,+msg,warn+font,warn+seh,warn+virtual"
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
		{"002c:trace:module:process_attach (L\"win32u.dll\",0x0)", true},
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

func TestQueueTraceFiltersFindDllFileAndImportDllAndCapturesDllMainErrors(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// Flood 200 noisy find_dll_file and import_dll lines (including ones mentioning desktop/winstation/status_)
	// plus 120 noisy get_mapping_info/create_mapping success lines.
	// None of these should enter Bucket A (winstation_queue), Bucket B (dllmain_errors),
	// or per-thread trigger_thread_history.
	for i := 0; i < 200; i++ {
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:find_dll_file searching L"desktop_helper_%03d.dll" status_pending`, i))
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:import_dll Loading library winstation_%03d.dll`, i))
	}
	for i := 0; i < 120; i++ {
		c.Observe("srv", fmt.Sprintf(`002c: create_mapping( access=000f000d, flags=01000000 ) idx=%d`, i))
		c.Observe("srv", fmt.Sprintf(`002c: create_mapping() = 0 { handle=%04x }`, i+1))
		c.Observe("srv", fmt.Sprintf(`002c: get_mapping_info( handle=%04x, access=00000004 )`, i+1))
		c.Observe("srv", `002c: get_mapping_info() = 0 { size=00110000, shared_file=0000, name=L"kernel32.dll" }`)
	}

	// Real Bucket B (dllmain_errors) entries covering every key event category MUST be captured cleanly.
	dllMainEvents := []string{
		`002c:trace:module:process_attach (L"win32u.dll",0x0) - START`,
		`002c:trace:module:call_dll_entry_point Calling PE dll 0x100000 (win32u.dll) reason=1`,
		`002c:trace:module:dll_init win32u.dll returned 1`,
		`002c:trace:winstation:winstation_init opening WinSta0`,
		`002c:trace:win:create_desktop_window Default desktop setup`,
		`002c:warn:font:load_font fallback missing glyph`,
		`002c:warn:seh:unwind invalid frame at 0x1234`,
		`002c:warn:virtual:map_image STATUS_CONFLICTING_ADDRESSES`,
		`002c:err:msg:get_msg_queue_handle returned INVALID_HANDLE`,
		`002c:err:seh:dispatch exception 0xc0000005`,
	}
	for _, ev := range dllMainEvents {
		c.Observe("cli", ev)
	}

	c.Observe("cli", "002c:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// Verify header reports exact dllmain_errors=10 (all 10 real events, zero find_dll_file/import_dll/mapping noise).
	if !strings.Contains(joined, "trigger_tid=002c ") || !strings.Contains(joined, "dllmain_errors=10 ") {
		t.Fatalf("unexpected dllmain_errors count or trigger_tid; header:\n%s", emitted[0])
	}
	for _, l := range emitted {
		if strings.Contains(l, "[winstation_queue][") &&
			(strings.Contains(l, "shared_file=") || strings.Contains(l, "get_mapping_info") ||
				strings.Contains(l, "find_dll_file") || strings.Contains(l, "import_dll")) {
			t.Fatalf("Bucket A leaked noisy line: %s", l)
		}
		if strings.Contains(l, "[dllmain_errors][") &&
			(strings.Contains(l, "find_dll_file") || strings.Contains(l, "import_dll") || strings.Contains(l, ") = 0")) {
			t.Fatalf("Bucket B leaked noisy line: %s", l)
		}
		if strings.Contains(l, "[trigger_thread_history][") &&
			(strings.Contains(l, "find_dll_file") || strings.Contains(l, "import_dll")) {
			t.Fatalf("trigger_thread_history leaked find_dll_file/import_dll noise: %s", l)
		}
	}
	if !strings.Contains(joined, `[dllmain_errors][001] [cli] 002c:trace:module:process_attach (L"win32u.dll",0x0) - START`) {
		t.Fatalf("Bucket B missing process_attach entry:\n%s", joined)
	}
	if !strings.Contains(joined, `[dllmain_errors][010] [cli] 002c:err:seh:dispatch exception 0xc0000005`) {
		t.Fatalf("Bucket B missing exception entry:\n%s", joined)
	}
}

func TestQueueTraceDllMainBucketCap150AndTriggerThreadHistoryCap200(t *testing.T) {
	tmpDir := t.TempDir()
	var emitted []string
	c := NewQueueTraceCollector(tmpDir, func(line string) {
		emitted = append(emitted, line)
	})

	// Emit 220 real DllMain events on thread 002c interleaved with 220 find_dll_file/import_dll noise lines
	// plus 250 lines from another thread 0044 (evicting 002c from global ring_before of 80).
	for i := 0; i < 220; i++ {
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:find_dll_file L"noise_%03d.dll"`, i))
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:import_dll L"noise_%03d.dll"`, i))
		c.Observe("cli", fmt.Sprintf(`002c:trace:module:process_attach (L"mod_%03d.dll",0x0) - END retval=1`, i))
	}
	for i := 0; i < 250; i++ {
		c.Observe("cli", fmt.Sprintf(`0044:trace:win:enumerate_window idx=%03d`, i))
	}

	// Trigger on 002C (uppercase to verify lowercase TID normalization).
	c.Observe("cli", "002C:err:msg:get_server_queue_handle Cannot get server thread queue")
	c.FlushOnEOF()

	joined := strings.Join(emitted, "\n")
	// Bucket B dllmain_errors caps at 150 (first 150 matching events, 000..149).
	if !strings.Contains(joined, "trigger_tid=002c ") ||
		!strings.Contains(joined, "dllmain_errors=150 ") ||
		!strings.Contains(joined, "trigger_thread_history=200 ") {
		t.Fatalf("expected dllmain_errors=150 and trigger_thread_history=200; header:\n%s", emitted[0])
	}
	// Bucket B should retain mod_000..mod_149.
	if !strings.Contains(joined, `[dllmain_errors][001] [cli] 002c:trace:module:process_attach (L"mod_000.dll",0x0) - END retval=1`) {
		t.Fatalf("dllmain_errors missing first entry mod_000")
	}
	if !strings.Contains(joined, `[dllmain_errors][150] [cli] 002c:trace:module:process_attach (L"mod_149.dll",0x0) - END retval=1`) {
		t.Fatalf("dllmain_errors missing 150th entry mod_149")
	}
	// trigger_thread_history (ring cap 200) received 220 non-noise lines + 1 trigger = 221 lines,
	// so it must retain the latest 200: mod_021..mod_219 (199 lines) + trigger line (entry #200),
	// with zero find_dll_file or import_dll pollution.
	if !strings.Contains(joined, `[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=002c count=200`) {
		t.Fatalf("missing trigger_thread_history header count=200")
	}
	if !strings.Contains(joined, `[trigger_thread_history][001] [cli] 002c:trace:module:process_attach (L"mod_021.dll",0x0) - END retval=1`) {
		t.Fatalf("trigger_thread_history ring did not preserve exact 200-entry tail starting at mod_021")
	}
	if !strings.Contains(joined, `[trigger_thread_history][199] [cli] 002c:trace:module:process_attach (L"mod_219.dll",0x0) - END retval=1`) {
		t.Fatalf("trigger_thread_history missing mod_219 at slot 199")
	}
	if !strings.Contains(joined, `[trigger_thread_history][200] [cli] 002C:err:msg:get_server_queue_handle Cannot get server thread queue`) {
		t.Fatalf("trigger_thread_history missing trigger line at slot 200")
	}
	for _, l := range emitted {
		if strings.Contains(l, "[trigger_thread_history][") &&
			(strings.Contains(l, "find_dll_file") || strings.Contains(l, "import_dll")) {
			t.Fatalf("trigger_thread_history leaked module import noise: %s", l)
		}
	}

	// Verify atomic dump file also includes 200-entry trigger_thread_history and 150-entry dllmain_errors.
	dumpPath := filepath.Join(tmpDir, QueueTraceDumpFileName)
	dumpBytes, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("read atomic dump %s: %v", dumpPath, err)
	}
	dumpText := string(dumpBytes)
	if !strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE][dllmain_errors] count=150") ||
		!strings.Contains(dumpText, "[BIONIC][QUEUE_TRACE][trigger_thread_history] tid=002c count=200") {
		t.Fatalf("atomic dump missing expected dllmain_errors/trigger_thread_history counts")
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

	// 1. Seed 5 Bucket A (winstation_queue) and 5 Bucket B (dllmain_errors) lines.
	for i := 0; i < 5; i++ {
		if fwd := c.Observe("srv", fmt.Sprintf("002c: get_msg_queue_handle() idx=%d", i)); fwd {
			t.Fatalf("expected +server line intercepted")
		}
		if fwd := c.Observe("cli", fmt.Sprintf(`002c:trace:module:call_dll_entry_point mod_%d.dll`, i)); fwd {
			t.Fatalf("expected :trace:module: line intercepted")
		}
	}

	// 2. Flood 300 font trace lines — must NOT starve Bucket A or Bucket B.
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

	// Bucket A: 5 get_msg_queue_handle + 1 INVALID_HANDLE + 1 trigger (queue_handle) = 7.
	// Bucket B: 5 call_dll_entry_point + 1 INVALID_HANDLE + 1 warn:seh = 7.
	// trigger_thread_history: 313 lines pushed for 002c -> capped cleanly at 200.
	if !strings.Contains(joined, "trigger_tid=002c winstation_queue=7 dllmain_errors=7 font_head=25 font_tail=25 font_total=300 trigger_thread_history=200 ring_before=80 after=40") {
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
			c.Observe("cli", fmt.Sprintf("002c:trace:module:process_attach mod_%d.dll", i))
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
	lines = append(lines, "002c:trace:module:find_dll_file L\"kernel32.dll\"")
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
	if strings.Contains(logs, "[wineboot:err] 0980: get_handle_fd") || strings.Contains(logs, "[wineboot:err] 002c:trace:module:find_dll_file") {
		t.Fatalf("high-freq trace/+server line leaked into regular [wineboot:err] stream")
	}
	if !strings.Contains(logs, `[BIONIC][LOG_SUPPRESS] tag=wineboot:err limit=20 suppressed_total=23 breakdown=["Cannot get server thread queue"=15, "failed to create desktop window"=5, "wayland_process_init"=2, "_r_debug not found in ld.so"=1]`) {
		t.Fatalf("missing or unexpected suppression summary in logs:\n%s", logs)
	}
}
