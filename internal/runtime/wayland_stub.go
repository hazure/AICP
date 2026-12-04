//go:build !windows

package runtime

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultWaylandDisplayName is the default Wayland socket name exposed to Bionic Wine.
const DefaultWaylandDisplayName = "wayland-0"

// maxUnixSocketPathLen matches Linux's 108-byte sockaddr_un.sun_path limit minus NUL terminator.
const maxUnixSocketPathLen = 107

// WaylandButtonLeft is the Linux input event code for the primary mouse button (BTN_LEFT).
const WaylandButtonLeft uint32 = 0x110

// WaylandShmFrame describes a committed Wayland wl_shm buffer attached to a toplevel surface.
// FD is valid for the duration of the callback; callers must not close FD directly.
type WaylandShmFrame struct {
	FD     int
	Offset int32
	Width  int32
	Height int32
	Stride int32
	Format uint32
}

// FormatName returns the canonical pixel format name for Wayland wl_shm format codes.
func (f WaylandShmFrame) FormatName() string {
	switch f.Format {
	case 0:
		return "ARGB8888"
	case 1:
		return "XRGB8888"
	default:
		return fmt.Sprintf("UNKNOWN_%d", f.Format)
	}
}

// WaylandStub is a lightweight pure-Go headless Wayland compositor stub that satisfies
// winewayland.drv initialization (wl_display, wl_registry, wl_compositor, wl_subcompositor,
// wl_shm, wl_output, xdg_wm_base, xdg_surface, xdg_toplevel, wl_seat, wl_surface, wp_viewporter),
// preserves wl_shm_pool FDs for toplevel commit frame forwarding, and closes all FDs cleanly
// on pool/buffer destroy or client disconnect to prevent FD leaks.
type WaylandStub struct {
	runtimeDir string
	socketPath string
	width      int32
	height     int32
	listener   *net.UnixListener
	onErr      func(error)

	mu             sync.Mutex
	onLog          func(string)
	onShmFrame     func(WaylandShmFrame) error
	firstShmSent   bool
	firstInputSent bool
	nextClientID   uint64
	conns          map[*net.UnixConn]struct{}
	clients        map[*wlClientState]struct{}
	closed         bool
	closeOnce      sync.Once
	wg             sync.WaitGroup
}

type wlClientState struct {
	conn            *net.UnixConn
	writeMu         sync.Mutex
	serial          uint32
	pointerID       uint32
	keyboardID      uint32
	activeToplevel  uint32
	logicalW        int32
	logicalH        int32
	pointerEntered  bool
	keyboardEntered bool
}

func (c *wlClientState) nextSerialLocked() uint32 {
	c.serial++
	return c.serial
}

func (c *wlClientState) writeMsg(objID uint32, opcode uint16, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeWLMessage(c.conn, objID, opcode, payload)
}

func (c *wlClientState) writeMsgWithFD(objID uint32, opcode uint16, payload []byte, fd int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	totalSize := 8 + len(payload)
	if totalSize > 0xFFFF {
		return fmt.Errorf("wayland message too large: %d", totalSize)
	}
	frame := make([]byte, totalSize)
	binary.LittleEndian.PutUint32(frame[0:4], objID)
	binary.LittleEndian.PutUint32(frame[4:8], (uint32(totalSize)<<16)|uint32(opcode))
	copy(frame[8:], payload)
	oob := syscall.UnixRights(fd)
	_ = c.conn.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	_, _, err := c.conn.WriteMsgUnix(frame, oob, nil)
	return err
}

// StartWaylandStub creates runtimeDir (0700), binds a Unix SOCK_STREAM socket at
// `<runtimeDir>/<displayName>`, and serves headless Wayland clients until ctx is cancelled
// or Close is called.
func StartWaylandStub(ctx context.Context, runtimeDir, displayName string, width, height int, onErr func(error)) (*WaylandStub, error) {
	cleanedDir := strings.TrimSpace(runtimeDir)
	if cleanedDir == "" {
		return nil, errors.New("wayland runtimeDir is required")
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = DefaultWaylandDisplayName
	}
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 720
	}
	if err := os.MkdirAll(cleanedDir, 0o700); err != nil {
		return nil, fmt.Errorf("create wayland runtime dir: %w", err)
	}
	if err := os.Chmod(cleanedDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod wayland runtime dir 0700: %w", err)
	}
	sockPath := filepath.Join(cleanedDir, displayName)
	if len(sockPath) > maxUnixSocketPathLen {
		return nil, fmt.Errorf("wayland socket path exceeds unix sun_path limit (%d > %d): %s", len(sockPath), maxUnixSocketPathLen, sockPath)
	}
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale wayland socket: %w", err)
	}

	addr := &net.UnixAddr{Name: sockPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen wayland socket %s: %w", sockPath, err)
	}
	if chmodErr := os.Chmod(sockPath, 0o600); chmodErr != nil && onErr != nil {
		onErr(fmt.Errorf("chmod wayland socket 0600 %s: %w", sockPath, chmodErr))
	}

	stub := &WaylandStub{
		runtimeDir: cleanedDir,
		socketPath: sockPath,
		width:      int32(width),
		height:     int32(height),
		listener:   ln,
		onErr:      onErr,
		conns:      make(map[*net.UnixConn]struct{}),
		clients:    make(map[*wlClientState]struct{}),
	}

	stub.wg.Add(1)
	go stub.acceptLoop()

	if ctx != nil {
		go func() {
			<-ctx.Done()
			_ = stub.Close()
		}()
	}
	return stub, nil
}

// SocketPath returns the bound Unix socket path.
func (s *WaylandStub) SocketPath() string { return s.socketPath }

