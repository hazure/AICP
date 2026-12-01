// Package unmosaic implements the decoupled il_method_stub module for ECMA-335 MethodDef patching.
package unmosaic

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/pecli"
	"github.com/hazure/aicp/internal/storage"
)

const (
	DefaultModuleID = "patch-unmosaic"
	ActionType      = "il_method_stub"
	DefaultMethod   = "FnDrawMosaic"
)

// Options controls MethodDef matching and IL stub emission.
type Options struct {
	MethodName string
	TypeFilter string
	ForceMode  string
}

// ScanResult holds all located MethodDef patch plans for an assembly.
type ScanResult struct {
	Plans        []pecli.MethodPatchPlan
	PendingCount int
}

// PendingRegions returns sorted non-overlapping PatchRegions for pending methods.
func (s ScanResult) PendingRegions() []storage.PatchRegion {
	regions := make([]storage.PatchRegion, 0, s.PendingCount)
	for _, p := range s.Plans {
		if p.IsAlreadyPatched {
			continue
		}
		regions = append(regions, storage.PatchRegion{
			Offset:      p.Method.FileOffset,
			Expected:    p.ExpectedOrig,
			Replacement: p.PatchBytes,
		})
	}
	return regions
}

// Module implements patcher.ActionHandler for il_method_stub.
type Module struct {
	id           string
	name         string
	description  string
	version      string
	priority     int
	dependencies []string
	source       string
	methodName   string
	typeFilter   string
	forceMode    string
	actionTypes  []string
}

// NewModule constructs a decoupled unmosaic patch module from config entry settings.
func NewModule(entry config.ModuleEntryConfig) (*Module, error) {
	id := strings.TrimSpace(entry.ID)
	if id == "" {
		id = DefaultModuleID
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = "ECMA-335 Unmosaic IL Patcher"
	}
	desc := strings.TrimSpace(entry.Description)
	if desc == "" {
		desc = "Zero-shift Tiny/Fat CIL stub rewriter for Assembly-CSharp.dll FnDrawMosaic"
	}
	ver := strings.TrimSpace(entry.Version)
	if ver == "" {
		ver = "1.0.0"
	}
	prio := 100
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
	m := &Module{
		id:           id,
		name:         name,
		description:  desc,
		version:      ver,
		priority:     prio,
		dependencies: append([]string(nil), entry.Dependencies...),
		source:       src,
		methodName:   DefaultMethod,
		forceMode:    "auto",
		actionTypes:  append([]string(nil), types...),
	}
	if err := m.Configure(entry.Params); err != nil {
		return nil, err
	}
	return m, nil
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
func (m *Module) Metadata() map[string]string {
	return map[string]string{
		"actionType": ActionType,
		"method":     m.methodName,
		"mode":       m.forceMode,
	}
}

func (m *Module) Configure(params map[string]string) error {
	if meth := strings.TrimSpace(params["method"]); meth != "" {
		m.methodName = meth
	}
	if tf := strings.TrimSpace(params["typeFilter"]); tf != "" {
		m.typeFilter = tf
	}
	if mode := strings.TrimSpace(params["mode"]); mode != "" {
		m.forceMode = mode
	}
	return nil
}

func (m *Module) resolveOptions(actCtx patcher.ActionContext) Options {
	method := strings.TrimSpace(actCtx.Action.Method)
	if method == "" {
		method = m.methodName
	}
	typeFilter := strings.TrimSpace(actCtx.Action.Params["typeFilter"])
	if typeFilter == "" && actCtx.Options != nil {
		typeFilter = strings.TrimSpace(actCtx.Options["typeFilter"])
	}
	if typeFilter == "" {
		typeFilter = m.typeFilter
	}
	mode := strings.TrimSpace(actCtx.Action.Params["mode"])
	if mode == "" && actCtx.Options != nil {
		mode = strings.TrimSpace(actCtx.Options["unmosaicMode"])
	}
	if mode == "" {
		mode = m.forceMode
	}
	return Options{
		MethodName: method,
		TypeFilter: typeFilter,
		ForceMode:  mode,
	}
}

func (m *Module) VerifyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	if actCtx.ForceSkipSHA {
		return patcher.ActionOutcome{
			StepStatus:     "verified",
			StepDetail:     "force-skip-sha active; target assembly readable",
			FileStatus:     "verified",
			OriginalSHA256: actCtx.CurrentSHA256,
			QueueSHASync:   true,
		}, nil
	}
	scan, err := ScanFile(ctx, actCtx.TargetPath, m.resolveOptions(actCtx))
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	alreadyPatched := scan.PendingCount == 0
	status := "verified"
	detail := fmt.Sprintf("located %d target method(s) (%d pending)", len(scan.Plans), scan.PendingCount)
	if alreadyPatched {
		status = "already_patched"
		detail = fmt.Sprintf("all %d target method(s) already patched", len(scan.Plans))
	}
	return patcher.ActionOutcome{
		StepStatus:     status,
		StepDetail:     detail,
		FileStatus:     status,
		OriginalSHA256: actCtx.CurrentSHA256,
		AlreadyPatched: alreadyPatched,
	}, nil
}

