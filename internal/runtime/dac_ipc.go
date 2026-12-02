package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// FDMessageHandler processes a display control message along with any received SCM_RIGHTS FDs.
type FDMessageHandler func(ctx context.Context, msg DisplayControlMessage, fds []int) (*DisplayControlMessage, error)

// DACDisplayServer implements DisplayBridge over a Unix Domain Socket supporting SCM_RIGHTS FD passing
// and zero-copy Producer -> Consumer FD relay.
type DACDisplayServer struct {
	id         string
	socketPath string
	listener   *net.UnixListener
	handler    FDMessageHandler
	onError    func(error)

	mu        sync.Mutex
	closed    bool
	consumers map[*net.UnixConn]struct{}
	wg        sync.WaitGroup
}

// StartDACDisplayServer binds a Unix Domain Socket at socketPath and serves display control messages.
func StartDACDisplayServer(
	ctx context.Context,
	id string,
	socketPath string,
	handler FDMessageHandler,
	onError func(error),
) (*DACDisplayServer, error) {
	if strings.TrimSpace(socketPath) == "" {
		return nil, errors.New("display socket path is required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		return nil, fmt.Errorf("create display socket dir: %w", err)
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale display socket: %w", err)
	}
	addr := &net.UnixAddr{Name: socketPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, fmt.Errorf("listen display unix socket: %w", err)
	}
	if id == "" {
		id = "dac-display"
	}
	srv := &DACDisplayServer{
		id:         id,
		socketPath: socketPath,
		listener:   ln,
		handler:    handler,
		onError:    onError,
		consumers:  make(map[*net.UnixConn]struct{}),
	}

	srv.wg.Add(1)
	go srv.acceptLoop(ctx)

	go func() {
		<-ctx.Done()
		if closeErr := srv.Close(); closeErr != nil && srv.onError != nil {
			srv.onError(closeErr)
		}
	}()

	return srv, nil
}

// ID returns the bridge identifier.
func (s *DACDisplayServer) ID() string { return s.id }

// SocketPath returns the bound Unix socket path.
func (s *DACDisplayServer) SocketPath() string { return s.socketPath }

// Close stops accepting new connections, waits for active handlers, and removes the socket file.
func (s *DACDisplayServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.listener
	consumers := make([]*net.UnixConn, 0, len(s.consumers))
	for c := range s.consumers {
		consumers = append(consumers, c)
		delete(s.consumers, c)
	}
	s.mu.Unlock()

	var errs []error
	for _, c := range consumers {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	s.wg.Wait()
	if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *DACDisplayServer) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			if s.onError != nil {
				s.onError(fmt.Errorf("display accept error: %w", err))
			}
			return
		}
		s.wg.Add(1)
		go func(c *net.UnixConn) {
			defer s.wg.Done()
			s.serveConn(ctx, c)
		}(conn)
	}
}

func (s *DACDisplayServer) serveConn(ctx context.Context, conn *net.UnixConn) {
	defer func() {
		s.unregisterConsumer(conn)
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) && s.onError != nil {
			s.onError(err)
		}
	}()

	buf := make([]byte, 16*1024)
	oob := make([]byte, syscall.CmsgSpace(8*4))
	for {
		n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			if s.onError != nil {
				s.onError(fmt.Errorf("display readmsg: %w", err))
			}
			return
		}
		if n == 0 {
			continue
		}

		var fds []int
		if oobn > 0 {
			msgs, parseErr := syscall.ParseSocketControlMessage(oob[:oobn])
			if parseErr != nil {
				s.writeControlResponse(conn, DisplayControlMessage{
					Type:    DisplayMsgError,
					Message: parseErr.Error(),
				})
				continue
			}
			for _, m := range msgs {
				parsedFDs, fdErr := syscall.ParseUnixRights(&m)
				if fdErr == nil && len(parsedFDs) > 0 {
					fds = append(fds, parsedFDs...)
				}
			}
		}

		var ctrlMsg DisplayControlMessage
		if unmarshalErr := json.Unmarshal(buf[:n], &ctrlMsg); unmarshalErr != nil {
			closeReceivedFDs(fds)
			s.writeControlResponse(conn, DisplayControlMessage{
				Type:    DisplayMsgError,
				Message: fmt.Sprintf("invalid json: %v", unmarshalErr),
			})
			continue
		}
		if len(fds) > 0 {
			ctrlMsg.HasFD = true
		}

		if ctrlMsg.Type == DisplayMsgConsumerSubscribe {
			closeReceivedFDs(fds)
			s.registerConsumer(conn)
			s.writeControlResponse(conn, DisplayControlMessage{
				Type:      DisplayMsgAck,
				SessionID: ctrlMsg.SessionID,
				Message:   "consumer subscribed",
			})
			continue
		}

		var resp *DisplayControlMessage
		if s.handler != nil {
			var handleErr error
			resp, handleErr = s.handler(ctx, ctrlMsg, fds)
			if handleErr != nil {
				closeReceivedFDs(fds)
				s.writeControlResponse(conn, DisplayControlMessage{
					Type:      DisplayMsgError,
					SessionID: ctrlMsg.SessionID,
					Message:   handleErr.Error(),
				})
				continue
			}
		} else {
			relayed := s.relayToConsumers(ctrlMsg, fds)
			closeReceivedFDs(fds)
			msgText := "relayed"
			if relayed == 0 && len(fds) > 0 {
				msgText = "no consumer connected; unclaimed FDs closed"
			}
			resp = &DisplayControlMessage{
				Type:      DisplayMsgAck,
				SessionID: ctrlMsg.SessionID,
				HasFD:     len(fds) > 0,
				Message:   msgText,
			}
		}

		if resp != nil {
			s.writeControlResponse(conn, *resp)
		}
	}
}

