package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/runtime"
)

type stubProbe struct {
	files map[string]bool
}

func (s stubProbe) PathExists(path string) bool     { return s.files[path] }
func (s stubProbe) Glob(_ string) ([]string, error) { return nil, nil }
func (s stubProbe) ReadProperty(_ string) string    { return "" }

type stubProc struct {
	waitCh chan error
}

func (p *stubProc) PID() int                 { return 1001 }
func (p *stubProc) Wait() error              { return <-p.waitCh }
func (p *stubProc) Signal(_ os.Signal) error { close(p.waitCh); return nil }
func (p *stubProc) Kill() error              { close(p.waitCh); return nil }

type stubRunner struct{}

func (stubRunner) Start(_ context.Context, spec runtime.CommandSpec) (runtime.ManagedProcess, error) {
	p := &stubProc{waitCh: make(chan error, 1)}
	base := filepath.Base(spec.Path)
	if base != "wineserver" {
		if len(spec.Args) > 0 && spec.Args[0] == "wineboot" {
			_ = os.WriteFile(filepath.Join(spec.Dir, ".update-timestamp"), []byte("1\n"), 0o644)
			_ = os.WriteFile(filepath.Join(spec.Dir, "system.reg"), []byte("REG\n"), 0o644)
		}
		p.waitCh <- nil
	}
	return p, nil
}

func TestAICRProbeInitLaunchStopNDJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"probe", "--json", "--runtime-dir", "/tmp/rt"}, &stdout, &stderr, nil, Dependencies{
		Probe: stubProbe{files: map[string]bool{filepath.Join(string(filepath.Separator)+"dev", "kgsl-3d0"): true}},
	})
	if code != 0 {
		t.Fatalf("probe exited %d, stderr=%s", code, stderr.String())
	}
	var probeEv runtime.NDJSONEvent
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &probeEv); err != nil {
		t.Fatalf("probe stdout not valid NDJSON: %v (%q)", err, stdout.String())
	}
	if !probeEv.Success || probeEv.Command != "probe" {
		t.Fatalf("unexpected probe event: %+v", probeEv)
	}

	root := t.TempDir()
	wineDir := filepath.Join(root, "wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	_ = os.MkdirAll(filepath.Join(wineDir, "bin"), 0o755)
	_ = os.MkdirAll(gameDir, 0o755)
	exe := filepath.Join(gameDir, "stub.exe")
	_ = os.WriteFile(exe, []byte("MZ"), 0o644)

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{
		"init", "--json", "--runtime-dir", wineDir, "--prefix", prefixDir,
	}, &stdout, &stderr, nil, Dependencies{
		Probe:  stubProbe{},
		Runner: stubRunner{},
	})
	if code != 0 {
		t.Fatalf("init exited %d, stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var initEv runtime.NDJSONEvent
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &initEv); err != nil {
		t.Fatalf("init stdout not valid NDJSON: %v", err)
	}
	if !initEv.Success || initEv.Command != "init" {
		t.Fatalf("unexpected init event: %+v", initEv)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{
		"launch", "--json", "--session-id", "cli-1", "--runtime-dir", wineDir, "--prefix", prefixDir, "--game-dir", gameDir, "--exe", exe,
	}, &stdout, &stderr, nil, Dependencies{
		Probe:  stubProbe{},
		Runner: stubRunner{},
	})
	if code != 0 {
		t.Fatalf("launch exited %d, stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 pure NDJSON line on stdout, got %d: %q", len(lines), stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"stop", "--json", "--pid-file", filepath.Join(root, "aicr.pid")}, &stdout, &stderr, nil, Dependencies{
		StopFn: func(pidFile string) (int, error) { return 4321, nil },
	})
	if code != 0 {
		t.Fatalf("stop exited %d, stderr=%s", code, stderr.String())
	}
	var stopEv runtime.NDJSONEvent
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &stopEv); err != nil {
		t.Fatalf("stop stdout not valid NDJSON: %v", err)
	}
	if !stopEv.Success || stopEv.Command != "stop" {
		t.Fatalf("unexpected stop event: %+v", stopEv)
	}
}