// SetLogger configures an optional diagnostic logger for client connection lifecycle events.
func (s *WaylandStub) SetLogger(fn func(string)) {
	s.mu.Lock()
	s.onLog = fn
	s.mu.Unlock()
}

// SetShmFrameHandler configures an optional callback invoked whenever a toplevel wl_surface
// commits a valid wl_shm buffer.
func (s *WaylandStub) SetShmFrameHandler(fn func(WaylandShmFrame) error) {
	s.mu.Lock()
	s.onShmFrame = fn
	s.mu.Unlock()
}

func (s *WaylandStub) logf(format string, args ...any) {
	s.mu.Lock()
	fn := s.onLog
	s.mu.Unlock()
	if fn != nil {
		fn(fmt.Sprintf(format, args...))
	}
}

// Close stops accepting new clients, closes all active client connections, and removes the socket.
func (s *WaylandStub) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		conns := make([]*net.UnixConn, 0, len(s.conns))
		for c := range s.conns {
			conns = append(conns, c)
		}
		s.conns = make(map[*net.UnixConn]struct{})
		s.mu.Unlock()

		for _, c := range conns {
			_ = c.Close()
		}
		if s.listener != nil {
			closeErr = s.listener.Close()
		}
		s.wg.Wait()
		if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) && closeErr == nil {
			closeErr = err
		}
	})
	return closeErr
}

func (s *WaylandStub) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return
			}
			if s.onErr != nil {
				s.onErr(fmt.Errorf("wayland accept: %w", err))
			}
			return
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.nextClientID++
		clientID := s.nextClientID
		s.conns[conn] = struct{}{}
		active := len(s.conns)
		s.mu.Unlock()

		s.logf("[WAYLAND_STUB] client connected (id=%d active=%d)", clientID, active)
		s.wg.Add(1)
		go s.serveClient(conn, clientID)
	}
}

type wlObjKind int

const (
	wlObjDisplay wlObjKind = iota + 1
	wlObjRegistry
	wlObjCompositor
	wlObjSubcompositor
	wlObjShm
	wlObjShmPool
	wlObjBuffer
	wlObjOutput
	wlObjXdgWmBase
	wlObjXdgSurface
	wlObjXdgToplevel
	wlObjXdgPopup
	wlObjXdgPositioner
	wlObjSeat
	wlObjPointer
	wlObjKeyboard
	wlObjTouch
	wlObjSurface
	wlObjSubsurface
	wlObjRegion
	wlObjCallback
	wlObjViewporter
	wlObjViewport
	wlObjUnknown
)

type wlShmPoolState struct {
	fd   int
	size int32
	refs int
}

func (p *wlShmPoolState) release() {
	if p == nil {
		return
	}
	p.refs--
	if p.refs <= 0 && p.fd >= 0 {
		_ = syscall.Close(p.fd)
		p.fd = -1
	}
}

func (p *wlShmPoolState) forceClose() {
	if p == nil {
		return
	}
	if p.fd >= 0 {
		_ = syscall.Close(p.fd)
		p.fd = -1
	}
	p.refs = 0
}

type wlObject struct {
	id               uint32
	kind             wlObjKind
	pendingBuffer    uint32
	pendingCallbacks []uint32
	targetSurface    uint32
	isToplevel       bool
	shmPool          *wlShmPoolState
	bufOffset        int32
	bufWidth         int32
	bufHeight        int32
	bufStride        int32
	bufFormat        uint32
}

type wlGlobalDef struct {
	name    uint32
	iface   string
	version uint32
	kind    wlObjKind
}

var defaultWaylandGlobals = []wlGlobalDef{
	{name: 1, iface: "wl_compositor", version: 4, kind: wlObjCompositor},
	{name: 2, iface: "wl_subcompositor", version: 1, kind: wlObjSubcompositor},
	{name: 3, iface: "wl_shm", version: 1, kind: wlObjShm},
	{name: 4, iface: "wl_output", version: 3, kind: wlObjOutput},
	{name: 5, iface: "xdg_wm_base", version: 2, kind: wlObjXdgWmBase},
	{name: 6, iface: "wl_seat", version: 5, kind: wlObjSeat},
	{name: 7, iface: "wp_viewporter", version: 1, kind: wlObjViewporter},
}

