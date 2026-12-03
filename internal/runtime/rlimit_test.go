//go:build !windows

package runtime

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestRaiseOpenFilesLimit(t *testing.T) {
	const capVal uint64 = 65536
	rep, err := RaiseOpenFilesLimit(capVal)
	if err != nil {
		t.Fatalf("RaiseOpenFilesLimit(%d) returned error: %v (report=%+v)", capVal, err, rep)
	}
	if rep.AfterMax == 0 || rep.AfterCur == 0 {
		t.Fatalf("expected non-zero after limits, got %+v", rep)
	}
	if rep.AfterCur > rep.AfterMax {
		t.Fatalf("expected afterCur <= afterMax, got %+v", rep)
	}
	wantTarget := rep.BeforeMax
	if wantTarget > capVal {
		wantTarget = capVal
	}
	if wantTarget < rep.BeforeCur && rep.BeforeCur <= rep.BeforeMax {
		wantTarget = rep.BeforeCur
	}
	if rep.TargetCur != wantTarget {
		t.Fatalf("expected TargetCur=%d, got %d (report=%+v)", wantTarget, rep.TargetCur, rep)
	}
	if rep.AfterCur != rep.TargetCur {
		t.Fatalf("expected AfterCur=%d to match TargetCur, got %d (report=%+v)", rep.TargetCur, rep.AfterCur, rep)
	}
}

func TestInspectProcessOpenFiles(t *testing.T) {
	info, err := InspectProcessOpenFiles(os.Getpid())
	if err != nil {
		t.Fatalf("InspectProcessOpenFiles(self) failed: %v (info=%+v)", err, info)
	}
	if info.PID != os.Getpid() {
		t.Fatalf("expected PID %d, got %d", os.Getpid(), info.PID)
	}
	if info.OpenFDs <= 0 {
		t.Fatalf("expected OpenFDs > 0, got %d", info.OpenFDs)
	}
	if !strings.Contains(strings.ToLower(info.MaxOpenFiles), "max open files") {
		t.Fatalf("expected MaxOpenFiles line, got %q", info.MaxOpenFiles)
	}

	if _, badErr := InspectProcessOpenFiles(0); badErr == nil {
		t.Fatalf("expected error for pid=0")
	}
	if _, badErr := InspectProcessOpenFiles(-5); badErr == nil {
		t.Fatalf("expected error for pid=-5")
	}
}

func TestParseReceivedControlFDsSetsCloseOnExec(t *testing.T) {
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "cloexec.sock")

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	sendFile, err := os.CreateTemp(sockDir, "payload-")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	defer func() { _ = sendFile.Close() }()

	errCh := make(chan error, 1)
	go func() {
		c, dialErr := net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
		if dialErr != nil {
			errCh <- dialErr
			return
		}
		defer func() { _ = c.Close() }()
		oob := syscall.UnixRights(int(sendFile.Fd()))
		_, _, writeErr := c.WriteMsgUnix([]byte("x"), oob, nil)
		errCh <- writeErr
	}()

	srvConn, err := ln.AcceptUnix()
	if err != nil {
		t.Fatalf("accept unix: %v", err)
	}
	defer func() { _ = srvConn.Close() }()

	buf := make([]byte, 16)
	oob := make([]byte, 256)
	_, oobn, _, _, err := srvConn.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatalf("ReadMsgUnix: %v", err)
	}
	if sendErr := <-errCh; sendErr != nil {
		t.Fatalf("WriteMsgUnix: %v", sendErr)
	}

	fds := parseReceivedControlFDs(oob[:oobn])
	if len(fds) != 1 {
		t.Fatalf("expected 1 received FD, got %d", len(fds))
	}
	defer func() { _ = syscall.Close(fds[0]) }()

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fds[0]), uintptr(syscall.F_GETFD), 0)
	if errno != 0 {
		t.Fatalf("fcntl(F_GETFD) failed: %v", errno)
	}
	if flags&syscall.FD_CLOEXEC == 0 {
		t.Fatalf("expected FD_CLOEXEC to be set on received SCM_RIGHTS fd=%d, flags=0x%x", fds[0], flags)
	}
}

func TestSupervisorQueueDiagTriggersOnce(t *testing.T) {
	var stdoutBuf, stderrBuf bytes.Buffer
	emitter := NewNDJSONEmitter(&stdoutBuf, &stderrBuf, true)
	sup := NewSupervisor(nil, nil, nil, emitter)
	sup.wineserverPID.Store(int64(os.Getpid()))
	sup.resetQueueDiagOnce()

	input := strings.Join([]string{
		"002c:err:msg:get_server_queue_handle Cannot get server thread queue",
		"002c:err:msg:get_server_queue_handle Cannot get server thread queue",
		"0030:err:msg:get_server_queue_handle Cannot get server thread queue",
	}, "\n") + "\n"

	var wg sync.WaitGroup
	wg.Add(1)
	sup.streamLines("wineboot:err", strings.NewReader(input), &wg)
	wg.Wait()

	if stdoutBuf.Len() != 0 {
		t.Fatalf("expected pure stdout in --json mode, got %q", stdoutBuf.String())
	}
	logs := stderrBuf.String()
	diagCount := strings.Count(logs, "[BIONIC][FD_DIAG]")
	if diagCount != 2 {
		// Expect exactly one pair of diagnostic lines (selfPid + wineserverPid) for a single sync.Once firing.
		t.Fatalf("expected exactly 2 [BIONIC][FD_DIAG] lines (self + wineserver) from single sync.Once trigger, got %d:\n%s", diagCount, logs)
	}
	if !strings.Contains(logs, "selfPid=") || !strings.Contains(logs, "wineserverPid=") {
		t.Fatalf("expected selfPid and wineserverPid in diagnostics:\n%s", logs)
	}
}
