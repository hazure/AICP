//go:build windows

package runtime

import (
	"context"
	"errors"
)

var errDACIPCNotSupportedOnWindows = errors.New("unix SCM_RIGHTS DAC IPC is not supported on windows")

// FDMessageHandler processes a display control message along with any received SCM_RIGHTS FDs.
type FDMessageHandler func(ctx context.Context, msg DisplayControlMessage, fds []int) (*DisplayControlMessage, error)

// DACDisplayServer is a Windows stub for the Unix Domain Socket DAC display bridge.
type DACDisplayServer struct {
	id         string
	socketPath string
}

// StartDACDisplayServer returns an unsupported error on Windows.
func StartDACDisplayServer(
	_ context.Context,
	_ string,
	_ string,
	_ FDMessageHandler,
	_ func(error),
) (*DACDisplayServer, error) {
	return nil, errDACIPCNotSupportedOnWindows
}

// ID returns the bridge identifier.
func (s *DACDisplayServer) ID() string { return s.id }

// SocketPath returns the bound socket path.
func (s *DACDisplayServer) SocketPath() string { return s.socketPath }

// Close is a no-op on Windows.
func (s *DACDisplayServer) Close() error { return nil }

// BroadcastFrame is a no-op on Windows.
func (s *DACDisplayServer) BroadcastFrame(_ DisplayControlMessage, _ []int) int { return 0 }

// SendDisplayMessageWithFDs returns an unsupported error on Windows.
func SendDisplayMessageWithFDs(_ string, _ DisplayControlMessage, _ []int) (*DisplayControlMessage, error) {
	return nil, errDACIPCNotSupportedOnWindows
}

// DACDisplayConsumer is a Windows stub for the Unix Domain Socket DAC consumer.
type DACDisplayConsumer struct{}

// ConnectDACDisplayConsumer returns an unsupported error on Windows.
func ConnectDACDisplayConsumer(_, _ string) (*DACDisplayConsumer, error) {
	return nil, errDACIPCNotSupportedOnWindows
}

// ReceiveMessageWithFDs returns an unsupported error on Windows.
func (c *DACDisplayConsumer) ReceiveMessageWithFDs() (DisplayControlMessage, []int, error) {
	return DisplayControlMessage{}, nil, errDACIPCNotSupportedOnWindows
}

// Close is a no-op on Windows.
func (c *DACDisplayConsumer) Close() error { return nil }

// DACInputServer is a Windows stub for the Unix Domain Socket DAC input server.
type DACInputServer struct {
	socketPath string
}

// StartDACInputServer returns an unsupported error on Windows.
func StartDACInputServer(
	_ context.Context,
	_ string,
	_ *Registry,
	_ func(error),
) (*DACInputServer, error) {
	return nil, errDACIPCNotSupportedOnWindows
}

// SocketPath returns the bound input socket path.
func (s *DACInputServer) SocketPath() string { return s.socketPath }

// Close is a no-op on Windows.
func (s *DACInputServer) Close() error { return nil }

// SendInputEvent returns an unsupported error on Windows.
func SendInputEvent(_ string, _ InputEvent) error {
	return errDACIPCNotSupportedOnWindows
}