func (s *WaylandStub) serveClient(conn *net.UnixConn, clientID uint64) {
	defer s.wg.Done()
	client := &wlClientState{
		conn:     conn,
		serial:   1,
		logicalW: s.width,
		logicalH: s.height,
	}
	s.mu.Lock()
	s.clients[client] = struct{}{}
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		delete(s.clients, client)
		active := len(s.conns)
		s.mu.Unlock()
		_ = conn.Close()
		s.logf("[WAYLAND_STUB] client disconnected (id=%d active=%d)", clientID, active)
	}()

	objs := map[uint32]*wlObject{
		1: {id: 1, kind: wlObjDisplay},
	}
	openPools := make(map[*wlShmPoolState]struct{})
	var pendingFDs []int
	defer func() {
		for _, fd := range pendingFDs {
			if fd >= 0 {
				_ = syscall.Close(fd)
			}
		}
		for p := range openPools {
			p.forceClose()
		}
	}()

	nextSerial := func() uint32 {
		client.writeMu.Lock()
		defer client.writeMu.Unlock()
		return client.nextSerialLocked()
	}

	var rxBuf []byte
	tmp := make([]byte, 8192)
	oob := make([]byte, 2048)

	for {
		n, oobn, _, _, err := conn.ReadMsgUnix(tmp, oob)
		if oobn > 0 {
			pendingFDs = append(pendingFDs, parseReceivedControlFDs(oob[:oobn])...)
		}
		if n > 0 {
			rxBuf = append(rxBuf, tmp[:n]...)
			for len(rxBuf) >= 8 {
				objID := binary.LittleEndian.Uint32(rxBuf[0:4])
				word1 := binary.LittleEndian.Uint32(rxBuf[4:8])
				opcode := uint16(word1 & 0xFFFF)
				msgSize := int(word1 >> 16)
				if msgSize < 8 {
					return
				}
				if len(rxBuf) < msgSize {
					break
				}
				payload := rxBuf[8:msgSize]
				if handleErr := s.handleMessage(client, objs, openPools, &pendingFDs, objID, opcode, payload, nextSerial); handleErr != nil {
					if s.onErr != nil && !errors.Is(handleErr, io.EOF) && !errors.Is(handleErr, net.ErrClosed) {
						s.onErr(handleErr)
					}
					return
				}
				rxBuf = rxBuf[msgSize:]
			}
			// Any FDs not consumed by wl_shm.create_pool once all complete messages are drained
			// are closed immediately to guarantee zero FD leaks.
			if len(rxBuf) == 0 && len(pendingFDs) > 0 {
				for _, fd := range pendingFDs {
					if fd >= 0 {
						_ = syscall.Close(fd)
					}
				}
				pendingFDs = pendingFDs[:0]
			}
		} else if len(pendingFDs) > 0 {
			for _, fd := range pendingFDs {
				if fd >= 0 {
					_ = syscall.Close(fd)
				}
			}
			pendingFDs = pendingFDs[:0]
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return
			}
			return
		}
	}
}

func parseReceivedControlFDs(oob []byte) []int {
	scms, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var out []int
	for _, scm := range scms {
		fds, parseErr := syscall.ParseUnixRights(&scm)
		if parseErr != nil {
			continue
		}
		for _, fd := range fds {
			if fd >= 0 {
				syscall.CloseOnExec(fd)
				out = append(out, fd)
			}
		}
	}
	return out
}

