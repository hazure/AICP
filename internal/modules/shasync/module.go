// Package shasync implements the decoupled sha_sync module for StreamingAssets/_sha.txt verification and refresh.
package shasync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/storage"
)

const (
	DefaultModuleID = "patch-sha-sync"
	ActionType      = "sha_sync"
)

// Module implements patcher.ActionHandler for sha_sync actions.
type Module struct {
	id           string
	name         string
	description  string
	version      string
	priority     int
	dependencies []string
	source       string
	actionTypes  []string
}

// NewModule constructs a decoupled SHA-256 manifest sync module from config entry settings.
func NewModule(entry config.ModuleEntryConfig) (*Module, error) {
	id := strings.TrimSpace(entry.ID)
	if id == "" {
		id = DefaultModuleID
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = "StreamingAssets SHA-256 Sync"
	}
	desc := strings.TrimSpace(entry.Description)
	if desc == "" {
		desc = "Verifies and atomically refreshes StreamingAssets/_sha.txt checksums"
	}
	ver := strings.TrimSpace(entry.Version)
	if ver == "" {
		ver = "1.0.0"
	}
	prio := 90
	if entry.Priority != nil {
		prio = *entry.Priority
	}
	src := strings.TrimSpace(entry.Source)
	if src == "" {
		src = "builtin"
	}
	types := entry.ActionTypes
	if len(types) == 0 {
		types = []string{ActionType}
	}
	return &Module{
		id:           id,
		name:         name,
		description:  desc,
		version:      ver,
		priority:     prio,
		dependencies: append([]string(nil), entry.Dependencies...),
		source:       src,
		actionTypes:  append([]string(nil), types...),
	}, nil
}

var _ patcher.ActionHandler = (*Module)(nil)

func (m *Module) ID() string             { return m.id }
func (m *Module) Name() string           { return m.name }
func (m *Module) Description() string    { return m.description }
func (m *Module) CapabilityType() string { return patcher.CapabilityTypeActionHandler }
func (m *Module) Priority() int          { return m.priority }
func (m *Module) Version() string        { return m.version }
func (m *Module) Dependencies() []string { return append([]string(nil), m.dependencies...) }
func (m *Module) Source() string         { return m.source }
func (m *Module) ActionTypes() []string  { return append([]string(nil), m.actionTypes...) }
func (m *Module) IsAvailable(context.Context) (bool, error) {
	return true, nil
}
func (m *Module) OnRegister(context.Context) error   { return nil }
func (m *Module) OnUnregister(context.Context) error { return nil }
func (m *Module) Configure(map[string]string) error  { return nil }
func (m *Module) Metadata() map[string]string {
	return map[string]string{
		"actionType": ActionType,
	}
}

func (m *Module) VerifyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	dataRoot := actCtx.Layout.DataDir
	if dataRoot == "" {
		dataRoot = filepath.Dir(filepath.Dir(actCtx.TargetPath))
	}
	shaRes, err := compat.ValidateSHAManifestWithOptions(ctx, dataRoot, actCtx.TargetPath, compat.SHAOptions{
		Concurrency: actCtx.Concurrency,
		Progress:    actCtx.Progress,
	})
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	detail := fmt.Sprintf("validated %d _sha.txt entries (%d missing on disk)", shaRes.TotalEntries, len(shaRes.SkippedMissing))
	return patcher.ActionOutcome{
		StepStatus:     "verified",
		StepDetail:     detail,
		FileStatus:     "verified",
		OriginalSHA256: actCtx.CurrentSHA256,
		SHASyncResult:  &shaRes,
	}, nil
}

func (m *Module) ApplyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	prevSuffix := ""
	if actCtx.Action.RequiresBackup {
		prevSuffix = ".prev"
	}
	ticket, err := actCtx.PrepareBackup(actCtx.Action.ID, actCtx.TargetPath, prevSuffix)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}

	sidecarCreated := false
	if ticket.SidecarAbsPath != "" {
		if _, statErr := os.Stat(ticket.SidecarAbsPath); errors.Is(statErr, os.ErrNotExist) {
			if _, _, copyErr := storage.CopyFileAtomic(actCtx.TargetPath, ticket.SidecarAbsPath, 0); copyErr != nil {
				return patcher.ActionOutcome{}, copyErr
			}
			sidecarCreated = true
		}
	}

	dataRoot := actCtx.Layout.DataDir
	if dataRoot == "" {
		dataRoot = filepath.Dir(filepath.Dir(actCtx.TargetPath))
	}
	syncRes, syncErr := compat.RefreshAllSHAWithOptions(ctx, dataRoot, actCtx.TargetPath, false, compat.SHAOptions{
		Concurrency: actCtx.Concurrency,
		Progress:    actCtx.Progress,
	})
	if syncErr != nil {
		if sidecarCreated {
			if rmErr := os.Remove(ticket.SidecarAbsPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return patcher.ActionOutcome{}, errors.Join(syncErr, rmErr)
			}
		}
		return patcher.ActionOutcome{}, syncErr
	}

	if !syncRes.Updated {
		if sidecarCreated {
			if rmErr := os.Remove(ticket.SidecarAbsPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return patcher.ActionOutcome{}, rmErr
			}
		}
		return patcher.ActionOutcome{
			StepStatus:     "unchanged",
			StepDetail:     fmt.Sprintf("refreshed %d entries (0 updated)", syncRes.TotalEntries),
			FileStatus:     "unchanged",
			OriginalSHA256: actCtx.CurrentSHA256,
			NewSHA256:      actCtx.CurrentSHA256,
			SHASyncResult:  &syncRes,
		}, nil
	}

	newSHA, err := actCtx.Verifier.ComputeFile(ctx, actCtx.TargetPath)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	return patcher.ActionOutcome{
		StepStatus:     "synced",
		StepDetail:     fmt.Sprintf("refreshed %d entries (%d updated)", syncRes.TotalEntries, len(syncRes.UpdatedEntries)),
		FileStatus:     "modified",
		OriginalSHA256: ticket.OriginalSHA256,
		NewSHA256:      newSHA,
		BackupRelPath:  ticket.BackupRelPath,
		Changed:        true,
		SidecarCreated: sidecarCreated,
		SHASyncResult:  &syncRes,
	}, nil
}

func (m *Module) RollbackAction(ctx context.Context, rbCtx patcher.RollbackContext) (patcher.ActionOutcome, error) {
	return patcher.DefaultRollbackAction(ctx, rbCtx)
}
