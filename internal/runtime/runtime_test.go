package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeProbe struct {
	files map[string]bool
	globs map[string][]string
	props map[string]string
}

func (f fakeProbe) PathExists(path string) bool { return f.files[path] }
func (f fakeProbe) Glob(pattern string) ([]string, error) {
	return f.globs[pattern], nil
}
func (f fakeProbe) ReadProperty(name string) string { return f.props[name] }

func TestContractInputEventValidationAndEmitter(t *testing.T) {
	validEvents := []InputEvent{
		{Type: InputEventTouchDown, PointerID: 0, NormX: 0.5, NormY: 0.5},
		{Type: InputEventTouchMove, PointerID: 1, NormX: 0.0, NormY: 1.0},
		{Type: InputEventTouchUp, PointerID: 1, NormX: 1.0, NormY: 0.0},
		{Type: InputEventTouchCancel, PointerID: 0, NormX: 0.25, NormY: 0.75},
		{Type: InputEventPointerMove, PointerID: 0, NormX: 0.3, NormY: 0.4},
		{Type: InputEventKeyDown, KeyCode: 65, KeySym: "A"},
		{Type: InputEventKeyUp, KeySym: "Escape"},
	}
	for _, ev := range validEvents {
		if err := ev.Validate(); err != nil {
			t.Fatalf("expected valid event %+v, got error: %v", ev, err)
		}
	}

	invalidEvents := []InputEvent{
		{Type: "unknown", PointerID: 0, NormX: 0.5, NormY: 0.5},
		{Type: InputEventTouchDown, PointerID: 0, NormX: -0.1, NormY: 0.5},
		{Type: InputEventTouchMove, PointerID: 0, NormX: 0.5, NormY: 1.2},
		{Type: InputEventTouchUp, PointerID: -1, NormX: 0.5, NormY: 0.5},
		{Type: InputEventKeyDown, KeyCode: 0, KeySym: ""},
	}
	for _, ev := range invalidEvents {
		if err := ev.Validate(); err == nil {
			t.Fatalf("expected error for invalid event %+v", ev)
		}
	}

	var stdout, stderr bytes.Buffer
	em := NewNDJSONEmitter(&stdout, &stderr, true)
	em.Logf("diag %s", "line")
	if err := em.EmitResult("probe", map[string]string{"k": "v"}, "human"); err != nil {
		t.Fatalf("EmitResult failed: %v", err)
	}
	if !strings.Contains(stderr.String(), "diag line") {
		t.Fatalf("expected stderr log, got %q", stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 NDJSON line on stdout, got %d: %q", len(lines), stdout.String())
	}
	var decoded NDJSONEvent
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("stdout is not valid JSON: %v", err)
	}
	if !decoded.Success || decoded.Command != "probe" {
		t.Fatalf("unexpected decoded event: %+v", decoded)
	}
}

type mockBackend struct{ id string }

func (m mockBackend) ID() string        { return m.id }
func (m mockBackend) IsAvailable() bool { return true }
func (m mockBackend) Launch(ctx context.Context, cfg SessionConfig) (*LaunchResult, error) {
	return &LaunchResult{SessionID: cfg.SessionID}, nil
}

type mockGpuProvider struct{ id string }

func (m mockGpuProvider) ID() string                                { return m.id }
func (m mockGpuProvider) Probe(opts GpuProbeOptions) GpuProbeResult { return GpuProbeResult{} }

type mockDisplayBridge struct{ id, sock string }

func (m mockDisplayBridge) ID() string         { return m.id }
func (m mockDisplayBridge) SocketPath() string { return m.sock }
func (m mockDisplayBridge) Close() error       { return nil }

type mockInputSink struct {
	id     string
	mu     sync.Mutex
	events []InputEvent
}

func (m *mockInputSink) ID() string { return m.id }
func (m *mockInputSink) HandleInput(_ context.Context, ev InputEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	return nil
}

