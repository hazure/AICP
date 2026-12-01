package patcher

import (
	"context"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

// CapabilityTypeActionHandler is the Registry capability type for pluggable action modules.
const CapabilityTypeActionHandler = "action_handler"

// BackupTicket describes a prepared atomic backup tracked by the pipeline transaction.
type BackupTicket struct {
	RelativePath   string
	BackupRelPath  string
	SidecarAbsPath string
	SidecarRelPath string
	OriginalSHA256 string
}

// RollbackEntry records one reversible file mutation in execution order.
type RollbackEntry struct {
	ActionID       string `json:"actionId"`
	HandlerID      string `json:"handlerId,omitempty"`
	RelativePath   string `json:"relativePath"`
	BackupRelPath  string `json:"backupRelPath,omitempty"`
	SidecarRelPath string `json:"sidecarRelPath,omitempty"`
	SidecarCreated bool   `json:"sidecarCreated,omitempty"`
	OriginalSHA256 string `json:"originalSha256,omitempty"`
	PatchedSHA256  string `json:"patchedSha256,omitempty"`
	ExistedBefore  bool   `json:"existedBefore"`
	IsNewFile      bool   `json:"isNewFile,omitempty"`
}

// ActionContext provides sandboxed paths, helpers, and transaction backup hooks to an ActionHandler.
type ActionContext struct {
	Layout        storage.GameLayout
	Resolver      *storage.PathResolver
	Sandbox       *storage.Sandbox
	Verifier      compat.Verifier
	Action        contract.ManifestAction
	TargetPath    string
	RelativePath  string
	CurrentSHA256 string
	ForceSkipSHA  bool
	NoSHA         bool
	SidecarSuffix string
	Concurrency   int
	Progress      *perf.ProgressReporter
	Options       map[string]string
	DryRun        bool

	PrepareBackup func(actionID, targetPath, sidecarSuffix string) (BackupTicket, error)
}

// RollbackContext provides target and backup metadata to an ActionHandler during Rollback.
type RollbackContext struct {
	Layout      storage.GameLayout
	Resolver    *storage.PathResolver
	Verifier    compat.Verifier
	Entry       RollbackEntry
	TargetPath  string
	BackupPath  string
	SidecarPath string
	DryRun      bool
}

// ActionOutcome summarizes one VerifyAction, ApplyAction, or RollbackAction execution.
type ActionOutcome struct {
	StepStatus     string
	StepDetail     string
	FileStatus     string
	OriginalSHA256 string
	NewSHA256      string
	BackupRelPath  string
	Changed        bool
	Restored       bool
	AlreadyPatched bool
	QueueSHASync   bool
	SidecarCreated bool
	SHASyncResult  *compat.SHASyncResult
}

// ActionHandler defines the unified decoupled contract for pluggable patch modules.
type ActionHandler interface {
	registry.Capability
	registry.MetadataProvider
	registry.VersionProvider
	registry.DependencyProvider
	registry.SourceProvider
	ActionTypes() []string
	Configure(params map[string]string) error
	VerifyAction(ctx context.Context, actCtx ActionContext) (ActionOutcome, error)
	ApplyAction(ctx context.Context, actCtx ActionContext) (ActionOutcome, error)
	RollbackAction(ctx context.Context, rbCtx RollbackContext) (ActionOutcome, error)
}