func (s *DACDisplayServer) registerConsumer(conn *net.UnixConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.consumers[conn] = struct{}{}
	}
}

func (s *DACDisplayServer) unregisterConsumer(conn *net.UnixConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.consumers, conn)
}

func (s *DACDisplayServer) relayToConsumers(msg DisplayControlMessage, fds []int) int {
	s.mu.Lock()
	targets := make([]*net.UnixConn, 0, len(s.consumers))
	for c := range s.consumers {
		targets = append(targets, c)
	}
	s.mu.Unlock()

	if len(targets) == 0 {
		if len(fds) > 0 && s.onError != nil {
			s.onError(fmt.Errorf("no DAC display consumer connected; closing %d unclaimed FD(s)", len(fds)))
		}
		return 0
	}

	raw, err := json.Marshal(msg)
	if err != nil {
		if s.onError != nil {
			s.onError(fmt.Errorf("marshal relay display msg: %w", err))
		}
		return 0
	}
	raw = append(raw, '\n')
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}

	relayed := 0
	for _, c := range targets {
		if _, _, writeErr := c.WriteMsgUnix(raw, oob, nil); writeErr != nil {
			if s.onError != nil {
				s.onError(fmt.Errorf("relay to consumer failed: %w", writeErr))
			}
			s.mu.Lock()
			delete(s.consumers, c)
			s.mu.Unlock()
			_ = c.Close()
			continue
		}
		relayed++
	}
	return relayed
}

func (s *DACDisplayServer) writeControlResponse(conn *net.UnixConn, msg DisplayControlMessage) {
	raw, err := json.Marshal(msg)
	if err != nil {
		if s.onError != nil {
			s.onError(err)
		}
		return
	}
	raw = append(raw, '\n')
	if _, _, err := conn.WriteMsgUnix(raw, nil, nil); err != nil && s.onError != nil {
		s.onError(err)
	}
}

func closeReceivedFDs(fds []int) {
	for _, fd := range fds {
		if fd >= 0 {
			_ = syscall.Close(fd)
		}
	}
}

// SendDisplayMessageWithFDs sends a DisplayControlMessage and optional SCM_RIGHTS FDs to socketPath,
// returning the decoded server response.
func SendDisplayMessageWithFDs(socketPath string, msg DisplayControlMessage, fds []int) (*DisplayControlMessage, error) {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("dial display socket: %w", err)
	}
	defer func() {
		_ = conn.Close()
	}()

	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("marshal display msg: %w", err)
	}
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := conn.WriteMsgUnix(payload, oob, nil); err != nil {
		return nil, fmt.Errorf("write display msg: %w", err)
	}

	respBuf := make([]byte, 8*1024)
	n, _, _, _, err := conn.ReadMsgUnix(respBuf, nil)
	if err != nil {
		return nil, fmt.Errorf("read display ack: %w", err)
	}
	var resp DisplayControlMessage
	if err := json.Unmarshal(respBuf[:n], &resp); err != nil {
		return nil, fmt.Errorf("decode display ack: %w", err)
	}
	return &resp, nil
}

// DACDisplayConsumer connects to DACDisplayServer as a zero-copy SCM_RIGHTS frame consumer.
type DACDisplayConsumer struct {
	conn *net.UnixConn
}

// ConnectDACDisplayConsumer dials socketPath and subscribes to relayed display messages + FDs.
func ConnectDACDisplayConsumer(socketPath, sessionID string) (*DACDisplayConsumer, error) {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("dial display consumer socket: %w", err)
	}
	sub := DisplayControlMessage{
		Type:      DisplayMsgConsumerSubscribe,
		SessionID: sessionID,
	}
	payload, err := json.Marshal(sub)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if _, _, err := conn.WriteMsgUnix(payload, nil, nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("send consumer subscribe: %w", err)
	}
	ackBuf := make([]byte, 4096)
	n, _, _, _, err := conn.ReadMsgUnix(ackBuf, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read consumer subscribe ack: %w", err)
	}
	var ack DisplayControlMessage
	if err := json.Unmarshal(ackBuf[:n], &ack); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("decode consumer subscribe ack: %w", err)
	}
	if ack.Type != DisplayMsgAck {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected consumer subscribe response: %+v", ack)
	}
	return &DACDisplayConsumer{conn: conn}, nil
}