func TestRegistryConcurrentRegisterAndUnregister(t *testing.T) {
	reg := NewRegistry()
	if err := reg.RegisterBackend(mockBackend{id: "b1"}); err != nil {
		t.Fatalf("RegisterBackend failed: %v", err)
	}
	if err := reg.RegisterBackend(mockBackend{id: "b1"}); err == nil {
		t.Fatal("expected duplicate RegisterBackend error")
	}
	if err := reg.RegisterGpuProvider(mockGpuProvider{id: "g1"}); err != nil {
		t.Fatalf("RegisterGpuProvider failed: %v", err)
	}
	if err := reg.RegisterDisplayBridge(mockDisplayBridge{id: "d1", sock: "/tmp/d1.sock"}); err != nil {
		t.Fatalf("RegisterDisplayBridge failed: %v", err)
	}
	if err := reg.RegisterInputSink(&mockInputSink{id: "i1"}); err != nil {
		t.Fatalf("RegisterInputSink failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = reg.ListBackends()
			_ = reg.ListGpuProviders()
			_ = reg.ListDisplayBridges()
			_ = reg.ListInputSinks()
		}()
	}
	wg.Wait()

	if !reg.UnregisterBackend("b1") || !reg.UnregisterGpuProvider("g1") ||
		!reg.UnregisterDisplayBridge("d1") || !reg.UnregisterInputSink("i1") {
		t.Fatal("expected all unregistrations to return true")
	}
}

func TestGpuProbeThreeTierSelection(t *testing.T) {
	runtimeDir := "/data/local/bionic_wine"
	opts := DefaultGpuProbeOptions(runtimeDir)
	turnipICD := opts.TurnipICDCandidates[0]
	lavapipeICD := opts.LavapipeICDCandidates[0]

	// 1. Adreno KGSL -> bionic-turnip
	adreno := ProbeGPU(fakeProbe{
		files: map[string]bool{
			opts.KGSLDeviceCandidates[0]: true,
			turnipICD:                    true,
		},
	}, opts)
	if adreno.DriverKind != GpuDriverBionicTurnip || !adreno.HasKGSL || adreno.ICDPath != turnipICD {
		t.Fatalf("expected bionic-turnip, got %+v", adreno)
	}

	// 2. Mali (no KGSL, Android system Vulkan present) -> android-system-vulkan (prefers /system/lib64/libvulkan.so)
	mali := ProbeGPU(fakeProbe{
		files: map[string]bool{
			opts.SystemVulkanCandidates[0]: true,
		},
		globs: map[string][]string{
			opts.VendorVulkanCandidates[0]: {"/vendor/lib64/hw/vulkan.mali.so"},
		},
		props: map[string]string{"AICL_GPU_VENDOR": "Mali-G710"},
	}, opts)
	if mali.DriverKind != GpuDriverAndroidSystemVulkan || mali.HasKGSL || mali.SystemVulkanLib != opts.SystemVulkanCandidates[0] || mali.VendorVulkanLib != "/vendor/lib64/hw/vulkan.mali.so" {
		t.Fatalf("expected android-system-vulkan with /system/lib64/libvulkan.so and vendor diag, got %+v", mali)
	}

	// 3. No hardware driver -> lavapipe fallback
	sw := ProbeGPU(fakeProbe{
		files: map[string]bool{
			lavapipeICD: true,
		},
	}, opts)
	if sw.DriverKind != GpuDriverLavapipe || sw.ICDPath != lavapipeICD {
		t.Fatalf("expected lavapipe, got %+v", sw)
	}
}

