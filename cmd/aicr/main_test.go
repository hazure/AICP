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