func (s *WaylandStub) handleMessage(
	client *wlClientState,
	objs map[uint32]*wlObject,
	openPools map[*wlShmPoolState]struct{},
	pendingFDs *[]int,
	objID uint32,
	opcode uint16,
	payload []byte,
	nextSerial func() uint32,
) error {
	conn := client.conn
	_ = conn
	obj, exists := objs[objID]
	if !exists {
		return nil
	}

	switch obj.kind {
	case wlObjDisplay:
		switch opcode {
		case 0: // wl_display.sync(callback: new_id)
			if len(payload) < 4 {
				return nil
			}
			cbID := binary.LittleEndian.Uint32(payload[0:4])
			if err := client.writeMsg(cbID, 0, encodeUint32(0)); err != nil {
				return err
			}
			return client.writeMsg(1, 1, encodeUint32(cbID)) // wl_display.delete_id
		case 1: // wl_display.get_registry(registry: new_id)
			if len(payload) < 4 {
				return nil
			}
			regID := binary.LittleEndian.Uint32(payload[0:4])
			objs[regID] = &wlObject{id: regID, kind: wlObjRegistry}
			for _, g := range defaultWaylandGlobals {
				var p []byte
				p = appendUint32(p, g.name)
				p = appendWLString(p, g.iface)
				p = appendUint32(p, g.version)
				if err := client.writeMsg(regID, 0, p); err != nil { // wl_registry.global
					return err
				}
			}
		}

	case wlObjRegistry:
		if opcode == 0 { // wl_registry.bind(name: u32, iface: string, version: u32, id: new_id)
			name, iface, _, newID, ok := parseRegistryBind(payload)
			if !ok || newID == 0 {
				return nil
			}
			kind := resolveGlobalKind(name, iface)
			objs[newID] = &wlObject{id: newID, kind: kind}
			switch kind {
			case wlObjShm:
				// Broadcast ARGB8888 (0) and XRGB8888 (1)
				if err := client.writeMsg(newID, 0, encodeUint32(0)); err != nil {
					return err
				}
				return client.writeMsg(newID, 0, encodeUint32(1))
			case wlObjOutput:
				// wl_output.geometry(x, y, phys_w, phys_h, subpixel, make, model, transform)
				var geom []byte
				geom = appendUint32(geom, 0)
				geom = appendUint32(geom, 0)
				geom = appendUint32(geom, 140)
				geom = appendUint32(geom, 80)
				geom = appendUint32(geom, 0)
				geom = appendWLString(geom, "AICL")
				geom = appendWLString(geom, "DAC-Headless")
				geom = appendUint32(geom, 0)
				if err := client.writeMsg(newID, 0, geom); err != nil {
					return err
				}
				// wl_output.mode(flags=CURRENT|PREFERRED(3), width, height, refresh=60000 mHz)
				var mode []byte
				mode = appendUint32(mode, 3)
				mode = appendUint32(mode, uint32(s.width))
				mode = appendUint32(mode, uint32(s.height))
				mode = appendUint32(mode, 60000)
				if err := client.writeMsg(newID, 1, mode); err != nil {
					return err
				}
				// wl_output.scale(1) (opcode 3)
				if err := client.writeMsg(newID, 3, encodeUint32(1)); err != nil {
					return err
				}
				// wl_output.done() (opcode 2)
				return client.writeMsg(newID, 2, nil)
			case wlObjSeat:
				// wl_seat.capabilities(POINTER|KEYBOARD = 3) (opcode 0)
				if err := client.writeMsg(newID, 0, encodeUint32(3)); err != nil {
					return err
				}
				// wl_seat.name("seat0") (opcode 1)
				return client.writeMsg(newID, 1, appendWLString(nil, "seat0"))
			}
		}

	case wlObjCompositor:
		switch opcode {
		case 0: // create_surface(id: new_id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjSurface}
			}
		case 1: // create_region(id: new_id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjRegion}
			}
		}

	case wlObjSubcompositor:
		switch opcode {
		case 0: // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1: // get_subsurface(id: new_id, surface, parent)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjSubsurface}
			}
		}

	case wlObjShm:
		if opcode == 0 && len(payload) >= 8 { // create_pool(id: new_id, size: int32; fd via SCM_RIGHTS)
			id := binary.LittleEndian.Uint32(payload[0:4])
			size := int32(binary.LittleEndian.Uint32(payload[4:8]))
			fd := -1
			if len(*pendingFDs) > 0 {
				fd = (*pendingFDs)[0]
				*pendingFDs = (*pendingFDs)[1:]
			}
			pool := &wlShmPoolState{fd: fd, size: size, refs: 1}
			openPools[pool] = struct{}{}
			objs[id] = &wlObject{id: id, kind: wlObjShmPool, shmPool: pool}
		}

	case wlObjShmPool:
		switch opcode {
		case 0: // create_buffer(id: new_id, offset: i32, width: i32, height: i32, stride: i32, format: u32)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				var offset, width, height, stride int32
				var format uint32
				if len(payload) >= 24 {
					offset = int32(binary.LittleEndian.Uint32(payload[4:8]))
					width = int32(binary.LittleEndian.Uint32(payload[8:12]))
					height = int32(binary.LittleEndian.Uint32(payload[12:16]))
					stride = int32(binary.LittleEndian.Uint32(payload[16:20]))
					format = binary.LittleEndian.Uint32(payload[20:24])
				}
				if obj.shmPool != nil {
					obj.shmPool.refs++
				}
				objs[id] = &wlObject{
					id:        id,
					kind:      wlObjBuffer,
					shmPool:   obj.shmPool,
					bufOffset: offset,
					bufWidth:  width,
					bufHeight: height,
					bufStride: stride,
					bufFormat: format,
				}
			}
		case 1: // destroy
			if obj.shmPool != nil {
				obj.shmPool.release()
				if obj.shmPool.fd < 0 {
					delete(openPools, obj.shmPool)
				}
			}
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 2: // resize(size: int32)
			if len(payload) >= 4 && obj.shmPool != nil {
				obj.shmPool.size = int32(binary.LittleEndian.Uint32(payload[0:4]))
			}
		}

	case wlObjBuffer:
		if opcode == 0 { // destroy
			if obj.shmPool != nil {
				obj.shmPool.release()
				if obj.shmPool.fd < 0 {
					delete(openPools, obj.shmPool)
				}
			}
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		}

	case wlObjXdgWmBase:
		switch opcode {
		case 0: // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1: // create_positioner(id: new_id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjXdgPositioner}
			}
		case 2: // get_xdg_surface(id: new_id, surface: object)
			if len(payload) >= 8 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				surfID := binary.LittleEndian.Uint32(payload[4:8])
				objs[id] = &wlObject{id: id, kind: wlObjXdgSurface, targetSurface: surfID}
			}
		case 3: // pong(serial)
			return nil
		}

	case wlObjXdgSurface:
		switch opcode {
		case 0: // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1: // get_toplevel(id: new_id)
			if len(payload) < 4 {
				return nil
			}
			topID := binary.LittleEndian.Uint32(payload[0:4])
			objs[topID] = &wlObject{id: topID, kind: wlObjXdgToplevel, targetSurface: obj.targetSurface}
			if surfObj, ok := objs[obj.targetSurface]; ok && surfObj.kind == wlObjSurface {
				surfObj.isToplevel = true
			}
			client.writeMu.Lock()
			if client.activeToplevel != obj.targetSurface {
				client.activeToplevel = obj.targetSurface
				client.pointerEntered = false
				client.keyboardEntered = false
			}
			client.writeMu.Unlock()

			// xdg_toplevel.configure(width, height, states=[ACTIVATED(4)]) (opcode 0)
			var topCfg []byte
			topCfg = appendUint32(topCfg, uint32(s.width))
			topCfg = appendUint32(topCfg, uint32(s.height))
			topCfg = appendUint32(topCfg, 4) // array byte length = 4 (1 x uint32)
			topCfg = appendUint32(topCfg, 4) // XDG_TOPLEVEL_STATE_ACTIVATED = 4
			if err := client.writeMsg(topID, 0, topCfg); err != nil {
				return err
			}
			// xdg_surface.configure(serial) (opcode 0)
			return client.writeMsg(objID, 0, encodeUint32(nextSerial()))
		case 2: // get_popup(id: new_id, ...)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjXdgPopup}
			}
		case 4: // ack_configure(serial)
			return nil
		}

	case wlObjXdgToplevel, wlObjXdgPopup, wlObjXdgPositioner, wlObjSubsurface, wlObjRegion:
		if opcode == 0 { // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		}

	case wlObjViewporter:
		switch opcode {
		case 0: // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1: // get_viewport(id: new_id, surface: object)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjViewport}
			}
		}

	case wlObjViewport:
		switch opcode {
		case 0: // destroy
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1, 2: // set_source(x, y, width, height) / set_destination(width, height)
			return nil
		}

	case wlObjSeat:
		switch opcode {
		case 0: // get_pointer(id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjPointer}
				client.writeMu.Lock()
				client.pointerID = id
				client.pointerEntered = false
				client.writeMu.Unlock()
			}
		case 1: // get_keyboard(id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjKeyboard}
				client.writeMu.Lock()
				client.keyboardID = id
				client.keyboardEntered = false
				client.writeMu.Unlock()
				if err := sendKeyboardKeymap(client, id, s.runtimeDir); err != nil {
					return err
				}
				// wl_keyboard.repeat_info(rate=25, delay=600) (opcode 5)
				var rep []byte
				rep = appendUint32(rep, 25)
				rep = appendUint32(rep, 600)
				if err := client.writeMsg(id, 5, rep); err != nil {
					return err
				}
			}
		case 2: // get_touch(id)
			if len(payload) >= 4 {
				id := binary.LittleEndian.Uint32(payload[0:4])
				objs[id] = &wlObject{id: id, kind: wlObjTouch}
			}
		case 3: // release
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		}

	case wlObjPointer:
		if opcode == 1 { // release
			client.writeMu.Lock()
			if client.pointerID == objID {
				client.pointerID = 0
				client.pointerEntered = false
			}
			client.writeMu.Unlock()
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		}

	case wlObjKeyboard:
		if opcode == 0 { // release
			client.writeMu.Lock()
			if client.keyboardID == objID {
				client.keyboardID = 0
				client.keyboardEntered = false
			}
			client.writeMu.Unlock()
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		}

	case wlObjSurface:
		switch opcode {
		case 0: // destroy
			client.writeMu.Lock()
			if client.activeToplevel == objID {
				client.activeToplevel = 0
				client.pointerEntered = false
				client.keyboardEntered = false
			}
			client.writeMu.Unlock()
			delete(objs, objID)
			return client.writeMsg(1, 1, encodeUint32(objID))
		case 1: // attach(buffer: object, x: int32, y: int32)
			if len(payload) >= 4 {
				obj.pendingBuffer = binary.LittleEndian.Uint32(payload[0:4])
			}
		case 3: // frame(callback: new_id)
			if len(payload) >= 4 {
				cbID := binary.LittleEndian.Uint32(payload[0:4])
				obj.pendingCallbacks = append(obj.pendingCallbacks, cbID)
			}
		case 6: // commit()
			if obj.pendingBuffer != 0 {
				bufID := obj.pendingBuffer
				obj.pendingBuffer = 0
				if bufObj, ok := objs[bufID]; ok {
					if obj.isToplevel && bufObj.shmPool != nil && bufObj.shmPool.fd >= 0 &&
						bufObj.bufWidth > 0 && bufObj.bufHeight > 0 &&
						bufObj.bufStride >= bufObj.bufWidth*4 &&
						(bufObj.bufFormat == 0 || bufObj.bufFormat == 1) {
						client.writeMu.Lock()
						client.logicalW = bufObj.bufWidth
						client.logicalH = bufObj.bufHeight
						client.writeMu.Unlock()
						s.dispatchShmFrame(WaylandShmFrame{
							FD:     bufObj.shmPool.fd,
							Offset: bufObj.bufOffset,
							Width:  bufObj.bufWidth,
							Height: bufObj.bufHeight,
							Stride: bufObj.bufStride,
							Format: bufObj.bufFormat,
						})
					}
					if err := client.writeMsg(bufID, 0, nil); err != nil { // wl_buffer.release
						return err
					}
				}
			}
			if len(obj.pendingCallbacks) > 0 {
				nowMs := uint32(time.Now().UnixMilli())
				cbs := obj.pendingCallbacks
				obj.pendingCallbacks = nil
				for _, cbID := range cbs {
					if err := client.writeMsg(cbID, 0, encodeUint32(nowMs)); err != nil { // wl_callback.done
						return err
					}
					if err := client.writeMsg(1, 1, encodeUint32(cbID)); err != nil { // wl_display.delete_id
						return err
					}
				}
			}
		}
	}

	return nil
}