func TestBuildBionicEnvStripsLegacyAndInjectsDAC(t *testing.T) {
	tmp := t.TempDir()
	wineDir := filepath.Join(tmp, "bionic_wine")
	prefixDir := filepath.Join(tmp, "wineprefix")
	gameDir := filepath.Join(tmp, "game")

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:         "sess-42",
			DisplaySocketPath: filepath.Join(tmp, "dac.sock"),
			InputSocketPath:   filepath.Join(tmp, "input.sock"),
			Fullscreen:        true,
			WineRuntimeDir:    wineDir,
			WinePrefixDir:     prefixDir,
			GameRootDir:       gameDir,
		},
		GPU: GpuProbeResult{
			DriverKind: GpuDriverBionicTurnip,
			ICDPath:    filepath.Join(wineDir, "vulkan", "icd.d", "freedreno_icd.aarch64.json"),
		},
		BaseEnv: map[string]string{
			"PROOT_TMP_DIR":   "/tmp/old-proot",
			"PROOT_LOADER":    "/old/libproot_loader.so",
			"LD_PRELOAD":      "/old/libnoexec_hack.so",
			"GLIBC_TUNABLES":  "glibc.malloc.check=1",
			"PATH":            "/usr/lib/proot:/data/mini-libs/bin:/system/bin",
			"LD_LIBRARY_PATH": "/usr/lib/mini-libs:/usr/lib/glibc:/vendor/lib64",
		},
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}
	for _, forbidden := range []string{"PROOT_TMP_DIR", "PROOT_LOADER", "LD_PRELOAD", "GLIBC_TUNABLES"} {
		if _, ok := built.EnvMap[forbidden]; ok {
			t.Fatalf("expected %s to be stripped", forbidden)
		}
	}
	if strings.Contains(built.EnvMap["PATH"], "proot") || strings.Contains(built.EnvMap["PATH"], "mini-libs") {
		t.Fatalf("PATH still contains legacy segments: %s", built.EnvMap["PATH"])
	}
	if strings.Contains(built.EnvMap["LD_LIBRARY_PATH"], "mini-libs") || strings.Contains(built.EnvMap["LD_LIBRARY_PATH"], "glibc") {
		t.Fatalf("LD_LIBRARY_PATH still contains legacy segments: %s", built.EnvMap["LD_LIBRARY_PATH"])
	}
	if built.EnvMap[EnvDACSessionID] != "sess-42" ||
		built.EnvMap[EnvDACFullscreen] != "1" ||
		built.EnvMap[EnvDACSocket] == "" ||
		built.EnvMap[EnvDACInputSocket] == "" {
		t.Fatalf("missing DAC env vars: %+v", built.EnvMap)
	}

	// Prefix overlapping game dir must fail
	if _, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			WineRuntimeDir: wineDir,
			WinePrefixDir:  filepath.Join(gameDir, "nested-prefix"),
			GameRootDir:    gameDir,
		},
	}); err == nil {
		t.Fatal("expected error when winePrefixDir is nested inside gameRootDir")
	}
}

