//go:build !windows

package runtime

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type wlEventFrame struct {
	objID   uint32
	opcode  uint16
	payload []byte
}

func readWLEvents(t *testing.T, conn *net.UnixConn, wait time.Duration) []wlEventFrame {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	var raw []byte
	buf := make([]byte, 8192)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			raw = append(raw, buf[:n]...)
		}
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
	}
	var events []wlEventFrame
	for len(raw) >= 8 {
		objID := binary.LittleEndian.Uint32(raw[0:4])
		word1 := binary.LittleEndian.Uint32(raw[4:8])
		opcode := uint16(word1 & 0xFFFF)
		size := int(word1 >> 16)
		if size < 8 || len(raw) < size {
			break
		}
		p := make([]byte, size-8)
		copy(p, raw[8:size])
		events = append(events, wlEventFrame{objID: objID, opcode: opcode, payload: p})
		raw = raw[size:]
	}
	return events
}

func sendWLReq(t *testing.T, conn *net.UnixConn, objID uint32, opcode uint16, payload []byte) {
	t.Helper()
	if err := writeWLMessage(conn, objID, opcode, payload); err != nil {
		t.Fatalf("sendWLReq(obj=%d op=%d): %v", objID, opcode, err)
	}
}

func TestWaylandStubEndToEndProtocolAndSCMRights(t *testing.T) {
	runtimeDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stub, err := StartWaylandStub(ctx, runtimeDir, DefaultWaylandDisplayName, 1920, 1080, func(e error) {
		t.Logf("wayland stub warn: %v", e)
	})
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: stub.SocketPath(), Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix wayland stub: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// 1. wl_display(1).get_registry(regID=2) + wl_display(1).sync(cbID=3)
	sendWLReq(t, conn, 1, 1, encodeUint32(2))
	sendWLReq(t, conn, 1, 0, encodeUint32(3))

	ev1 := readWLEvents(t, conn, 250*time.Millisecond)
	globals := make(map[string]uint32)
	gotSyncDone := false
	gotSyncDelete := false
	for _, ev := range ev1 {
		if ev.objID == 2 && ev.opcode == 0 && len(ev.payload) >= 12 {
			name := binary.LittleEndian.Uint32(ev.payload[0:4])
			sLen := int(binary.LittleEndian.Uint32(ev.payload[4:8]))
			if sLen > 1 && 8+sLen <= len(ev.payload) {
				iface := string(ev.payload[8 : 8+sLen-1])
				globals[iface] = name
			}
		}
		if ev.objID == 3 && ev.opcode == 0 {
			gotSyncDone = true
		}
		if ev.objID == 1 && ev.opcode == 1 && len(ev.payload) >= 4 && binary.LittleEndian.Uint32(ev.payload[0:4]) == 3 {
			gotSyncDelete = true
		}
	}
	for _, want := range []string{"wl_compositor", "wl_shm", "wl_output", "xdg_wm_base", "wl_seat"} {
		if _, ok := globals[want]; !ok {
			t.Fatalf("expected global %q advertised by registry, got %v", want, globals)
		}
	}
	if !gotSyncDone || !gotSyncDelete {
		t.Fatalf("expected wl_display.sync callback done + delete_id, got done=%v del=%v", gotSyncDone, gotSyncDelete)
	}

	// 2. Bind wl_compositor(10), wl_shm(11), wl_output(12), xdg_wm_base(13), wl_seat(14)
	bindGlobal := func(iface string, newID uint32) {
		var p []byte
		p = appendUint32(p, globals[iface])
		p = appendWLString(p, iface)
		p = appendUint32(p, 1)
		p = appendUint32(p, newID)
		sendWLReq(t, conn, 2, 0, p)
	}
	bindGlobal("wl_compositor", 10)
	bindGlobal("wl_shm", 11)
	bindGlobal("wl_output", 12)
	bindGlobal("xdg_wm_base", 13)
	bindGlobal("wl_seat", 14)

	ev2 := readWLEvents(t, conn, 250*time.Millisecond)
	var gotShmARGB, gotShmXRGB, gotOutputMode, gotOutputDone, gotSeatCaps bool
	for _, ev := range ev2 {
		switch {
		case ev.objID == 11 && ev.opcode == 0 && len(ev.payload) >= 4:
			f := binary.LittleEndian.Uint32(ev.payload[0:4])
			if f == 0 {
				gotShmARGB = true
			} else if f == 1 {
				gotShmXRGB = true
			}
		case ev.objID == 12 && ev.opcode == 1 && len(ev.payload) >= 16:
			w := int32(binary.LittleEndian.Uint32(ev.payload[4:8]))
			h := int32(binary.LittleEndian.Uint32(ev.payload[8:12]))
			if w == 1920 && h == 1080 {
				gotOutputMode = true
			}
		case ev.objID == 12 && ev.opcode == 2:
			gotOutputDone = true
		case ev.objID == 14 && ev.opcode == 0 && len(ev.payload) >= 4:
			if binary.LittleEndian.Uint32(ev.payload[0:4]) == 3 {
				gotSeatCaps = true
			}
		}
	}
	if !gotShmARGB || !gotShmXRGB {
		t.Fatalf("expected wl_shm ARGB8888 and XRGB8888 formats")
	}
	if !gotOutputMode || !gotOutputDone {
		t.Fatalf("expected wl_output mode(1920x1080) and done, got mode=%v done=%v", gotOutputMode, gotOutputDone)
	}
	if !gotSeatCaps {
		t.Fatalf("expected wl_seat POINTER|KEYBOARD capabilities")
	}

	// 3. Test SCM_RIGHTS FD passing on wl_shm.create_pool(poolID=20, size=4096)
	tmpFile, err := os.CreateTemp(runtimeDir, "wl_shm_pool_")
	if err != nil {
		t.Fatalf("create temp shm file: %v", err)
	}
	defer func() { _ = tmpFile.Close() }()
	var poolPayload []byte
	poolPayload = appendUint32(poolPayload, 20)
	poolPayload = appendUint32(poolPayload, 4096)
	poolFrame := make([]byte, 8+len(poolPayload))
	binary.LittleEndian.PutUint32(poolFrame[0:4], 11)
	binary.LittleEndian.PutUint32(poolFrame[4:8], uint32(len(poolFrame))<<16|0)
	copy(poolFrame[8:], poolPayload)
	rights := syscall.UnixRights(int(tmpFile.Fd()))
	if _, _, err := conn.WriteMsgUnix(poolFrame, rights, nil); err != nil {
		t.Fatalf("WriteMsgUnix create_pool with SCM_RIGHTS: %v", err)
	}

	// Create buffer(21) on pool(20)
	sendWLReq(t, conn, 20, 0, encodeUint32(21))

	// 4. create_surface(30) -> get_xdg_surface(31, 30) -> get_toplevel(32)
	sendWLReq(t, conn, 10, 0, encodeUint32(30))
	var xdgSurfP []byte
	xdgSurfP = appendUint32(xdgSurfP, 31)
	xdgSurfP = appendUint32(xdgSurfP, 30)
	sendWLReq(t, conn, 13, 2, xdgSurfP)
	sendWLReq(t, conn, 31, 1, encodeUint32(32))

	ev3 := readWLEvents(t, conn, 250*time.Millisecond)
	var gotTopConfigure, gotSurfConfigure bool
	for _, ev := range ev3 {
		if ev.objID == 32 && ev.opcode == 0 && len(ev.payload) >= 16 {
			w := int32(binary.LittleEndian.Uint32(ev.payload[0:4]))
			h := int32(binary.LittleEndian.Uint32(ev.payload[4:8]))
			stateVal := binary.LittleEndian.Uint32(ev.payload[12:16])
			if w == 1920 && h == 1080 && stateVal == 4 {
				gotTopConfigure = true
			}
		}
		if ev.objID == 31 && ev.opcode == 0 && len(ev.payload) >= 4 {
			gotSurfConfigure = true
		}
	}
	if !gotTopConfigure || !gotSurfConfigure {
		t.Fatalf("expected xdg_toplevel.configure(ACTIVATED) + xdg_surface.configure, got top=%v surf=%v",
			gotTopConfigure, gotSurfConfigure)
	}

	// 5. wl_surface(30): attach(buffer=21,0,0), frame(cb=33), unknown opcode(99), commit()
	var attachP []byte
	attachP = appendUint32(attachP, 21)
	attachP = appendUint32(attachP, 0)
	attachP = appendUint32(attachP, 0)
	sendWLReq(t, conn, 30, 1, attachP)
	sendWLReq(t, conn, 30, 3, encodeUint32(33))
	sendWLReq(t, conn, 30, 99, encodeUint32(0xDEAD)) // unknown opcode must be skipped cleanly
	sendWLReq(t, conn, 30, 6, nil)                   // commit

	ev4 := readWLEvents(t, conn, 250*time.Millisecond)
	var gotBufRelease, gotFrameDone, gotFrameDelete bool
	for _, ev := range ev4 {
		if ev.objID == 21 && ev.opcode == 0 {
			gotBufRelease = true
		}
		if ev.objID == 33 && ev.opcode == 0 {
			gotFrameDone = true
		}
		if ev.objID == 1 && ev.opcode == 1 && len(ev.payload) >= 4 && binary.LittleEndian.Uint32(ev.payload[0:4]) == 33 {
			gotFrameDelete = true
		}
	}
	if !gotBufRelease || !gotFrameDone || !gotFrameDelete {
		t.Fatalf("expected buffer.release + frame callback.done + delete_id, got rel=%v done=%v del=%v",
			gotBufRelease, gotFrameDone, gotFrameDelete)
	}
}

