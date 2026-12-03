//go:build windows

package runtime

import (
	"context"
	"errors"
)

// DefaultWaylandDisplayName is the default Wayland socket name exposed to Bionic Wine.
const DefaultWaylandDisplayName = "wayland-0"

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

// Close is a no-op on Windows hosts.
func (s *WaylandStub) Close() error { return nil }