func (s *WaylandStub) dispatchShmFrame(frame WaylandShmFrame) {
	s.mu.Lock()
	handler := s.onShmFrame
	first := !s.firstShmSent
	if first {
		s.firstShmSent = true
	}
	s.mu.Unlock()

	if first {
		s.logf("[WAYLAND_SHM] first toplevel frame committed: %dx%d stride=%d offset=%d format=%s",
			frame.Width, frame.Height, frame.Stride, frame.Offset, frame.FormatName())
	}
	if handler != nil {
		if err := handler(frame); err != nil {
			s.logf("[WAYLAND_SHM][WARN] frame forward failed: %v", err)
		}
	}
}

const minimalEvdevUSXKBKeymap = `xkb_keymap {
xkb_keycodes "(unnamed)" {
    minimum = 8;
    maximum = 255;
    <ESC> = 9;
    <AE01> = 10; <AE02> = 11; <AE03> = 12; <AE04> = 13; <AE05> = 14;
    <AE06> = 15; <AE07> = 16; <AE08> = 17; <AE09> = 18; <AE10> = 19;
    <AE11> = 20; <AE12> = 21; <BKSP> = 22; <TAB> = 23;
    <AD01> = 24; <AD02> = 25; <AD03> = 26; <AD04> = 27; <AD05> = 28;
    <AD06> = 29; <AD07> = 30; <AD08> = 31; <AD09> = 32; <AD10> = 33;
    <AD11> = 34; <AD12> = 35; <RTRN> = 36; <LCTL> = 37;
    <AC01> = 38; <AC02> = 39; <AC03> = 40; <AC04> = 41; <AC05> = 42;
    <AC06> = 43; <AC07> = 44; <AC08> = 45; <AC09> = 46; <AC10> = 47;
    <AC11> = 48; <TLDE> = 49; <LFSH> = 50; <BKSL> = 51;
    <AB01> = 52; <AB02> = 53; <AB03> = 54; <AB04> = 55; <AB05> = 56;
    <AB06> = 57; <AB07> = 58; <AB08> = 59; <AB09> = 60; <AB10> = 61;
    <RTSH> = 62; <LALT> = 64; <SPCE> = 65;
    <FK01> = 67; <FK02> = 68; <FK03> = 69; <FK04> = 70; <FK05> = 71;
    <FK06> = 72; <FK07> = 73; <FK08> = 74; <FK09> = 75; <FK10> = 76;
    <FK11> = 95; <FK12> = 96; <RCTL> = 105; <RALT> = 108;
    <UP> = 111; <LEFT> = 113; <RGHT> = 114; <DOWN> = 116; <DELE> = 119;
};
xkb_types "(unnamed)" {
    virtual_modifiers NumLock,Alt,LevelThree;
    type "ONE_LEVEL" {
        modifiers= none;
        level_name[Level1]= "Any";
    };
    type "TWO_LEVEL" {
        modifiers= Shift;
        map[Shift]= Level2;
        level_name[Level1]= "Base";
        level_name[Level2]= "Shift";
    };
    type "ALPHABETIC" {
        modifiers= Shift+Lock;
        map[Shift]= Level2;
        map[Lock]= Level2;
        level_name[Level1]= "Base";
        level_name[Level2]= "Caps";
    };
};
xkb_compatibility "(unnamed)" {
    interpret.useModMapMods= AnyLevel;
    interpret.repeat= False;
    interpret Shift_L+AnyOf(all) { action= SetMods(modifiers=Shift,clearLocks); };
    interpret Shift_R+AnyOf(all) { action= SetMods(modifiers=Shift,clearLocks); };
    interpret Control_L+AnyOf(all) { action= SetMods(modifiers=Control,clearLocks); };
    interpret Control_R+AnyOf(all) { action= SetMods(modifiers=Control,clearLocks); };
    interpret Alt_L+AnyOf(all) { action= SetMods(modifiers=Mod1,clearLocks); };
    interpret Alt_R+AnyOf(all) { action= SetMods(modifiers=Mod1,clearLocks); };
    interpret Any+AnyOf(all) { action= SetMods(modifiers=modMapMods,clearLocks); };
};
xkb_symbols "(unnamed)" {
    key <ESC>  { [ Escape ] };
    key <AE01> { [ 1, exclam ] };
    key <AE02> { [ 2, at ] };
    key <AE03> { [ 3, numbersign ] };
    key <AE04> { [ 4, dollar ] };
    key <AE05> { [ 5, percent ] };
    key <AE06> { [ 6, asciicircum ] };
    key <AE07> { [ 7, ampersand ] };
    key <AE08> { [ 8, asterisk ] };
    key <AE09> { [ 9, parenleft ] };
    key <AE10> { [ 0, parenright ] };
    key <AE11> { [ minus, underscore ] };
    key <AE12> { [ equal, plus ] };
    key <BKSP> { [ BackSpace ] };
    key <TAB>  { [ Tab ] };
    key <AD01> { [ q, Q ] };
    key <AD02> { [ w, W ] };
    key <AD03> { [ e, E ] };
    key <AD04> { [ r, R ] };
    key <AD05> { [ t, T ] };
    key <AD06> { [ y, Y ] };
    key <AD07> { [ u, U ] };
    key <AD08> { [ i, I ] };
    key <AD09> { [ o, O ] };
    key <AD10> { [ p, P ] };
    key <AD11> { [ bracketleft, braceleft ] };
    key <AD12> { [ bracketright, braceright ] };
    key <RTRN> { [ Return ] };
    key <LCTL> { [ Control_L ] };
    key <AC01> { [ a, A ] };
    key <AC02> { [ s, S ] };
    key <AC03> { [ d, D ] };
    key <AC04> { [ f, F ] };
    key <AC05> { [ g, G ] };
    key <AC06> { [ h, H ] };
    key <AC07> { [ j, J ] };
    key <AC08> { [ k, K ] };
    key <AC09> { [ l, L ] };
    key <AC10> { [ semicolon, colon ] };
    key <AC11> { [ apostrophe, quotedbl ] };
    key <TLDE> { [ grave, asciitilde ] };
    key <LFSH> { [ Shift_L ] };
    key <BKSL> { [ backslash, bar ] };
    key <AB01> { [ z, Z ] };
    key <AB02> { [ x, X ] };
    key <AB03> { [ c, C ] };
    key <AB04> { [ v, V ] };
    key <AB05> { [ b, B ] };
    key <AB06> { [ n, N ] };
    key <AB07> { [ m, M ] };
    key <AB08> { [ comma, less ] };
    key <AB09> { [ period, greater ] };
    key <AB10> { [ slash, question ] };
    key <RTSH> { [ Shift_R ] };
    key <LALT> { [ Alt_L ] };
    key <SPCE> { [ space ] };
    key <FK01> { [ F1 ] };
    key <FK02> { [ F2 ] };
    key <FK03> { [ F3 ] };
    key <FK04> { [ F4 ] };
    key <FK05> { [ F5 ] };
    key <FK06> { [ F6 ] };
    key <FK07> { [ F7 ] };
    key <FK08> { [ F8 ] };
    key <FK09> { [ F9 ] };
    key <FK10> { [ F10 ] };
    key <FK11> { [ F11 ] };
    key <FK12> { [ F12 ] };
    key <RCTL> { [ Control_R ] };
    key <RALT> { [ Alt_R ] };
    key <UP>   { [ Up ] };
    key <LEFT> { [ Left ] };
    key <RGHT> { [ Right ] };
    key <DOWN> { [ Down ] };
    key <DELE> { [ Delete ] };
    modifier_map Shift { <LFSH>, <RTSH> };
    modifier_map Control { <LCTL>, <RCTL> };
    modifier_map Mod1 { <LALT>, <RALT> };
};
};
` + "\x00"