func (m *Module) ApplyAction(ctx context.Context, actCtx patcher.ActionContext) (patcher.ActionOutcome, error) {
	if actCtx.ForceSkipSHA {
		return patcher.ActionOutcome{
			StepStatus:     "skipped_patch",
			StepDetail:     "force-skip-sha active; kept assembly unchanged",
			FileStatus:     "unchanged",
			OriginalSHA256: actCtx.CurrentSHA256,
			NewSHA256:      actCtx.CurrentSHA256,
			QueueSHASync:   true,
		}, nil
	}

	scan, err := ScanFile(ctx, actCtx.TargetPath, m.resolveOptions(actCtx))
	if err != nil {
		return patcher.ActionOutcome{}, err
	}
	if scan.PendingCount == 0 {
		return patcher.ActionOutcome{
			StepStatus:     "already_patched",
			StepDetail:     fmt.Sprintf("all %d method(s) already patched", len(scan.Plans)),
			FileStatus:     "unchanged",
			OriginalSHA256: actCtx.CurrentSHA256,
			NewSHA256:      actCtx.CurrentSHA256,
			AlreadyPatched: true,
			QueueSHASync:   true,
		}, nil
	}

	sidecarSuffix := ""
	if actCtx.Action.RequiresBackup {
		sidecarSuffix = actCtx.SidecarSuffix
	}
	ticket, err := actCtx.PrepareBackup(actCtx.Action.ID, actCtx.TargetPath, sidecarSuffix)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}

	outcome, err := storage.PatchRegionsAtomic(actCtx.TargetPath, scan.PendingRegions(), ticket.SidecarAbsPath)
	if err != nil {
		return patcher.ActionOutcome{}, err
	}

	return patcher.ActionOutcome{
		StepStatus:     "patched",
		StepDetail:     fmt.Sprintf("patched %d method(s) in-place", scan.PendingCount),
		FileStatus:     "modified",
		OriginalSHA256: outcome.OriginalSHA256,
		NewSHA256:      outcome.PatchedSHA256,
		BackupRelPath:  ticket.BackupRelPath,
		Changed:        true,
		SidecarCreated: outcome.CreatedBackup,
		QueueSHASync:   true,
	}, nil
}

func (m *Module) RollbackAction(ctx context.Context, rbCtx patcher.RollbackContext) (patcher.ActionOutcome, error) {
	return patcher.DefaultRollbackAction(ctx, rbCtx)
}

// ScanFile parses an assembly from disk and generates zero-shift method patch plans.
func ScanFile(ctx context.Context, path string, opts Options) (scan ScanResult, err error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return ScanResult{}, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q: %w", path, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return ScanResult{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return ScanResult{}, fmt.Errorf("target %q is not a regular file", path)
	}
	return ScanReader(ctx, f, info.Size(), opts)
}

// ScanReader parses PE/CLI metadata from r and generates Tiny/Fat CIL stub patch plans.
func ScanReader(ctx context.Context, r io.ReaderAt, size int64, opts Options) (ScanResult, error) {
	if err := ctx.Err(); err != nil {
		return ScanResult{}, err
	}
	methodName, typeFilter := normalizeMethodSpec(opts.MethodName, opts.TypeFilter)
	forceMode := strings.TrimSpace(opts.ForceMode)
	if forceMode == "" {
		forceMode = "auto"
	}

	meta, err := pecli.ParseCLIMetadata(r, size)
	if err != nil {
		return ScanResult{}, wrapPEErr(err)
	}
	methods, blobHeap, err := pecli.LocateMethodDefs(r, size, meta, methodName, typeFilter)
	if err != nil {
		return ScanResult{}, wrapPEErr(err)
	}

	plans := make([]pecli.MethodPatchPlan, 0, len(methods))
	pendingCount := 0
	for _, m := range methods {
		if err := ctx.Err(); err != nil {
			return ScanResult{}, err
		}
		stub, reqStack, retLabel, err := pecli.DecodeReturnTypeStub(blobHeap, m.SigIdx, forceMode)
		if err != nil {
			return ScanResult{}, wrapPEErr(err)
		}
		plan, err := pecli.BuildMethodPatchPlan(r, size, m, stub, reqStack, retLabel)
		if err != nil {
			return ScanResult{}, wrapPEErr(err)
		}
		if !plan.IsAlreadyPatched {
			pendingCount++
		}
		plans = append(plans, plan)
	}
	return ScanResult{Plans: plans, PendingCount: pendingCount}, nil
}

func wrapPEErr(err error) error {
	if errors.Is(err, pecli.ErrIncompatibleMetadata) {
		return fmt.Errorf("%w: %v", patcher.ErrIncompatibleVersion, err)
	}
	return err
}

func normalizeMethodSpec(rawMethod, rawTypeFilter string) (methodName, typeFilter string) {
	methodName = strings.TrimSpace(rawMethod)
	typeFilter = strings.TrimSpace(rawTypeFilter)
	if methodName == "" {
		methodName = DefaultMethod
	}
	if strings.Contains(methodName, "::") {
		parts := strings.SplitN(methodName, "::", 2)
		if typeFilter == "" {
			typeFilter = strings.TrimSpace(parts[0])
		}
		if m := strings.TrimSpace(parts[1]); m != "" {
			methodName = m
		}
	}
	return methodName, typeFilter
}