func TestAICRConfigFileLoadFlagOverrideAndErrors(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	_ = os.MkdirAll(filepath.Join(wineDir, "bin"), 0o755)
	_ = os.MkdirAll(gameDir, 0o755)
	exe := filepath.Join(gameDir, "stub.exe")
	_ = os.WriteFile(exe, []byte("MZ"), 0o644)

	cfgPID := filepath.Join(root, "from-config.pid")
	overridePID := filepath.Join(root, "override.pid")
	cfgFile := filepath.Join(root, "session.json")
	cfgBytes, err := json.Marshal(runtime.SessionConfig{
		SessionID:      "cfg-session",
		DisplayBackend: runtime.DisplayBackendAHBDAC,
		DACLayerDir:    filepath.Join(root, "dac_layer"),
		Fullscreen:     true,
		WineRuntimeDir: wineDir,
		WinePrefixDir:  prefixDir,
		GameRootDir:    gameDir,
		ExecutablePath: exe,
		PIDFilePath:    cfgPID,
	})
	if err != nil {
		t.Fatalf("marshal config failed: %v", err)
	}
	if err := os.WriteFile(cfgFile, cfgBytes, 0o644); err != nil {
		t.Fatalf("write config failed: %v", err)
	}

	// 1. init with --config
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"init", "--json", "--config", cfgFile}, &stdout, &stderr, nil, Dependencies{
		Probe:  stubProbe{},
		Runner: stubRunner{},
	})
	if code != 0 {
		t.Fatalf("init --config exited %d, stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 2. launch with --config + --session-id override
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"launch", "--json", "--config", cfgFile, "--session-id", "cli-override"}, &stdout, &stderr, nil, Dependencies{
		Probe:  stubProbe{},
		Runner: stubRunner{},
	})
	if code != 0 {
		t.Fatalf("launch --config exited %d, stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var launchEv runtime.NDJSONEvent
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &launchEv); err != nil {
		t.Fatalf("decode launch stdout failed: %v", err)
	}
	dataMap, ok := launchEv.Data.(map[string]any)
	if !ok || dataMap["sessionId"] != "cli-override" {
		t.Fatalf("expected cli-override sessionId, got %+v", launchEv.Data)
	}

	// 3. stop with --config and explicit --pid-file override
	stdout.Reset()
	stderr.Reset()
	var stoppedPath string
	code = Run(context.Background(), []string{"stop", "--json", "--config", cfgFile}, &stdout, &stderr, nil, Dependencies{
		StopFn: func(p string) (int, error) { stoppedPath = p; return 111, nil },
	})
	if code != 0 || stoppedPath != cfgPID {
		t.Fatalf("stop --config failed: code=%d stoppedPath=%q", code, stoppedPath)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"stop", "--json", "--config", cfgFile, "--pid-file", overridePID}, &stdout, &stderr, nil, Dependencies{
		StopFn: func(p string) (int, error) { stoppedPath = p; return 222, nil },
	})
	if code != 0 || stoppedPath != overridePID {
		t.Fatalf("stop --config override failed: code=%d stoppedPath=%q", code, stoppedPath)
	}

	// 4. Missing config file -> non-zero + CONFIG_LOAD_FAILED
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"launch", "--json", "--config", filepath.Join(root, "missing.json")}, &stdout, &stderr, nil, Dependencies{})
	if code == 0 || !strings.Contains(stdout.String(), "CONFIG_LOAD_FAILED") {
		t.Fatalf("expected missing config failure, got code=%d stdout=%s", code, stdout.String())
	}

	// 5. Malformed JSON config file -> non-zero + CONFIG_LOAD_FAILED
	badFile := filepath.Join(root, "bad.json")
	if err := os.WriteFile(badFile, []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write bad config failed: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{"init", "--json", "--config", badFile}, &stdout, &stderr, nil, Dependencies{})
	if code == 0 || !strings.Contains(stdout.String(), "CONFIG_LOAD_FAILED") {
		t.Fatalf("expected invalid json config failure, got code=%d stdout=%s", code, stdout.String())
	}
}