func sendKeyboardKeymap(client *wlClientState, keyboardID uint32, runtimeDir string) error {
	keymapPath := filepath.Join(runtimeDir, "keymap.xkb")
	data := []byte(minimalEvdevUSXKBKeymap)
	if err := os.WriteFile(keymapPath, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", keymapPath, err)
	}
	f, err := os.Open(keymapPath)
	if err != nil {
		return fmt.Errorf("open %s for wl_keyboard.keymap: %w", keymapPath, err)
	}
	defer func() { _ = f.Close() }()
	// wl_keyboard.keymap(format=1 [WL_KEYBOARD_KEYMAP_FORMAT_XKB_V1], fd=SCM_RIGHTS, size=len(data)) (opcode 0)
	var p []byte
	p = appendUint32(p, 1) // WL_KEYBOARD_KEYMAP_FORMAT_XKB_V1
	p = appendUint32(p, uint32(len(data)))
	return client.writeMsgWithFD(keyboardID, 0, p, int(f.Fd()))
}

// LogicalSize returns the active toplevel's logical width and height (defaulting to the stub's configured size).
func (s *WaylandStub) LogicalSize() (int, int) {
	s.mu.Lock()
	clients := make([]*wlClientState, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
	}
	defaultW := int(s.width)
	defaultH := int(s.height)
	s.mu.Unlock()

	for _, c := range clients {
		c.writeMu.Lock()
		hasTop := c.activeToplevel != 0
		w, h := int(c.logicalW), int(c.logicalH)
		c.writeMu.Unlock()
		if hasTop && w > 0 && h > 0 {
			return w, h
		}
	}
	return defaultW, defaultH
}