func TestDACDisplayAndInputIPCWithSCMRights(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "dacipc")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	displaySock := filepath.Join(sockDir, "d.sock")
	inputSock := filepath.Join(sockDir, "i.sock")

	var gotFDs int
	var gotFDContent string
	dispSrv, err := StartDACDisplayServer(ctx, "disp-1", displaySock, func(_ context.Context, msg DisplayControlMessage, fds []int) (*DisplayControlMessage, error) {
		gotFDs = len(fds)
		if len(fds) > 0 {
			f := os.NewFile(uintptr(fds[0]), "rx-fd")
			data, readErr := io.ReadAll(f)
			_ = f.Close()
			if readErr != nil {
				return nil, readErr
			}
			gotFDContent = string(data)
		}
		return &DisplayControlMessage{
			Type:      DisplayMsgAck,
			SessionID: msg.SessionID,
			HasFD:     len(fds) > 0,
		}, nil
	}, func(e error) {
		t.Errorf("display server error: %v", e)
	})
	if err != nil {
		t.Fatalf("StartDACDisplayServer failed: %v", err)
	}
	defer func() { _ = dispSrv.Close() }()

	// Create a pipe and pass its read end over SCM_RIGHTS
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	_, _ = pw.WriteString("ahb-fd-payload")
	_ = pw.Close()

	resp, err := SendDisplayMessageWithFDs(displaySock, DisplayControlMessage{
		Type:      DisplayMsgFramePresent,
		SessionID: "sess-fd",
		Width:     1280,
		Height:    720,
	}, []int{int(pr.Fd())})
	_ = pr.Close()
	if err != nil {
		t.Fatalf("SendDisplayMessageWithFDs failed: %v", err)
	}
	if !resp.HasFD || gotFDs != 1 || gotFDContent != "ahb-fd-payload" {
		t.Fatalf("unexpected SCM_RIGHTS result: resp=%+v gotFDs=%d content=%q", resp, gotFDs, gotFDContent)
	}

	// Test Input IPC forwarding
	reg := NewRegistry()
	sink := &mockInputSink{id: "sink-1"}
	if err := reg.RegisterInputSink(sink); err != nil {
		t.Fatalf("RegisterInputSink failed: %v", err)
	}
	inSrv, err := StartDACInputServer(ctx, inputSock, reg, func(e error) {
		t.Errorf("input server error: %v", e)
	})
	if err != nil {
		t.Fatalf("StartDACInputServer failed: %v", err)
	}
	defer func() { _ = inSrv.Close() }()

	if err := SendInputEvent(inputSock, InputEvent{
		Type:      InputEventTouchDown,
		SessionID: "sess-fd",
		PointerID: 0,
		NormX:     0.42,
		NormY:     0.84,
		Pressure:  1.0,
	}); err != nil {
		t.Fatalf("SendInputEvent failed: %v", err)
	}
	if err := SendInputEvent(inputSock, InputEvent{
		Type:      InputEventTouchMove,
		PointerID: 0,
		NormX:     1.5, // out of range
		NormY:     0.5,
	}); err == nil {
		t.Fatal("expected out-of-range InputEvent to be rejected")
	}

	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.events) != 1 || sink.events[0].NormX != 0.42 {
		t.Fatalf("expected 1 forwarded event, got %+v", sink.events)
	}
}

type fakeManagedProc struct {
	pid    int
	waitCh chan error
	killed bool
	mu     sync.Mutex
}

func (p *fakeManagedProc) PID() int { return p.pid }
func (p *fakeManagedProc) Wait() error {
	return <-p.waitCh
}
func (p *fakeManagedProc) Signal(sig os.Signal) error {
	if sig == syscall.SIGTERM {
		p.mu.Lock()
		if !p.killed {
			p.killed = true
			close(p.waitCh)
		}
		p.mu.Unlock()
	}
	return nil
}
func (p *fakeManagedProc) Kill() error {
	p.mu.Lock()
	if !p.killed {
		p.killed = true
		close(p.waitCh)
	}
	p.mu.Unlock()
	return nil
}

type fakeCommandRunner struct {
	mu       sync.Mutex
	commands []CommandSpec
}