func TestAICRHelpJsonFalseAndPrefixedFlagParsing(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(context.Background(), []string{"--help"}, &stdout, &stderr, nil, Dependencies{}); code != 0 {
		t.Fatalf("expected --help exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"-h"}, &stdout, &stderr, nil, Dependencies{}); code != 0 {
		t.Fatalf("expected -h exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	// --json=false must emit human output, not JSON
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"--json=false", "probe"}, &stdout, &stderr, nil, Dependencies{Probe: stubProbe{}}); code != 0 {
		t.Fatalf("probe --json=false failed: code=%d stderr=%s", code, stderr.String())
	}
	if strings.HasPrefix(strings.TrimSpace(stdout.String()), "{") {
		t.Fatalf("expected human output for --json=false, got JSON: %s", stdout.String())
	}

	// Prefixed flag with value before subcommand must not treat value as subcommand
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"--vendor", "Mali", "probe", "--json"}, &stdout, &stderr, nil, Dependencies{Probe: stubProbe{}}); code != 0 {
		t.Fatalf("prefixed --vendor Mali probe failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestAICRVerifyComponentsAndLaunchMismatchPureNDJSON(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "wine")
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	box64Dir := filepath.Join(root, "box64")
	exePath := filepath.Join(gameDir, "stub.exe")
	for _, d := range []string{filepath.Join(wineDir, "bin"), prefixDir, gameDir, box64Dir} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(exePath, []byte("MZ"), 0o644)
	_ = os.WriteFile(filepath.Join(box64Dir, "wowbox64.dll"), []byte("tampered"), 0o644)

	manifestPath := filepath.Join(root, "manifest.json")
	_ = os.WriteFile(manifestPath, []byte(`{"dependencies":[{"id":"box64","version":"hangover-11.16","expectedFileHashes":{"wowbox64.dll":"0000000000000000000000000000000000000000000000000000000000000000"}}]}`), 0o644)

	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{
		"verify-components", "--json", "--box64-dir", box64Dir, "--component-manifest", manifestPath,
	}, &stdout, &stderr, nil, Dependencies{})
	if code != 1 {
		t.Fatalf("expected verify-components mismatch exit code 1, got %d stdout=%s", code, stdout.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected single-line NDJSON on stdout, got %d lines: %q", len(lines), stdout.String())
	}
	var ev runtime.NDJSONEvent
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatalf("invalid NDJSON on stdout: %v (%s)", err, lines[0])
	}
	if ev.Success || ev.Error == nil || ev.Error.Code != "COMPONENT_HASH_MISMATCH" || ev.Error.Details != "uninstall_and_reinstall_required" {
		t.Fatalf("unexpected verify error payload: %+v", ev)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(context.Background(), []string{
		"launch", "--json", "--runtime-dir", wineDir, "--prefix", prefixDir, "--game-dir", gameDir, "--exe", exePath, "--box64-dir", box64Dir, "--component-manifest", manifestPath,
	}, &stdout, &stderr, nil, Dependencies{Probe: stubProbe{}, Runner: stubRunner{}})
	if code != 1 {
		t.Fatalf("expected launch hash mismatch exit code 1, got %d stdout=%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "COMPONENT_HASH_MISMATCH") {
		t.Fatalf("expected COMPONENT_HASH_MISMATCH on stdout, got %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	outLayout := filepath.Join(root, "rooms", "aicp", "layout.json")
	code = Run(context.Background(), []string{"layout", "--json", "--out", outLayout}, &stdout, &stderr, nil, Dependencies{})
	if code != 0 {
		t.Fatalf("layout --json exited %d: stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	layoutLines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(layoutLines) != 1 {
		t.Fatalf("expected single NDJSON line from layout, got %d", len(layoutLines))
	}
	var layoutEv runtime.NDJSONEvent
	if err := json.Unmarshal([]byte(layoutLines[0]), &layoutEv); err != nil || !layoutEv.Success || layoutEv.Command != "layout" {
		t.Fatalf("unexpected layout event: err=%v ev=%+v", err, layoutEv)
	}
	if _, statErr := os.Stat(outLayout); statErr != nil {
		t.Fatalf("expected layout file written at %s: %v", outLayout, statErr)
	}
}
