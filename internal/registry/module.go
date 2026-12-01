package registry

import (
	"context"
	"fmt"
)

// FuncModuleSpec configures a declarative Capability backed by optional lifecycle callbacks.
type FuncModuleSpec struct {
	ID             string
	Name           string
	Description    string
	CapabilityType string
	Version        string
	Priority       int
	Dependencies   []string
	Source         string
	Probe          func(context.Context) (bool, error)
	OnRegisterFn   func(context.Context) error
	OnUnregisterFn func(context.Context) error
	Metadata       map[string]string
}

// FuncModule adapts functional callbacks into a Registry Capability.
type FuncModule struct {
	spec FuncModuleSpec
}

// NewFuncModule builds a Capability from a FuncModuleSpec.
func NewFuncModule(spec FuncModuleSpec) (*FuncModule, error) {
	if spec.ID == "" || spec.CapabilityType == "" {
		return nil, fmt.Errorf("%w: id and capabilityType are required", ErrInvalidModule)
	}
	if spec.Name == "" {
		spec.Name = spec.ID
	}
	return &FuncModule{spec: spec}, nil
}

func (m *FuncModule) ID() string             { return m.spec.ID }
func (m *FuncModule) Name() string           { return m.spec.Name }
func (m *FuncModule) Description() string    { return m.spec.Description }
func (m *FuncModule) CapabilityType() string { return m.spec.CapabilityType }
func (m *FuncModule) Priority() int          { return m.spec.Priority }
func (m *FuncModule) Version() string        { return m.spec.Version }
func (m *FuncModule) Dependencies() []string {
	return append([]string(nil), m.spec.Dependencies...)
}
func (m *FuncModule) Source() string { return m.spec.Source }

func (m *FuncModule) IsAvailable(ctx context.Context) (bool, error) {
	if m.spec.Probe == nil {
		return true, nil
	}
	return m.spec.Probe(ctx)
}

func (m *FuncModule) OnRegister(ctx context.Context) error {
	if m.spec.OnRegisterFn == nil {
		return nil
	}
	return m.spec.OnRegisterFn(ctx)
}

func (m *FuncModule) OnUnregister(ctx context.Context) error {
	if m.spec.OnUnregisterFn == nil {
		return nil
	}
	return m.spec.OnUnregisterFn(ctx)
}

func (m *FuncModule) Metadata() map[string]string {
	if len(m.spec.Metadata) == 0 {
		return nil
	}
	copyMap := make(map[string]string, len(m.spec.Metadata))
	for k, v := range m.spec.Metadata {
		copyMap[k] = v
	}
	return copyMap
}