func (r *fakeCommandRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	r.mu.Lock()
	r.commands = append(r.commands, spec)
	r.mu.Unlock()

	proc := &fakeManagedProc{pid: 4242, waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	switch {
	case base == "wineserver":
		// Stays alive until terminated
		if spec.Stdout != nil {
			_, _ = io.WriteString(spec.Stdout, "wineserver ready\n")
		}
	case len(spec.Args) > 0 && spec.Args[0] == "wineboot":
		// Simulate wineboot creating .update-timestamp and system.reg
		go func() {
			_ = os.WriteFile(filepath.Join(spec.Dir, ".update-timestamp"), []byte("12345\n"), 0o644)
			_ = os.WriteFile(filepath.Join(spec.Dir, "system.reg"), []byte("WINE REGISTRY Version 2\n"), 0o644)
			if spec.Stderr != nil {
				_, _ = io.WriteString(spec.Stderr, "wineboot converged\n")
			}
			proc.waitCh <- nil
		}()
	default:
		// Game process emits stdout & stderr concurrently
		go func() {
			if spec.Stdout != nil {
				_, _ = io.WriteString(spec.Stdout, "game stdout line\n")
			}
			if spec.Stderr != nil {
				_, _ = io.WriteString(spec.Stderr, "game stderr line\n")
			}
			proc.waitCh <- nil
		}()
	}
	return proc, nil
}

func TestSupervisorLaunchConvergenceAndIdempotentDXVK(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "supsock")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	dxvkDir := filepath.Join(root, "dxvk")
	for _, d := range []string{filepath.Join(wineDir, "bin"), gameDir, dxvkDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dxvkDir, "d3d11.dll"), []byte("DXVK_D3D11"), 0o644); err != nil {
		t.Fatalf("write d3d11.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dxvkDir, "dxgi.dll"), []byte("DXVK_DXGI"), 0o644); err != nil {
		t.Fatalf("write dxgi.dll: %v", err)
	}

	var stdout, stderr bytes.Buffer
	emitter := NewNDJSONEmitter(&stdout, &stderr, true)
	runner := &fakeCommandRunner{}
	sup := NewSupervisor(runner, fakeProbe{
		files: map[string]bool{filepath.Join(string(filepath.Separator)+"dev", "kgsl-3d0"): true},
	}, NewRegistry(), emitter)
	sup.GracePeriod = 200 * time.Millisecond

	cfg := SessionConfig{
		SessionID:         "sup-1",
		DisplaySocketPath: filepath.Join(sockDir, "d.sock"),
		InputSocketPath:   filepath.Join(sockDir, "i.sock"),
		Fullscreen:        true,
		WineRuntimeDir:    wineDir,
		WinePrefixDir:     prefixDir,
		GameRootDir:       gameDir,
		ExecutablePath:    filepath.Join(gameDir, "AliceInCradle.exe"),
		DXVKDir:           dxvkDir,
	}

	res, err := sup.Launch(context.Background(), cfg, map[string]string{})
	if err != nil {
		t.Fatalf("Supervisor.Launch failed: %v", err)
	}
	if !res.PrefixInitialized || res.DXVK.CopiedCount != 2 || res.ExitCode != 0 {
		t.Fatalf("unexpected LaunchResult: %+v", res)
	}
	if !HasConvergedPrefix(prefixDir) {
		t.Fatal("expected prefix to have .update-timestamp and system.reg")
	}
	if !strings.Contains(stderr.String(), "game stdout line") || !strings.Contains(stderr.String(), "game stderr line") {
		t.Fatalf("expected dual-stream logs in stderr, got: %s", stderr.String())
	}

	// Second run: prefix already converged and DXVK DLLs skipped idempotently
	res2, err := sup.Launch(context.Background(), cfg, map[string]string{})
	if err != nil {
		t.Fatalf("second Launch failed: %v", err)
	}
	if res2.PrefixInitialized {
		t.Fatal("expected PrefixInitialized=false on already-converged prefix")
	}
	if res2.DXVK.CopiedCount != 0 || res2.DXVK.SkippedCount != 2 {
		t.Fatalf("expected idempotent DXVK skip, got %+v", res2.DXVK)
	}

	// Context cancellation gracefully terminates running game process
	cancelRunner := &blockingGameRunner{}
	supCancel := NewSupervisor(cancelRunner, fakeProbe{}, NewRegistry(), emitter)
	supCancel.GracePeriod = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, cancelErr := supCancel.Launch(ctx, cfg, map[string]string{})
	if !errors.Is(cancelErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", cancelErr)
	}
}

type blockingGameRunner struct{}

func (b *blockingGameRunner) Start(_ context.Context, spec CommandSpec) (ManagedProcess, error) {
	proc := &fakeManagedProc{pid: 9999, waitCh: make(chan error, 1)}
	return proc, nil
}