func TestBuildBionicEnvIncludesWaylandAndSelfLibDir(t *testing.T) {
	root := t.TempDir()
	wineDir := filepath.Join(root, "bionic_wine")
	prefixDir := filepath.Join(root, "wineprefix")
	xdgDir := filepath.Join(prefixDir, ".xdg_runtime")
	selfDir := filepath.Join(root, "native_libs")

	built, err := BuildBionicEnv(BionicEnvOptions{
		Session: SessionConfig{
			SessionID:      "wl-env-test",
			WineRuntimeDir: wineDir,
			WinePrefixDir:  prefixDir,
		},
		GPU:            GpuProbeResult{DriverKind: GpuDriverAndroidSystemVulkan},
		XDGRuntimeDir:  xdgDir,
		WaylandDisplay: DefaultWaylandDisplayName,
		SelfLibDir:     selfDir,
	})
	if err != nil {
		t.Fatalf("BuildBionicEnv failed: %v", err)
	}
	if built.EnvMap["XDG_RUNTIME_DIR"] != xdgDir {
		t.Fatalf("expected XDG_RUNTIME_DIR=%q, got %q", xdgDir, built.EnvMap["XDG_RUNTIME_DIR"])
	}
	if built.EnvMap["WAYLAND_DISPLAY"] != DefaultWaylandDisplayName {
		t.Fatalf("expected WAYLAND_DISPLAY=%q, got %q", DefaultWaylandDisplayName, built.EnvMap["WAYLAND_DISPLAY"])
	}
	if !strings.Contains(built.EnvMap["LD_LIBRARY_PATH"], selfDir) {
		t.Fatalf("expected LD_LIBRARY_PATH %q to contain selfLibDir %q", built.EnvMap["LD_LIBRARY_PATH"], selfDir)
	}
}

