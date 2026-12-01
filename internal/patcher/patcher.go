// Package patcher defines the decoupled patch pipeline (Verify, Apply, Rollback),
// pluggable ActionHandler/ModuleFactory contracts, lifecycle StageHook chains,
// and R4 optimization extension points without hardcoding concrete patch logic.
package patcher

import (
	"context"
	"fmt"

	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/registry"
)

// CapabilityTypePatcher is the default capability type used by patcher pipeline modules in Registry.
const CapabilityTypePatcher = "patcher"

// DefaultPatcherID identifies the production AICP core patch pipeline in Registry.
const DefaultPatcherID = "patcher.aicp"

// Stage identifies lifecycle stages in the patch execution pipeline.
type Stage string

const (
	StageVerify   Stage = "verify"
	StageApply    Stage = "apply"
	StageRollback Stage = "rollback"
)

// Request describes a target game context and patch manifest execution request.
type Request struct {
	GameDir  string
	Manifest contract.PatchManifest
	DryRun   bool
	Options  map[string]string
}

// StepResult records the outcome of a single patch action or verification step.
type StepResult struct {
	ActionID string `json:"actionId"`
	Target   string `json:"target"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
}

// Result summarizes an Apply, Verify, or Rollback pipeline invocation.
type Result struct {
	PatcherID       string                      `json:"patcherId"`
	Stage           Stage                       `json:"stage"`
	Success         bool                        `json:"success"`
	GameDir         string                      `json:"gameDir"`
	PatchID         string                      `json:"patchId"`
	PatchVersion    string                      `json:"patchVersion"`
	DryRun          bool                        `json:"dryRun"`
	VerifiedCount   int                         `json:"verifiedCount,omitempty"`
	ChangedCount    int                         `json:"changedCount,omitempty"`
	RestoredCount   int                         `json:"restoredCount,omitempty"`
	Files           []contract.FileChangeDetail `json:"files"`
	Steps           []StepResult                `json:"steps"`
	SHASummary      *contract.SHASummary        `json:"shaSummary,omitempty"`
	BackupDir       string                      `json:"backupDir,omitempty"`
	AutoRolledBack  bool                        `json:"autoRolledBack,omitempty"`
	Warnings        []string                    `json:"warnings,omitempty"`
	ExecutionLayers []manifest.ActionLayer      `json:"executionLayers,omitempty"`
	DurationMs      int64                       `json:"durationMs"`
}

// Pipeline defines the core contract for patching/verification/rollback implementations.
type Pipeline interface {
	Verify(ctx context.Context, req Request) (Result, error)
	Apply(ctx context.Context, req Request) (Result, error)
	Rollback(ctx context.Context, req Request) (Result, error)
}

// Module binds a Pipeline implementation into internal/registry.Capability.
type Module struct {
	id          string
	name        string
	description string
	version     string
	priority    int
	pipeline    Pipeline
	availProbe  func(context.Context) (bool, error)
	metadata    map[string]string
}

// NewModule wraps a Pipeline implementation as a dynamically registerable Capability.
func NewModule(
	id, name, description string,
	priority int,
	pipeline Pipeline,
	availProbe func(context.Context) (bool, error),
	metadata map[string]string,
) (*Module, error) {
	if id == "" || pipeline == nil {
		return nil, fmt.Errorf("patcher module id and pipeline are required")
	}
	if availProbe == nil {
		availProbe = func(context.Context) (bool, error) { return true, nil }
	}
	return &Module{
		id:          id,
		name:        name,
		description: description,
		version:     "1.0.0",
		priority:    priority,
		pipeline:    pipeline,
		availProbe:  availProbe,
		metadata:    metadata,
	}, nil
}

// ID returns the unique module identifier.
func (m *Module) ID() string { return m.id }

// Name returns the human-readable module name.
func (m *Module) Name() string { return m.name }

// Description describes what this patcher module handles.
func (m *Module) Description() string { return m.description }

// CapabilityType returns CapabilityTypePatcher.
func (m *Module) CapabilityType() string { return CapabilityTypePatcher }

// Priority returns the scheduling priority within Registry.
func (m *Module) Priority() int { return m.priority }

// Version returns the pipeline module version.
func (m *Module) Version() string { return m.version }

// Dependencies returns pipeline dependencies (none).
func (m *Module) Dependencies() []string { return nil }

// Source returns the registration source label.
func (m *Module) Source() string { return "builtin" }

// IsAvailable probes runtime readiness.
func (m *Module) IsAvailable(ctx context.Context) (bool, error) { return m.availProbe(ctx) }

// OnRegister performs initialization when joining the registry.
func (m *Module) OnRegister(context.Context) error { return nil }

// OnUnregister performs cleanup when leaving the registry.
func (m *Module) OnUnregister(context.Context) error { return nil }

// Metadata returns optional diagnostic attributes for `aicp modules`.
func (m *Module) Metadata() map[string]string { return m.metadata }

// Pipeline returns the underlying patch execution pipeline.
func (m *Module) Pipeline() Pipeline { return m.pipeline }

var (
	_ registry.Capability         = (*Module)(nil)
	_ registry.MetadataProvider   = (*Module)(nil)
	_ registry.VersionProvider    = (*Module)(nil)
	_ registry.DependencyProvider = (*Module)(nil)
	_ registry.SourceProvider     = (*Module)(nil)
)
