//go:build windows

package runtime

import (
	"context"
	"errors"
)

// DefaultWaylandDisplayName is the default Wayland socket name exposed to Bionic Wine.
const DefaultWaylandDisplayName = "wayland-0"

// WaylandShmFrame describes a committed Wayland wl_shm buffer (unused on Windows).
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
		return "UNKNOWN"
	}
}

// WaylandStub is a no-op stub on Windows hosts (Wayland stub runs on Android/Linux).
type WaylandStub struct{}

// StartWaylandStub is unsupported on Windows hosts.
func StartWaylandStub(_ context.Context, _, _ string, _, _ int, _ func(error)) (*WaylandStub, error) {
	return nil, errors.New("wayland stub is not supported on windows")
}

// SocketPath returns an empty string on Windows hosts.
func (s *WaylandStub) SocketPath() string { return "" }

// SetLogger is a no-op on Windows hosts.
func (s *WaylandStub) SetLogger(_ func(string)) {}

// SetShmFrameHandler is a no-op on Windows hosts.
func (s *WaylandStub) SetShmFrameHandler(_ func(WaylandShmFrame) error) {}

// Close is a no-op on Windows hosts.
func (s *WaylandStub) Close() error { return nil }