func (s *WaylandStub) snapshotClients() []*wlClientState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*wlClientState, 0, len(s.clients))
	for c := range s.clients {
		out = append(out, c)
	}
	return out
}

func (s *WaylandStub) noteFirstInput(desc string) {
	s.mu.Lock()
	first := !s.firstInputSent
	if first {
		s.firstInputSent = true
	}
	s.mu.Unlock()
	if first {
		s.logf("[WAYLAND_INPUT] first input event injected: %s", desc)
	}
}

func encodeWLFixed(v float64) uint32 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return uint32(int32(math.Round(v * 256.0)))
}

// InjectPointerMove sends wl_pointer.enter (if not yet entered), wl_pointer.motion, and wl_pointer.frame
// to every client with an active toplevel surface and bound wl_pointer.
func (s *WaylandStub) InjectPointerMove(x, y float64) error {
	fx := encodeWLFixed(x)
	fy := encodeWLFixed(y)
	nowMs := uint32(time.Now().UnixMilli())
	var firstErr error
	delivered := false

	for _, c := range s.snapshotClients() {
		c.writeMu.Lock()
		ptrID := c.pointerID
		surfID := c.activeToplevel
		if ptrID == 0 || surfID == 0 {
			c.writeMu.Unlock()
			continue
		}
		var err error
		if !c.pointerEntered {
			var enterP []byte
			enterP = appendUint32(enterP, c.nextSerialLocked())
			enterP = appendUint32(enterP, surfID)
			enterP = appendUint32(enterP, fx)
			enterP = appendUint32(enterP, fy)
			if err = writeWLMessage(c.conn, ptrID, 0, enterP); err == nil {
				c.pointerEntered = true
			}
		}
		if err == nil {
			var motP []byte
			motP = appendUint32(motP, nowMs)
			motP = appendUint32(motP, fx)
			motP = appendUint32(motP, fy)
			err = writeWLMessage(c.conn, ptrID, 2, motP)
		}
		if err == nil {
			err = writeWLMessage(c.conn, ptrID, 5, nil) // wl_pointer.frame
		}
		c.writeMu.Unlock()
		if err != nil {
			s.logf("[WAYLAND_INPUT][WARN] pointer move failed: %v", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			delivered = true
		}
	}
	if delivered {
		s.noteFirstInput(fmt.Sprintf("pointer_move(%.1f,%.1f)", x, y))
	}
	return firstErr
}

// InjectPointerButton sends wl_pointer.enter (if needed), wl_pointer.motion, wl_pointer.button,
// and wl_pointer.frame to every client with an active toplevel surface and bound wl_pointer.
func (s *WaylandStub) InjectPointerButton(button uint32, pressed bool, x, y float64) error {
	if button == 0 {
		button = WaylandButtonLeft
	}
	fx := encodeWLFixed(x)
	fy := encodeWLFixed(y)
	nowMs := uint32(time.Now().UnixMilli())
	var state uint32
	if pressed {
		state = 1
	}
	var firstErr error
	delivered := false

	for _, c := range s.snapshotClients() {
		c.writeMu.Lock()
		ptrID := c.pointerID
		surfID := c.activeToplevel
		if ptrID == 0 || surfID == 0 {
			c.writeMu.Unlock()
			continue
		}
		var err error
		if !c.pointerEntered {
			var enterP []byte
			enterP = appendUint32(enterP, c.nextSerialLocked())
			enterP = appendUint32(enterP, surfID)
			enterP = appendUint32(enterP, fx)
			enterP = appendUint32(enterP, fy)
			if err = writeWLMessage(c.conn, ptrID, 0, enterP); err == nil {
				c.pointerEntered = true
			}
		}
		if err == nil {
			var motP []byte
			motP = appendUint32(motP, nowMs)
			motP = appendUint32(motP, fx)
			motP = appendUint32(motP, fy)
			err = writeWLMessage(c.conn, ptrID, 2, motP)
		}
		if err == nil {
			var btnP []byte
			btnP = appendUint32(btnP, c.nextSerialLocked())
			btnP = appendUint32(btnP, nowMs)
			btnP = appendUint32(btnP, button)
			btnP = appendUint32(btnP, state)
			err = writeWLMessage(c.conn, ptrID, 3, btnP)
		}
		if err == nil {
			err = writeWLMessage(c.conn, ptrID, 5, nil) // wl_pointer.frame
		}
		c.writeMu.Unlock()
		if err != nil {
			s.logf("[WAYLAND_INPUT][WARN] pointer button failed: %v", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			delivered = true
		}
	}
	if delivered {
		s.noteFirstInput(fmt.Sprintf("pointer_button(0x%x pressed=%v %.1f,%.1f)", button, pressed, x, y))
	}
	return firstErr
}

// InjectKey sends wl_keyboard.enter (if needed), wl_keyboard.key, and wl_keyboard.modifiers
// to every client with an active toplevel surface and bound wl_keyboard.
func (s *WaylandStub) InjectKey(evdevKey uint32, pressed bool) error {
	if evdevKey == 0 {
		return nil
	}
	nowMs := uint32(time.Now().UnixMilli())
	var state uint32
	if pressed {
		state = 1
	}
	var firstErr error
	delivered := false

	for _, c := range s.snapshotClients() {
		c.writeMu.Lock()
		kbID := c.keyboardID
		surfID := c.activeToplevel
		if kbID == 0 || surfID == 0 {
			c.writeMu.Unlock()
			continue
		}
		var err error
		if !c.keyboardEntered {
			var enterP []byte
			enterP = appendUint32(enterP, c.nextSerialLocked())
			enterP = appendUint32(enterP, surfID)
			enterP = appendUint32(enterP, 0) // empty keys array length = 0
			if err = writeWLMessage(c.conn, kbID, 1, enterP); err == nil {
				c.keyboardEntered = true
			}
		}
		if err == nil {
			var keyP []byte
			keyP = appendUint32(keyP, c.nextSerialLocked())
			keyP = appendUint32(keyP, nowMs)
			keyP = appendUint32(keyP, evdevKey)
			keyP = appendUint32(keyP, state)
			err = writeWLMessage(c.conn, kbID, 3, keyP)
		}
		if err == nil {
			var modP []byte
			modP = appendUint32(modP, c.nextSerialLocked())
			modP = appendUint32(modP, 0)
			modP = appendUint32(modP, 0)
			modP = appendUint32(modP, 0)
			modP = appendUint32(modP, 0)
			err = writeWLMessage(c.conn, kbID, 4, modP)
		}
		c.writeMu.Unlock()
		if err != nil {
			s.logf("[WAYLAND_INPUT][WARN] keyboard inject failed: %v", err)
			if firstErr == nil {
				firstErr = err
			}
		} else {
			delivered = true
		}
	}
	if delivered {
		s.noteFirstInput(fmt.Sprintf("key(evdev=%d pressed=%v)", evdevKey, pressed))
	}
	return firstErr
}

func resolveGlobalKind(name uint32, iface string) wlObjKind {
	for _, g := range defaultWaylandGlobals {
		if g.iface == iface || (iface == "" && g.name == name) {
			return g.kind
		}
	}
	return wlObjUnknown
}

func parseRegistryBind(payload []byte) (name uint32, iface string, version uint32, newID uint32, ok bool) {
	if len(payload) < 16 {
		return 0, "", 0, 0, false
	}
	name = binary.LittleEndian.Uint32(payload[0:4])
	strLen := int(binary.LittleEndian.Uint32(payload[4:8]))
	if strLen <= 0 || strLen > 256 {
		return 0, "", 0, 0, false
	}
	padded := (strLen + 3) &^ 3
	off := 8 + padded
	if len(payload) < off+8 {
		return 0, "", 0, 0, false
	}
	rawStr := payload[8 : 8+strLen]
	if len(rawStr) > 0 && rawStr[len(rawStr)-1] == 0 {
		rawStr = rawStr[:len(rawStr)-1]
	}
	iface = string(rawStr)
	version = binary.LittleEndian.Uint32(payload[off : off+4])
	newID = binary.LittleEndian.Uint32(payload[off+4 : off+8])
	return name, iface, version, newID, true
}

func writeWLMessage(conn *net.UnixConn, objID uint32, opcode uint16, payload []byte) error {
	totalSize := 8 + len(payload)
	if totalSize > 0xFFFF {
		return fmt.Errorf("wayland message too large: %d", totalSize)
	}
	frame := make([]byte, totalSize)
	binary.LittleEndian.PutUint32(frame[0:4], objID)
	binary.LittleEndian.PutUint32(frame[4:8], (uint32(totalSize)<<16)|uint32(opcode))
	copy(frame[8:], payload)
	_ = conn.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	_, err := conn.Write(frame)
	return err
}

func encodeUint32(v uint32) []byte {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	return b[:]
}

func appendUint32(dst []byte, v uint32) []byte {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	return append(dst, b[:]...)
}

func appendWLString(dst []byte, s string) []byte {
	strLen := len(s) + 1 // NUL-terminated
	dst = appendUint32(dst, uint32(strLen))
	dst = append(dst, s...)
	dst = append(dst, 0)
	for len(dst)%4 != 0 {
		dst = append(dst, 0)
	}
	return dst
}
