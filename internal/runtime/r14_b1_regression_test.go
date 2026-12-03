//go:build !windows

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSupervisorRealSubprocessCancelAndFreshPrefixNoDeadlock(t *testing.T) {
	root, err := os.MkdirTemp("", "r14c")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	wineDir := filepath.Join(root, "wine")
	binDir := filepath.Join(wineDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	// Nonexistent prefix dir verifies Supervisor creates it before starting wineserver.
	prefixDir := filepath.Join(root, "fresh_prefix")
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0o755); err != nil {
		t.Fatalf("mkdir game: %v", err)
	}
	exe := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exe, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	wsScript := "#!/bin/sh\nif [ \"$1\" = \"-k\" ]; then exit 0; fi\nwhile true; do sleep 1; done\n"
	wineScript := "#!/bin/sh\nif [ \"$1\" = \"wineboot\" ]; then\n  touch \"$WINEPREFIX/.update-timestamp\" \"$WINEPREFIX/system.reg\"\n  exit 0\nfi\nsleep 10\n"
	if err := os.WriteFile(filepath.Join(binDir, "wineserver"), []byte(wsScript), 0o755); err != nil {
		t.Fatalf("write wineserver: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "wine"), []byte(wineScript), 0o755); err != nil {
		t.Fatalf("write wine: %v", err)
	}

	var stdout, stderr bytes.Buffer
	emitter := NewNDJSONEmitter(&stdout, &stderr, true)
	sup := NewSupervisor(OSCommandRunner{}, fakeProbe{}, NewRegistry(), emitter)
	sup.GracePeriod = 200 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := sup.Launch(ctx, SessionConfig{
			SessionID:      "cancel-real",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
			GameRootDir:    gameDir,
			ExecutablePath: exe,
		}, map[string]string{"PATH": os.Getenv("PATH")})
		done <- err
	}()

	time.Sleep(250 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatalf("expected context.Canceled error, got nil")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Supervisor.Launch deadlocked on context cancellation; stderr=%s", stderr.String())
	}
}

func TestSupervisorNormalExitClosesOpenProducerAndInputConnsAndEmitsDisplayEvent(t *testing.T) {
	root, err := os.MkdirTemp("", "r14e")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	wineDir := filepath.Join(root, "wine")
	binDir := filepath.Join(wineDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	prefixDir := filepath.Join(root, "prefix")
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0o755); err != nil {
		t.Fatalf("mkdir game: %v", err)
	}
	exe := filepath.Join(gameDir, "stub.exe")
	if err := os.WriteFile(exe, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	dispSock := filepath.Join(root, "d.sock")
	inSock := filepath.Join(root, "i.sock")

	wsScript := "#!/bin/sh\nif [ \"$1\" = \"-k\" ]; then exit 0; fi\nwhile true; do sleep 1; done\n"
	wineScript := "#!/bin/sh\nif [ \"$1\" = \"wineboot\" ]; then\n  touch \"$WINEPREFIX/.update-timestamp\" \"$WINEPREFIX/system.reg\"\n  exit 0\nfi\nsleep 0.4\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "wineserver"), []byte(wsScript), 0o755); err != nil {
		t.Fatalf("write wineserver: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "wine"), []byte(wineScript), 0o755); err != nil {
		t.Fatalf("write wine: %v", err)
	}

	var stdout, stderr bytes.Buffer
	emitter := NewNDJSONEmitter(&stdout, &stderr, true)
	sup := NewSupervisor(OSCommandRunner{}, fakeProbe{}, NewRegistry(), emitter)
	sup.GracePeriod = 200 * time.Millisecond

	var openDispConn, openInConn *net.UnixConn
	defer func() {
		if openDispConn != nil {
			_ = openDispConn.Close()
		}
		if openInConn != nil {
			_ = openInConn.Close()
		}
	}()

	done := make(chan error, 1)
	go func() {
		_, err := sup.Launch(context.Background(), SessionConfig{
			SessionID:         "exit-open-conns",
			DisplayBackend:    DisplayBackendAHBDAC,
			DisplaySocketPath: dispSock,
			InputSocketPath:   inSock,
			Fullscreen:        true,
			WineRuntimeDir:    wineDir,
			WinePrefixDir:     prefixDir,
			GameRootDir:       gameDir,
			ExecutablePath:    exe,
		}, map[string]string{"PATH": os.Getenv("PATH")})
		done <- err
	}()

	// Wait until both sockets exist, then open idle long-lived connections (producer + input client).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if openDispConn == nil {
			if c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: dispSock, Net: "unix"}); err == nil {
				openDispConn = c
			}
		}
		if openInConn == nil {
			if c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: inSock, Net: "unix"}); err == nil {
				openInConn = c
			}
		}
		if openDispConn != nil && openInConn != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if openDispConn == nil || openInConn == nil {
		t.Fatalf("failed connecting idle producer/input sockets before game exit")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Supervisor.Launch returned error: %v (stderr=%s)", err, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Supervisor.Launch hung on Close() with active producer/input connections")
	}

	// Verify structured "event":"display" NDJSON was emitted.
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	foundDisplay := false
	for _, line := range lines {
		var ev NDJSONEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		if ev.Event == "display" && ev.Success {
			foundDisplay = true
		}
	}
	if !foundDisplay {
		t.Fatalf("expected structured display event on stdout, got: %s", stdout.String())
	}
}