func TestWaylandStubLogsClientConnectAndDisconnect(t *testing.T) {
	runtimeDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stub, err := StartWaylandStub(ctx, runtimeDir, DefaultWaylandDisplayName, 1280, 720, nil)
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()

	var mu sync.Mutex
	var logs []string
	stub.SetLogger(func(msg string) {
		mu.Lock()
		logs = append(logs, msg)
		mu.Unlock()
	})

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: stub.SocketPath(), Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix failed: %v", err)
	}
	_ = conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		joined := strings.Join(logs, "\n")
		mu.Unlock()
		if strings.Contains(joined, "[WAYLAND_STUB] client connected") &&
			strings.Contains(joined, "[WAYLAND_STUB] client disconnected") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected client connected & disconnected logs, got: %v", logs)
}

func TestWaylandStubWpViewporterProtocol(t *testing.T) {
	runtimeDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stub, err := StartWaylandStub(ctx, runtimeDir, DefaultWaylandDisplayName, 1280, 720, func(e error) {
		t.Logf("wayland stub warn: %v", e)
	})
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: stub.SocketPath(), Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix wayland stub: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// 1. wl_display(1).get_registry(regID=2) + wl_display(1).sync(cbID=3)
	sendWLReq(t, conn, 1, 1, encodeUint32(2))
	sendWLReq(t, conn, 1, 0, encodeUint32(3))

	ev1 := readWLEvents(t, conn, 250*time.Millisecond)
	globals := make(map[string]uint32)
	for _, ev := range ev1 {
		if ev.objID == 2 && ev.opcode == 0 && len(ev.payload) >= 12 {
			name := binary.LittleEndian.Uint32(ev.payload[0:4])
			sLen := int(binary.LittleEndian.Uint32(ev.payload[4:8]))
			if sLen > 1 && 8+sLen <= len(ev.payload) {
				iface := string(ev.payload[8 : 8+sLen-1])
				globals[iface] = name
			}
		}
	}
	vpName, ok := globals["wp_viewporter"]
	if !ok {
		t.Fatalf("expected wp_viewporter global advertised, got %v", globals)
	}
	compName, ok := globals["wl_compositor"]
	if !ok {
		t.Fatalf("expected wl_compositor global advertised, got %v", globals)
	}

	// 2. Bind wl_compositor(10) and wp_viewporter(11)
	bindGlobal := func(name uint32, iface string, newID uint32) {
		var p []byte
		p = appendUint32(p, name)
		p = appendWLString(p, iface)
		p = appendUint32(p, 1)
		p = appendUint32(p, newID)
		sendWLReq(t, conn, 2, 0, p)
	}
	bindGlobal(compName, "wl_compositor", 10)
	bindGlobal(vpName, "wp_viewporter", 11)

	// 3. wl_compositor(10).create_surface(20)
	sendWLReq(t, conn, 10, 0, encodeUint32(20))

	// 4. wp_viewporter(11).get_viewport(id=21, surface=20)
	var getVP []byte
	getVP = appendUint32(getVP, 21)
	getVP = appendUint32(getVP, 20)
	sendWLReq(t, conn, 11, 1, getVP)

	// 5. wp_viewport(21).set_source(x=0, y=0, w=1280<<8, h=720<<8)
	var setSrc []byte
	setSrc = appendUint32(setSrc, 0)
	setSrc = appendUint32(setSrc, 0)
	setSrc = appendUint32(setSrc, 1280<<8)
	setSrc = appendUint32(setSrc, 720<<8)
	sendWLReq(t, conn, 21, 1, setSrc)

	// 6. wp_viewport(21).set_destination(w=1920, h=1080)
	var setDst []byte
	setDst = appendUint32(setDst, 1920)
	setDst = appendUint32(setDst, 1080)
	sendWLReq(t, conn, 21, 2, setDst)

	// 7. wp_viewport(21).destroy() + wp_viewporter(11).destroy() + wl_display(1).sync(cbID=22)
	sendWLReq(t, conn, 21, 0, nil)
	sendWLReq(t, conn, 11, 0, nil)
	sendWLReq(t, conn, 1, 0, encodeUint32(22))

	ev2 := readWLEvents(t, conn, 250*time.Millisecond)
	var delViewport, delViewporter, gotSyncDone bool
	for _, ev := range ev2 {
		if ev.objID == 1 && ev.opcode == 1 && len(ev.payload) >= 4 {
			switch binary.LittleEndian.Uint32(ev.payload[0:4]) {
			case 21:
				delViewport = true
			case 11:
				delViewporter = true
			}
		}
		if ev.objID == 22 && ev.opcode == 0 {
			gotSyncDone = true
		}
	}
	if !delViewport || !delViewporter || !gotSyncDone {
		t.Fatalf("expected delete_id(21), delete_id(11), and sync(22) done; got delViewport=%v delViewporter=%v syncDone=%v",
			delViewport, delViewporter, gotSyncDone)
	}
}

