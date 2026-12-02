package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// RuntimeBackend orchestrates a Wine runtime session (e.g. bionic-wine).
type RuntimeBackend interface {
	ID() string
	IsAvailable() bool
	Launch(ctx context.Context, cfg SessionConfig) (*LaunchResult, error)
}

// GpuProvider probes GPU capabilities and resolves Vulkan ICD configuration.
type GpuProvider interface {
	ID() string
	Probe(opts GpuProbeOptions) GpuProbeResult
}

// DisplayBridge manages the DAC display Unix socket control plane and FD passing.
type DisplayBridge interface {
	ID() string
	SocketPath() string
	Close() error
}

// InputSink receives validated normalized input events from the Android :game process.
type InputSink interface {
	ID() string
	HandleInput(ctx context.Context, event InputEvent) error
}

// Registry provides thread-safe dynamic registration and lookup for runtime capabilities.
type Registry struct {
	mu             sync.RWMutex
	backends       map[string]RuntimeBackend
	gpuProviders   map[string]GpuProvider
	displayBridges map[string]DisplayBridge
	inputSinks     map[string]InputSink
}

// NewRegistry creates an empty runtime capability registry.
func NewRegistry() *Registry {
	return &Registry{
		backends:       make(map[string]RuntimeBackend),
		gpuProviders:   make(map[string]GpuProvider),
		displayBridges: make(map[string]DisplayBridge),
		inputSinks:     make(map[string]InputSink),
	}
}

// RegisterBackend registers a RuntimeBackend under its unique ID.
func (r *Registry) RegisterBackend(b RuntimeBackend) error {
	if b == nil || b.ID() == "" {
		return errors.New("backend and backend ID must be non-empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.backends[b.ID()]; exists {
		return fmt.Errorf("backend %q already registered", b.ID())
	}
	r.backends[b.ID()] = b
	return nil
}

// UnregisterBackend removes a RuntimeBackend by ID.
func (r *Registry) UnregisterBackend(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.backends[id]; !exists {
		return false
	}
	delete(r.backends, id)
	return true
}

// GetBackend returns a registered RuntimeBackend by ID.
func (r *Registry) GetBackend(id string) (RuntimeBackend, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.backends[id]
	return b, ok
}

// ListBackends returns all registered RuntimeBackends sorted by ID.
func (r *Registry) ListBackends() []RuntimeBackend {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.backends))
	for k := range r.backends {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]RuntimeBackend, 0, len(keys))
	for _, k := range keys {
		out = append(out, r.backends[k])
	}
	return out
}

// RegisterGpuProvider registers a GpuProvider under its unique ID.
func (r *Registry) RegisterGpuProvider(p GpuProvider) error {
	if p == nil || p.ID() == "" {
		return errors.New("gpu provider and ID must be non-empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.gpuProviders[p.ID()]; exists {
		return fmt.Errorf("gpu provider %q already registered", p.ID())
	}
	r.gpuProviders[p.ID()] = p
	return nil
}

// UnregisterGpuProvider removes a GpuProvider by ID.
func (r *Registry) UnregisterGpuProvider(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.gpuProviders[id]; !exists {
		return false
	}
	delete(r.gpuProviders, id)
	return true
}

// GetGpuProvider returns a registered GpuProvider by ID.
func (r *Registry) GetGpuProvider(id string) (GpuProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.gpuProviders[id]
	return p, ok
}

// ListGpuProviders returns all registered GpuProviders sorted by ID.
func (r *Registry) ListGpuProviders() []GpuProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.gpuProviders))
	for k := range r.gpuProviders {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]GpuProvider, 0, len(keys))
	for _, k := range keys {
		out = append(out, r.gpuProviders[k])
	}
	return out
}

// RegisterDisplayBridge registers a DisplayBridge under its unique ID.
func (r *Registry) RegisterDisplayBridge(d DisplayBridge) error {
	if d == nil || d.ID() == "" {
		return errors.New("display bridge and ID must be non-empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.displayBridges[d.ID()]; exists {
		return fmt.Errorf("display bridge %q already registered", d.ID())
	}
	r.displayBridges[d.ID()] = d
	return nil
}

// UnregisterDisplayBridge removes a DisplayBridge by ID.
func (r *Registry) UnregisterDisplayBridge(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.displayBridges[id]; !exists {
		return false
	}
	delete(r.displayBridges, id)
	return true
}

// GetDisplayBridge returns a registered DisplayBridge by ID.
func (r *Registry) GetDisplayBridge(id string) (DisplayBridge, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.displayBridges[id]
	return d, ok
}

// ListDisplayBridges returns all registered DisplayBridges sorted by ID.
func (r *Registry) ListDisplayBridges() []DisplayBridge {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.displayBridges))
	for k := range r.displayBridges {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]DisplayBridge, 0, len(keys))
	for _, k := range keys {
		out = append(out, r.displayBridges[k])
	}
	return out
}

// RegisterInputSink registers an InputSink under its unique ID.
func (r *Registry) RegisterInputSink(s InputSink) error {
	if s == nil || s.ID() == "" {
		return errors.New("input sink and ID must be non-empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.inputSinks[s.ID()]; exists {
		return fmt.Errorf("input sink %q already registered", s.ID())
	}
	r.inputSinks[s.ID()] = s
	return nil
}

// UnregisterInputSink removes an InputSink by ID.
func (r *Registry) UnregisterInputSink(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.inputSinks[id]; !exists {
		return false
	}
	delete(r.inputSinks, id)
	return true
}

// GetInputSink returns a registered InputSink by ID.
func (r *Registry) GetInputSink(id string) (InputSink, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.inputSinks[id]
	return s, ok
}

// ListInputSinks returns all registered InputSinks sorted by ID.
func (r *Registry) ListInputSinks() []InputSink {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.inputSinks))
	for k := range r.inputSinks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]InputSink, 0, len(keys))
	for _, k := range keys {
		out = append(out, r.inputSinks[k])
	}
	return out
}