func TestDACDisplayServerCachesSurfaceReadySplitsCoalescedAndSets0600(t *testing.T) {
	root, err := os.MkdirTemp("", "r14d")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	sockPath := filepath.Join(root, "disp.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := StartDACDisplayServer(ctx, "disp-cache", sockPath, nil, nil)
	if err != nil {
		t.Fatalf("StartDACDisplayServer: %v", err)
	}
	defer func() {
		_ = srv.Close()
	}()

	// Verify socket permissions are 0600.
	info, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected socket mode 0600, got %o", info.Mode().Perm())
	}

	// Send coalesced hello + surface_ready before any consumer connects.
	prod, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("dial producer: %v", err)
	}
	defer func() { _ = prod.Close() }()

	batch := "{\"type\":\"hello\",\"sessionId\":\"s1\"}\n{\"type\":\"surface_ready\",\"sessionId\":\"s1\",\"width\":1920,\"height\":1080,\"format\":\"RGBA8888\"}\n"
	if _, err := prod.Write([]byte(batch)); err != nil {
		t.Fatalf("write coalesced batch: %v", err)
	}

	ackBuf := make([]byte, 4096)
	_ = prod.SetReadDeadline(time.Now().Add(1 * time.Second))
	n, err := prod.Read(ackBuf)
	if err != nil {
		t.Fatalf("read producer ack: %v", err)
	}
	ackText := string(ackBuf[:n])
	if strings.Contains(ackText, `"type":"error"`) {
		t.Fatalf("coalesced NDJSON triggered error: %s", ackText)
	}
	if !strings.Contains(ackText, "no consumer connected") {
		t.Fatalf("expected truthful no-consumer ack, got: %s", ackText)
	}

	// Now connect a late consumer and verify cached surface_ready is replayed immediately.
	consumer, err := ConnectDACDisplayConsumer(sockPath, "s1")
	if err != nil {
		t.Fatalf("ConnectDACDisplayConsumer: %v", err)
	}
	defer func() { _ = consumer.Close() }()

	replayed, fds, err := consumer.ReceiveMessageWithFDs()
	closeReceivedFDs(fds)
	if err != nil {
		t.Fatalf("ReceiveMessageWithFDs (cached replay): %v", err)
	}
	if replayed.Type != DisplayMsgSurfaceReady || replayed.Width != 1920 || replayed.Height != 1080 {
		t.Fatalf("expected replayed 1920x1080 surface_ready, got %+v", replayed)
	}
}

func TestStopSessionByPIDFileCleansStalePID(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "stale.pid")
	if err := WriteSessionPIDFile(pidFile, 9999999); err != nil {
		t.Fatalf("WriteSessionPIDFile: %v", err)
	}
	pid, err := StopSessionByPIDFile(pidFile)
	if err != nil {
		t.Fatalf("expected stale pid cleanup to succeed, got err=%v", err)
	}
	if pid != 9999999 {
		t.Fatalf("expected pid 9999999, got %d", pid)
	}
	if _, statErr := os.Stat(pidFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale pidfile to be removed, statErr=%v", statErr)
	}
}