func TestWaylandStubShmFrameRelayAndFDLifecycle(t *testing.T) {
	runtimeDir, err := os.MkdirTemp("", "wlshm")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start DACDisplayServer + consumer to verify end-to-end BroadcastFrame relay.
	dacSock := filepath.Join(runtimeDir, "d.sock")
	displaySrv, err := StartDACDisplayServer(ctx, "test-shm-relay", dacSock, nil, nil)
	if err != nil {
		t.Fatalf("StartDACDisplayServer failed: %v", err)
	}
	defer func() { _ = displaySrv.Close() }()

	consumer, err := ConnectDACDisplayConsumer(dacSock, "sess-shm-1")
	if err != nil {
		t.Fatalf("ConnectDACDisplayConsumer failed: %v", err)
	}
	defer func() { _ = consumer.Close() }()

	stub, err := StartWaylandStub(ctx, runtimeDir, DefaultWaylandDisplayName, 640, 480, func(e error) {
		t.Logf("wayland stub warn: %v", e)
	})
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()

	var logMu sync.Mutex
	var logs []string
	stub.SetLogger(func(msg string) {
		logMu.Lock()
		logs = append(logs, msg)
		logMu.Unlock()
	})

	capturedFDCh := make(chan int, 2)
	stub.SetShmFrameHandler(func(frame WaylandShmFrame) error {
		capturedFDCh <- frame.FD
		displaySrv.BroadcastFrame(DisplayControlMessage{
			Type:      DisplayMsgShmFrame,
			SessionID: "sess-shm-1",
			Width:     int(frame.Width),
			Height:    int(frame.Height),
			Stride:    int(frame.Stride),
			Offset:    int(frame.Offset),
			Format:    frame.FormatName(),
			HasFD:     true,
		}, []int{frame.FD})
		return nil
	})

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: stub.SocketPath(), Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix wayland stub: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Bind wl_compositor(10), wl_shm(11), xdg_wm_base(13)
	sendWLReq(t, conn, 1, 1, encodeUint32(2))
	sendWLReq(t, conn, 1, 0, encodeUint32(3))
	ev1 := readWLEvents(t, conn, 250*time.Millisecond)
	globals := make(map[string]uint32)
	for _, ev := range ev1 {
		if ev.objID == 2 && ev.opcode == 0 && len(ev.payload) >= 12 {
			name := binary.LittleEndian.Uint32(ev.payload[0:4])
			sLen := int(binary.LittleEndian.Uint32(ev.payload[4:8]))
			if sLen > 1 && 8+sLen <= len(ev.payload) {
				globals[string(ev.payload[8:8+sLen-1])] = name
			}
		}
	}
	bindGlobal := func(iface string, newID uint32) {
		var p []byte
		p = appendUint32(p, globals[iface])
		p = appendWLString(p, iface)
		p = appendUint32(p, 1)
		p = appendUint32(p, newID)
		sendWLReq(t, conn, 2, 0, p)
	}
	bindGlobal("wl_compositor", 10)
	bindGlobal("wl_shm", 11)
	bindGlobal("xdg_wm_base", 13)
	_ = readWLEvents(t, conn, 150*time.Millisecond)

	// Create surface(20) -> xdg_surface(21) -> xdg_toplevel(22)
	sendWLReq(t, conn, 10, 0, encodeUint32(20))
	var xdgSurfP []byte
	xdgSurfP = appendUint32(xdgSurfP, 21)
	xdgSurfP = appendUint32(xdgSurfP, 20)
	sendWLReq(t, conn, 13, 2, xdgSurfP)
	sendWLReq(t, conn, 21, 1, encodeUint32(22))
	_ = readWLEvents(t, conn, 150*time.Millisecond)

	// Prepare SHM backing file with 4-byte leading offset + 2x2 XRGB8888 pixels (16 bytes).
	shmFile, err := os.CreateTemp(runtimeDir, "wl_shm_test_*.bin")
	if err != nil {
		t.Fatalf("CreateTemp shmFile: %v", err)
	}
	defer func() { _ = shmFile.Close() }()
	// Offset 4 bytes + 2x2 pixels in little-endian [B, G, R, X]
	payloadBytes := []byte{
		0x00, 0x00, 0x00, 0x00, // 4-byte offset padding
		0x11, 0x22, 0x33, 0xFF, // (0,0)
		0x44, 0x55, 0x66, 0xFF, // (1,0)
		0x77, 0x88, 0x99, 0xFF, // (0,1)
		0xAA, 0xBB, 0xCC, 0xFF, // (1,1)
	}
	if _, err := shmFile.Write(payloadBytes); err != nil {
		t.Fatalf("write shmFile: %v", err)
	}

	// Send wl_shm(11).create_pool(id=30, size=20) with SCM_RIGHTS fd
	var poolP []byte
	poolP = appendUint32(poolP, 30)
	poolP = appendUint32(poolP, uint32(len(payloadBytes)))
	poolFrame := make([]byte, 8+len(poolP))
	binary.LittleEndian.PutUint32(poolFrame[0:4], 11)
	binary.LittleEndian.PutUint32(poolFrame[4:8], (uint32(len(poolFrame))<<16)|0)
	copy(poolFrame[8:], poolP)
	rights := syscall.UnixRights(int(shmFile.Fd()))
	if _, _, err := conn.WriteMsgUnix(poolFrame, rights, nil); err != nil {
		t.Fatalf("WriteMsgUnix create_pool: %v", err)
	}

	// Test wl_shm_pool(30).resize(size=40)
	sendWLReq(t, conn, 30, 2, encodeUint32(40))

	// wl_shm_pool(30).create_buffer(id=31, offset=4, width=2, height=2, stride=8, format=1[XRGB8888])
	var bufP []byte
	bufP = appendUint32(bufP, 31)
	bufP = appendUint32(bufP, 4)
	bufP = appendUint32(bufP, 2)
	bufP = appendUint32(bufP, 2)
	bufP = appendUint32(bufP, 8)
	bufP = appendUint32(bufP, 1)
	sendWLReq(t, conn, 30, 0, bufP)

	// Destroy pool(30) immediately (common Wayland client pattern); buffer(31) must retain FD!
	sendWLReq(t, conn, 30, 1, nil)

	// Attach buffer(31) and commit surface(20)
	var attachP []byte
	attachP = appendUint32(attachP, 31)
	attachP = appendUint32(attachP, 0)
	attachP = appendUint32(attachP, 0)
	sendWLReq(t, conn, 20, 1, attachP)
	sendWLReq(t, conn, 20, 6, nil)

	// Consumer must receive relayed shm_frame with readable pixel bytes at offset 4.
	msg, fds, err := consumer.ReceiveMessageWithFDs()
	if err != nil {
		t.Fatalf("consumer ReceiveMessageWithFDs failed: %v", err)
	}
	defer closeReceivedFDs(fds)
	if msg.Type != DisplayMsgShmFrame || msg.Width != 2 || msg.Height != 2 || msg.Stride != 8 || msg.Offset != 4 || msg.Format != "XRGB8888" {
		t.Fatalf("unexpected relayed shm_frame msg: %+v", msg)
	}
	if len(fds) != 1 {
		t.Fatalf("expected 1 relayed FD, got %d", len(fds))
	}
	gotPixels := make([]byte, 16)
	n, err := syscall.Pread(fds[0], gotPixels, int64(msg.Offset))
	if err != nil || n != 16 {
		t.Fatalf("Pread relayed shm FD failed: n=%d err=%v", n, err)
	}
	if string(gotPixels) != string(payloadBytes[4:]) {
		t.Fatalf("pixel mismatch: got %x want %x", gotPixels, payloadBytes[4:])
	}

	var stubFD int
	select {
	case stubFD = <-capturedFDCh:
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for captured stub FD")
	}

	// Destroy buffer(31) and sync -> pool FD inside stub must now be closed (zero leak).
	sendWLReq(t, conn, 31, 0, nil)
	sendWLReq(t, conn, 1, 0, encodeUint32(40))
	_ = readWLEvents(t, conn, 250*time.Millisecond)

	var st syscall.Stat_t
	if fstatErr := syscall.Fstat(stubFD, &st); fstatErr == nil {
		t.Fatalf("expected stub shm pool FD %d to be closed after pool+buffer destroy", stubFD)
	}

	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joinedLogs, "[WAYLAND_SHM] first toplevel frame committed") {
		t.Fatalf("expected [WAYLAND_SHM] first frame log, got:\n%s", joinedLogs)
	}
}

