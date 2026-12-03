//go:build !windows

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestSupervisorAutoWiresWineInputBridgeEndToEnd(t *testing.T) {
	root, err := os.MkdirTemp("", "r14b4")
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

	wsScript := "#!/bin/sh\nif [ \"$1\" = \"-k\" ]; then exit 0; fi\nwhile true; do sleep 1; done\n"
	wineScript := "#!/bin/sh\nif [ \"$1\" = \"wineboot\" ]; then\n  touch \"$WINEPREFIX/.update-timestamp\" \"$WINEPREFIX/system.reg\"\n  exit 0\nfi\nsleep 0.5\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "wineserver"), []byte(wsScript), 0o755); err != nil {
		t.Fatalf("write wineserver: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "wine"), []byte(wineScript), 0o755); err != nil {
		t.Fatalf("write wine: %v", err)
	}

	inSock := filepath.Join(root, "in.sock")
	bridgeOut := &syncBuffer{}
	var stdout, stderr bytes.Buffer
	sup := NewSupervisor(OSCommandRunner{}, fakeProbe{}, NewRegistry(), NewNDJSONEmitter(&stdout, &stderr, true))
	sup.InputBridgeWriter = bridgeOut
	sup.GracePeriod = 200 * time.Millisecond

	done := make(chan error, 1)
	go func() {
		_, err := sup.Launch(context.Background(), SessionConfig{
			SessionID:       "b4-in",
			Width:           1920,
			Height:          1080,
			InputSocketPath: inSock,
			WineRuntimeDir:  wineDir,
			WinePrefixDir:   prefixDir,
			GameRootDir:     gameDir,
			ExecutablePath:  exe,
		}, map[string]string{"PATH": os.Getenv("PATH")})
		done <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	var sendErr error
	for time.Now().Before(deadline) {
		sendErr = SendInputEvent(inSock, InputEvent{
			Type:      InputEventTouchDown,
			SessionID: "b4-in",
			PointerID: 0,
			NormX:     0.5,
			NormY:     0.5,
		})
		if sendErr == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sendErr != nil {
		t.Fatalf("SendInputEvent failed: %v", sendErr)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Supervisor.Launch failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Supervisor.Launch timed out")
	}

	line := strings.TrimSpace(bridgeOut.String())
	if line == "" {
		t.Fatalf("expected WineInputBridge to receive denormalized frame")
	}
	var frame WineInputFrame
	if err := json.Unmarshal([]byte(line), &frame); err != nil {
		t.Fatalf("decode WineInputFrame %q: %v", line, err)
	}
	if frame.Type != InputEventTouchDown || frame.PixelX < 950 || frame.PixelX > 965 || frame.PixelY < 535 || frame.PixelY > 545 {
		t.Fatalf("unexpected denormalized frame: %+v", frame)
	}
}