// ReceiveMessageWithFDs blocks until a relayed DisplayControlMessage (+ optional SCM_RIGHTS FDs) arrives.
func (c *DACDisplayConsumer) ReceiveMessageWithFDs() (DisplayControlMessage, []int, error) {
	buf := make([]byte, 16*1024)
	oob := make([]byte, syscall.CmsgSpace(8*4))
	n, oobn, _, _, err := c.conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return DisplayControlMessage{}, nil, err
	}
	var fds []int
	if oobn > 0 {
		msgs, parseErr := syscall.ParseSocketControlMessage(oob[:oobn])
		if parseErr != nil {
			return DisplayControlMessage{}, nil, parseErr
		}
		for _, m := range msgs {
			parsedFDs, fdErr := syscall.ParseUnixRights(&m)
			if fdErr == nil && len(parsedFDs) > 0 {
				fds = append(fds, parsedFDs...)
			}
		}
	}
	var msg DisplayControlMessage
	if err := json.Unmarshal(bytesTrimSpace(buf[:n]), &msg); err != nil {
		closeReceivedFDs(fds)
		return DisplayControlMessage{}, nil, err
	}
	if len(fds) > 0 {
		msg.HasFD = true
	}
	return msg, fds, nil
}

// Close closes the consumer Unix socket connection.
func (c *DACDisplayConsumer) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// DACInputServer receives NDJSON InputEvent messages over a Unix Domain Socket and forwards
// validated events to registered InputSinks.
type DACInputServer struct {
	socketPath string
	listener   *net.UnixListener
	registry   *Registry
	onError    func(error)

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// StartDACInputServer binds a Unix Domain Socket at socketPath for Android :game input events.
func StartDACInputServer(
	ctx context.Context,
	socketPath string,
	registry *Registry,
	onError func(error),
) (*DACInputServer, error) {
	if strings.TrimSpace(socketPath) == "" {
		return nil, errors.New("input socket path is required")
	}
	if registry == nil {
		return nil, errors.New("registry is required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o755); err != nil {
		return nil, fmt.Errorf("create input socket dir: %w", err)
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale input socket: %w", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen input unix socket: %w", err)
	}
	srv := &DACInputServer{
		socketPath: socketPath,
		listener:   ln,
		registry:   registry,
		onError:    onError,
	}

	srv.wg.Add(1)
	go srv.acceptLoop(ctx)

	go func() {
		<-ctx.Done()
		if closeErr := srv.Close(); closeErr != nil && srv.onError != nil {
			srv.onError(closeErr)
		}
	}()

	return srv, nil
}

// SocketPath returns the bound input socket path.
func (s *DACInputServer) SocketPath() string { return s.socketPath }

// Close shuts down the input server and removes its socket file.
func (s *DACInputServer) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.listener
	s.mu.Unlock()

	var errs []error
	if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	s.wg.Wait()
	if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *DACInputServer) acceptLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			if s.onError != nil {
				s.onError(fmt.Errorf("input accept error: %w", err))
			}
			return
		}
		s.wg.Add(1)
		go func(c *net.UnixConn) {
			defer s.wg.Done()
			s.serveConn(ctx, c)
		}(conn)
	}
}

func (s *DACInputServer) serveConn(ctx context.Context, conn *net.UnixConn) {
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) && s.onError != nil {
			s.onError(err)
		}
	}()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev InputEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			s.writeInputAck(conn, false, err.Error())
			continue
		}
		if err := ev.Validate(); err != nil {
			s.writeInputAck(conn, false, err.Error())
			continue
		}

		sinks := s.registry.ListInputSinks()
		var dispatchErr error
		for _, sink := range sinks {
			if err := sink.HandleInput(ctx, ev); err != nil {
				dispatchErr = err
				break
			}
		}
		if dispatchErr != nil {
			s.writeInputAck(conn, false, dispatchErr.Error())
			continue
		}
		s.writeInputAck(conn, true, "")
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, net.ErrClosed) && s.onError != nil {
		s.onError(err)
	}
}

type inputAck struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *DACInputServer) writeInputAck(conn *net.UnixConn, ok bool, errMsg string) {
	raw, err := json.Marshal(inputAck{OK: ok, Error: errMsg})
	if err != nil {
		if s.onError != nil {
			s.onError(err)
		}
		return
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil && s.onError != nil {
		s.onError(err)
	}
}

// SendInputEvent sends a single InputEvent over a Unix Domain Socket and checks the server ack.
func SendInputEvent(socketPath string, ev InputEvent) error {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return fmt.Errorf("dial input socket: %w", err)
	}
	defer func() {
		_ = conn.Close()
	}()

	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal input event: %w", err)
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil {
		return fmt.Errorf("write input event: %w", err)
	}

	reader := bufio.NewReader(conn)
	ackLine, err := reader.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read input ack: %w", err)
	}
	var ack inputAck
	if err := json.Unmarshal(ackLine, &ack); err != nil {
		return fmt.Errorf("decode input ack: %w", err)
	}
	if !ack.OK {
		return fmt.Errorf("input rejected: %s", ack.Error)
	}
	return nil
}