func TestWaylandStubPointerAndKeyboardInputInjection(t *testing.T) {
	runtimeDir, err := os.MkdirTemp("", "wlinp")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stub, err := StartWaylandStub(ctx, runtimeDir, DefaultWaylandDisplayName, 1280, 720, func(e error) {
		t.Logf("wayland stub warn: %v", e)
	})
	if err != nil {
		t.Fatalf("StartWaylandStub failed: %v", err)
	}
	defer func() { _ = stub.Close() }()

	var logMu sync.Mutex
	var logs []string
	stub.SetLogger(func(msg string) {
		logMu.Lock()
		logs = append(logs, msg)
		logMu.Unlock()
	})

	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: stub.SocketPath(), Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix wayland stub: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// 1. Discover & bind wl_compositor(10), xdg_wm_base(13), wl_seat(14)
	sendWLReq(t, conn, 1, 1, encodeUint32(2))
	sendWLReq(t, conn, 1, 0, encodeUint32(3))
	ev1 := readWLEvents(t, conn, 250*time.Millisecond)
	globals := make(map[string]uint32)
	for _, ev := range ev1 {
		if ev.objID == 2 && ev.opcode == 0 && len(ev.payload) >= 12 {
			name := binary.LittleEndian.Uint32(ev.payload[0:4])
			sLen := int(binary.LittleEndian.Uint32(ev.payload[4:8]))
			if sLen > 1 && 8+sLen <= len(ev.payload) {
				globals[string(ev.payload[8:8+sLen-1])] = name
			}
		}
	}
	bindGlobal := func(iface string, newID uint32) {
		var p []byte
		p = appendUint32(p, globals[iface])
		p = appendWLString(p, iface)
		p = appendUint32(p, 1)
		p = appendUint32(p, newID)
		sendWLReq(t, conn, 2, 0, p)
	}
	bindGlobal("wl_compositor", 10)
	bindGlobal("xdg_wm_base", 13)
	bindGlobal("wl_seat", 14)
	_ = readWLEvents(t, conn, 150*time.Millisecond)

	// 2. Create toplevel surface(20) -> xdg_surface(21) -> xdg_toplevel(22)
	sendWLReq(t, conn, 10, 0, encodeUint32(20))
	var xdgSurfP []byte
	xdgSurfP = appendUint32(xdgSurfP, 21)
	xdgSurfP = appendUint32(xdgSurfP, 20)
	sendWLReq(t, conn, 13, 2, xdgSurfP)
	sendWLReq(t, conn, 21, 1, encodeUint32(22))
	_ = readWLEvents(t, conn, 150*time.Millisecond)

	// 3. wl_seat(14).get_pointer(30) + wl_seat(14).get_keyboard(31)
	sendWLReq(t, conn, 14, 0, encodeUint32(30))
	sendWLReq(t, conn, 14, 1, encodeUint32(31))

	// Read keymap (with SCM_RIGHTS fd) + repeat_info
	buf := make([]byte, 4096)
	oob := make([]byte, 512)
	_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
	n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil || n < 16 {
		t.Fatalf("expected wl_keyboard.keymap + repeat_info, got n=%d err=%v", n, err)
	}
	kmObj := binary.LittleEndian.Uint32(buf[0:4])
	kmWord1 := binary.LittleEndian.Uint32(buf[4:8])
	kmOp := uint16(kmWord1 & 0xFFFF)
	kmFmt := binary.LittleEndian.Uint32(buf[8:12])
	kmSize := binary.LittleEndian.Uint32(buf[12:16])
	if kmObj != 31 || kmOp != 0 || kmFmt != 1 || kmSize == 0 {
		t.Fatalf("expected wl_keyboard(31).keymap format=1 size>0, got obj=%d op=%d fmt=%d size=%d", kmObj, kmOp, kmFmt, kmSize)
	}
	keymapFDs := parseReceivedControlFDs(oob[:oobn])
	if len(keymapFDs) != 1 {
		t.Fatalf("expected 1 keymap FD via SCM_RIGHTS, got %d", len(keymapFDs))
	}
	kmData := make([]byte, kmSize)
	readN, readErr := syscall.Pread(keymapFDs[0], kmData, 0)
	for _, fd := range keymapFDs {
		_ = syscall.Close(fd)
	}
	if readErr != nil || uint32(readN) != kmSize {
		t.Fatalf("Pread keymap FD failed: readN=%d want=%d err=%v", readN, kmSize, readErr)
	}
	if !strings.HasPrefix(string(kmData), "xkb_keymap {") || kmData[len(kmData)-1] != 0 {
		t.Fatalf("expected NUL-terminated xkb_keymap text, got len=%d tail=%d", len(kmData), kmData[len(kmData)-1])
	}

	// 4. Inject pointer down via WaylandInputSink at normalized (0.5, 0.25) on 1280x720 -> (640.0, 180.0)
	sink := NewWaylandInputSink("test-wl-sink", stub)
	if err := sink.HandleInput(ctx, InputEvent{
		Type:      InputEventTouchDown,
		PointerID: 0,
		NormX:     0.5,
		NormY:     0.25,
	}); err != nil {
		t.Fatalf("HandleInput touch_down failed: %v", err)
	}
	if err := sink.HandleInput(ctx, InputEvent{
		Type:      InputEventTouchMove,
		PointerID: 0,
		NormX:     0.75,
		NormY:     0.5,
	}); err != nil {
		t.Fatalf("HandleInput touch_move failed: %v", err)
	}
	if err := sink.HandleInput(ctx, InputEvent{
		Type:    InputEventKeyDown,
		KeyCode: 28, // KEY_ENTER
	}); err != nil {
		t.Fatalf("HandleInput key_down failed: %v", err)
	}

	ev2 := readWLEvents(t, conn, 250*time.Millisecond)
	var gotEnter, gotMotion, gotButton, gotFrame, gotKbEnter, gotKbKey, gotKbMods bool
	wantEnterFX := uint32(int32(640 * 256))
	wantEnterFY := uint32(int32(180 * 256))
	wantMoveFX := uint32(int32(960 * 256))
	wantMoveFY := uint32(int32(360 * 256))

	for _, ev := range ev2 {
		switch {
		case ev.objID == 30 && ev.opcode == 0 && len(ev.payload) >= 16: // wl_pointer.enter
			surf := binary.LittleEndian.Uint32(ev.payload[4:8])
			fx := binary.LittleEndian.Uint32(ev.payload[8:12])
			fy := binary.LittleEndian.Uint32(ev.payload[12:16])
			if surf == 20 && fx == wantEnterFX && fy == wantEnterFY {
				gotEnter = true
			}
		case ev.objID == 30 && ev.opcode == 2 && len(ev.payload) >= 12: // wl_pointer.motion
			fx := binary.LittleEndian.Uint32(ev.payload[4:8])
			fy := binary.LittleEndian.Uint32(ev.payload[8:12])
			if fx == wantMoveFX && fy == wantMoveFY {
				gotMotion = true
			}
		case ev.objID == 30 && ev.opcode == 3 && len(ev.payload) >= 16: // wl_pointer.button
			btn := binary.LittleEndian.Uint32(ev.payload[8:12])
			state := binary.LittleEndian.Uint32(ev.payload[12:16])
			if btn == WaylandButtonLeft && state == 1 {
				gotButton = true
			}
		case ev.objID == 30 && ev.opcode == 5: // wl_pointer.frame
			gotFrame = true
		case ev.objID == 31 && ev.opcode == 1 && len(ev.payload) >= 12: // wl_keyboard.enter
			if binary.LittleEndian.Uint32(ev.payload[4:8]) == 20 {
				gotKbEnter = true
			}
		case ev.objID == 31 && ev.opcode == 3 && len(ev.payload) >= 16: // wl_keyboard.key
			key := binary.LittleEndian.Uint32(ev.payload[8:12])
			state := binary.LittleEndian.Uint32(ev.payload[12:16])
			if key == 28 && state == 1 {
				gotKbKey = true
			}
		case ev.objID == 31 && ev.opcode == 4 && len(ev.payload) >= 20: // wl_keyboard.modifiers
			gotKbMods = true
		}
	}
	if !gotEnter || !gotMotion || !gotButton || !gotFrame {
		t.Fatalf("missing pointer events: enter=%v motion=%v button=%v frame=%v", gotEnter, gotMotion, gotButton, gotFrame)
	}
	if !gotKbEnter || !gotKbKey || !gotKbMods {
		t.Fatalf("missing keyboard events: enter=%v key=%v mods=%v", gotKbEnter, gotKbKey, gotKbMods)
	}

	// 5. Release pointer(30) and keyboard(31) -> expect delete_id(30) & delete_id(31)
	sendWLReq(t, conn, 30, 1, nil)
	sendWLReq(t, conn, 31, 0, nil)
	ev3 := readWLEvents(t, conn, 250*time.Millisecond)
	var delPtr, delKb bool
	for _, ev := range ev3 {
		if ev.objID == 1 && ev.opcode == 1 && len(ev.payload) >= 4 {
			switch binary.LittleEndian.Uint32(ev.payload[0:4]) {
			case 30:
				delPtr = true
			case 31:
				delKb = true
			}
		}
	}
	if !delPtr || !delKb {
		t.Fatalf("expected delete_id for released pointer(30) & keyboard(31), got ptr=%v kb=%v", delPtr, delKb)
	}

	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joinedLogs, "[WAYLAND_INPUT] first input event injected") {
		t.Fatalf("expected [WAYLAND_INPUT] first input log, got:\n%s", joinedLogs)
	}
}
