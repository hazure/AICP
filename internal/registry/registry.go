// Package registry provides a thread-safe dynamic capability registry where modules
// can register, unregister, toggle availability, and resolve with graceful degradation.
package registry

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ErrModuleNotFound indicates an operation targeted an unregistered module ID.
var ErrModuleNotFound = errors.New("module not found")

// ErrInvalidModule indicates a nil or malformed module registration attempt.
var ErrInvalidModule = errors.New("invalid module")

// Capability defines the pluggable runtime unit managed by Registry.
type Capability interface {
	ID() string
	Name() string
	Description() string
	CapabilityType() string
	Priority() int
	IsAvailable(ctx context.Context) (bool, error)
	OnRegister(ctx context.Context) error
	OnUnregister(ctx context.Context) error
}

// ModuleStatus describes the current runtime state of a registered capability.
type ModuleStatus struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	CapabilityType string            `json:"capabilityType"`
	Version        string            `json:"version,omitempty"`
	Priority       int               `json:"priority"`
	Enabled        bool              `json:"enabled"`
	Available      bool              `json:"available"`
	Dependencies   []string          `json:"dependencies,omitempty"`
	Source         string            `json:"source,omitempty"`
	ProbeError     string            `json:"probeError,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// MetadataProvider is an optional interface modules may implement to expose diagnostic metadata.
type MetadataProvider interface {
	Metadata() map[string]string
}

// VersionProvider is an optional interface modules may implement to expose semantic version info.
type VersionProvider interface {
	Version() string
}

// DependencyProvider is an optional interface modules may implement to declare module dependencies.
type DependencyProvider interface {
	Dependencies() []string
}

// SourceProvider is an optional interface modules may implement to report loading source ("builtin", config path, etc.).
type SourceProvider interface {
	Source() string
}

// DisabledStore persists the set of disabled module IDs across runs.
type DisabledStore interface {
	Load() (map[string]bool, error)
	Save(disabled map[string]bool) error
}

// MemoryDisabledStore keeps disabled module IDs in memory.
type MemoryDisabledStore struct {
	mu       sync.RWMutex
	disabled map[string]bool
}

// NewMemoryDisabledStore initializes an in-memory disabled store with optional pre-disabled IDs.
func NewMemoryDisabledStore(initialIDs ...string) *MemoryDisabledStore {
	m := make(map[string]bool, len(initialIDs))
	for _, id := range initialIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			m[trimmed] = true
		}
	}
	return &MemoryDisabledStore{disabled: m}
}

// Load returns a copy of the disabled module ID set.
func (s *MemoryDisabledStore) Load() (map[string]bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]bool, len(s.disabled))
	for k, v := range s.disabled {
		if v {
			out[k] = true
		}
	}
	return out, nil
}

// Save replaces the in-memory disabled module ID set.
func (s *MemoryDisabledStore) Save(disabled map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]bool, len(disabled))
	for k, v := range disabled {
		if v && strings.TrimSpace(k) != "" {
			next[k] = true
		}
	}
	s.disabled = next
	return nil
}

// FileDisabledStore persists disabled module IDs line-by-line via atomic file replacement.
type FileDisabledStore struct {
	path string
}

// NewFileDisabledStore creates a file-backed disabled module store at the resolved path.
func NewFileDisabledStore(path string) (*FileDisabledStore, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, fmt.Errorf("disabled module store path is empty")
	}
	return &FileDisabledStore{path: trimmed}, nil
}

// Load reads disabled module IDs from disk; returns an empty map if the file does not exist yet.
func (s *FileDisabledStore) Load() (disabled map[string]bool, err error) {
	f, err := os.Open(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]bool{}, nil
		}
		return nil, fmt.Errorf("open disabled modules file %q: %w", s.path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close disabled modules file %q: %w", s.path, closeErr)
		}
	}()

	disabled = make(map[string]bool)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		disabled[line] = true
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return nil, fmt.Errorf("scan disabled modules file %q: %w", s.path, scanErr)
	}
	return disabled, nil
}

// Save atomically persists disabled module IDs to disk using a same-directory temp file.
func (s *FileDisabledStore) Save(disabled map[string]bool) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create disabled store dir %q: %w", dir, err)
	}

	keys := make([]string, 0, len(disabled))
	for k, v := range disabled {
		if v && strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(s.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file for %q: %w", s.path, err)
	}
	tmpPath := tmp.Name()

	content := strings.Join(keys, "\n")
	if content != "" {
		content += "\n"
	}
	if _, writeErr := tmp.WriteString(content); writeErr != nil {
		return fmt.Errorf("write temp disabled store %q: %w", tmpPath, errors.Join(writeErr, tmp.Close(), os.Remove(tmpPath)))
	}
	if syncErr := tmp.Sync(); syncErr != nil {
		return fmt.Errorf("sync temp disabled store %q: %w", tmpPath, errors.Join(syncErr, tmp.Close(), os.Remove(tmpPath)))
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return fmt.Errorf("close temp disabled store %q: %w", tmpPath, errors.Join(closeErr, os.Remove(tmpPath)))
	}
	if renameErr := os.Rename(tmpPath, s.path); renameErr != nil {
		return fmt.Errorf("replace disabled store %q: %w", s.path, errors.Join(renameErr, os.Remove(tmpPath)))
	}
	return nil
}

// Registry manages dynamic module registration, deregistration, toggling, and resolution.
type Registry struct {
	mu       sync.RWMutex
	modules  map[string]Capability
	disabled map[string]bool
	store    DisabledStore
}

// NewRegistry initializes a Registry with an optional DisabledStore (defaults to memory).
func NewRegistry(store DisabledStore) (*Registry, error) {
	if store == nil {
		store = NewMemoryDisabledStore()
	}
	disabled, err := store.Load()
	if err != nil {
		return nil, fmt.Errorf("load disabled store: %w", err)
	}
	return &Registry{
		modules:  make(map[string]Capability),
		disabled: disabled,
		store:    store,
	}, nil
}

// Register adds or replaces a capability module dynamically after invoking OnRegister.
func (r *Registry) Register(ctx context.Context, mod Capability) error {
	if mod == nil {
		return fmt.Errorf("%w: nil capability", ErrInvalidModule)
	}
	id := strings.TrimSpace(mod.ID())
	if id == "" || strings.TrimSpace(mod.CapabilityType()) == "" {
		return fmt.Errorf("%w: id and capabilityType must be non-empty", ErrInvalidModule)
	}

	if err := mod.OnRegister(ctx); err != nil {
		return fmt.Errorf("register module %q: %w", id, err)
	}

	r.mu.Lock()
	prev, existed := r.modules[id]
	r.modules[id] = mod
	r.mu.Unlock()

	if existed && prev != nil {
		if err := prev.OnUnregister(ctx); err != nil {
			return fmt.Errorf("replaced module %q cleanup failed: %w", id, err)
		}
	}
	return nil
}

// Unregister removes a module by ID and runs its OnUnregister lifecycle hook.
func (r *Registry) Unregister(ctx context.Context, id string) error {
	trimmed := strings.TrimSpace(id)
	r.mu.Lock()
	mod, ok := r.modules[trimmed]
	if ok {
		delete(r.modules, trimmed)
	}
	r.mu.Unlock()

	if !ok {
		return fmt.Errorf("%w: %s", ErrModuleNotFound, trimmed)
	}
	if err := mod.OnUnregister(ctx); err != nil {
		return fmt.Errorf("unregister module %q: %w", trimmed, err)
	}
	return nil
}

// SetEnabled enables or disables a module ID without removing it from the registry.
func (r *Registry) SetEnabled(id string, enabled bool) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return fmt.Errorf("%w: empty module id", ErrInvalidModule)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	next := make(map[string]bool, len(r.disabled)+1)
	for k, v := range r.disabled {
		if v {
			next[k] = true
		}
	}
	if enabled {
		delete(next, trimmed)
	} else {
		next[trimmed] = true
	}

	if err := r.store.Save(next); err != nil {
		return fmt.Errorf("persist disabled state for %q: %w", trimmed, err)
	}
	r.disabled = next
	return nil
}

// IsEnabled reports whether the given module ID is currently enabled.
func (r *Registry) IsEnabled(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !r.disabled[strings.TrimSpace(id)]
}

// Get returns a registered capability module by ID.
func (r *Registry) Get(id string) (Capability, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	mod, ok := r.modules[strings.TrimSpace(id)]
	return mod, ok
}

// Resolve selects the highest-priority enabled and available capability of capabilityType.
// Returns (nil, nil) if no matching available module exists, enabling graceful degradation.
func (r *Registry) Resolve(ctx context.Context, capabilityType string) (Capability, error) {
	r.mu.RLock()
	candidates := make([]Capability, 0, len(r.modules))
	for _, m := range r.modules {
		if m.CapabilityType() == capabilityType && !r.disabled[m.ID()] {
			candidates = append(candidates, m)
		}
	}
	r.mu.RUnlock()

	sortCapabilities(candidates)

	var probeErrors []string
	for _, m := range candidates {
		ok, err := m.IsAvailable(ctx)
		if err != nil {
			probeErrors = append(probeErrors, fmt.Sprintf("%s: %v", m.ID(), err))
			continue
		}
		if ok {
			return m, nil
		}
	}

	if len(probeErrors) > 0 {
		return nil, fmt.Errorf("no available module for %q (probe failures: %s)", capabilityType, strings.Join(probeErrors, "; "))
	}
	return nil, nil
}

// ResolveAll returns all enabled and available capabilities matching capabilityType sorted by priority.
func (r *Registry) ResolveAll(ctx context.Context, capabilityType string) ([]Capability, error) {
	r.mu.RLock()
	candidates := make([]Capability, 0, len(r.modules))
	for _, m := range r.modules {
		if m.CapabilityType() == capabilityType && !r.disabled[m.ID()] {
			candidates = append(candidates, m)
		}
	}
	r.mu.RUnlock()

	sortCapabilities(candidates)

	available := make([]Capability, 0, len(candidates))
	var probeErrors []string
	for _, m := range candidates {
		ok, err := m.IsAvailable(ctx)
		if err != nil {
			probeErrors = append(probeErrors, fmt.Sprintf("%s: %v", m.ID(), err))
			continue
		}
		if ok {
			available = append(available, m)
		}
	}
	if len(available) == 0 && len(probeErrors) > 0 {
		return nil, fmt.Errorf("no available module for %q (probe failures: %s)", capabilityType, strings.Join(probeErrors, "; "))
	}
	return available, nil
}

// Statuses returns sorted snapshots of registered capabilities, optionally filtered by capabilityType.
func (r *Registry) Statuses(ctx context.Context, capabilityType string) []ModuleStatus {
	r.mu.RLock()
	mods := make([]Capability, 0, len(r.modules))
	disabledCopy := make(map[string]bool, len(r.disabled))
	for id, dis := range r.disabled {
		if dis {
			disabledCopy[id] = true
		}
	}
	for _, m := range r.modules {
		if capabilityType == "" || m.CapabilityType() == capabilityType {
			mods = append(mods, m)
		}
	}
	r.mu.RUnlock()

	sortCapabilities(mods)

	statuses := make([]ModuleStatus, 0, len(mods))
	for _, m := range mods {
		avail, err := m.IsAvailable(ctx)
		probeErr := ""
		if err != nil {
			avail = false
			probeErr = err.Error()
		}
		st := ModuleStatus{
			ID:             m.ID(),
			Name:           m.Name(),
			Description:    m.Description(),
			CapabilityType: m.CapabilityType(),
			Priority:       m.Priority(),
			Enabled:        !disabledCopy[m.ID()],
			Available:      avail,
			Source:         "builtin",
			ProbeError:     probeErr,
		}
		if mp, ok := m.(MetadataProvider); ok {
			st.Metadata = mp.Metadata()
		}
		if vp, ok := m.(VersionProvider); ok {
			st.Version = vp.Version()
		}
		if dp, ok := m.(DependencyProvider); ok {
			st.Dependencies = append([]string(nil), dp.Dependencies()...)
		}
		if sp, ok := m.(SourceProvider); ok && strings.TrimSpace(sp.Source()) != "" {
			st.Source = sp.Source()
		}
		statuses = append(statuses, st)
	}
	return statuses
}

func sortCapabilities(mods []Capability) {
	sort.Slice(mods, func(i, j int) bool {
		if mods[i].CapabilityType() != mods[j].CapabilityType() {
			return mods[i].CapabilityType() < mods[j].CapabilityType()
		}
		if mods[i].Priority() != mods[j].Priority() {
			return mods[i].Priority() > mods[j].Priority()
		}
		return mods[i].ID() < mods[j].ID()
	})
}
