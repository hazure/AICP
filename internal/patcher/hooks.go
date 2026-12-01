package patcher

import (
	"context"
	"fmt"
	"io"
	"sort"

	"github.com/hazure/aicp/internal/registry"
)

// CapabilityTypeHook is the Registry capability type for dynamically mounted StageHooks.
const CapabilityTypeHook = "hook"

// StageHook reserves extension points for R3 lifecycle interception and R4 v8 pipeline optimizations.
type StageHook interface {
	HookID() string
	BeforeStage(ctx context.Context, stage Stage, req *Request) error
	AfterStage(ctx context.Context, stage Stage, req *Request, res *Result) error
}

// LifecycleHook extends StageHook with priority, blocking policy, and explicit per-phase methods.
type LifecycleHook interface {
	StageHook
	Priority() int
	IsBlocking() bool
	BeforeVerify(ctx context.Context, req *Request) error
	AfterVerify(ctx context.Context, req *Request, res *Result) error
	BeforeApply(ctx context.Context, req *Request) error
	AfterApply(ctx context.Context, req *Request, res *Result) error
	BeforeRollback(ctx context.Context, req *Request) error
	AfterRollback(ctx context.Context, req *Request, res *Result) error
}

// HookModule wraps a StageHook as a dynamically registerable Registry Capability.
type HookModule struct {
	id          string
	name        string
	description string
	version     string
	priority    int
	blocking    bool
	source      string
	hook        StageHook
	metadata    map[string]string
}

// NewHookModule adapts a StageHook for registration inside internal/registry.
func NewHookModule(
	id, name, description, ver string,
	priority int,
	blocking bool,
	source string,
	hook StageHook,
	metadata map[string]string,
) (*HookModule, error) {
	if id == "" || hook == nil {
		return nil, fmt.Errorf("hook module id and hook are required")
	}
	if name == "" {
		name = id
	}
	if ver == "" {
		ver = "1.0.0"
	}
	if source == "" {
		source = "builtin"
	}
	return &HookModule{
		id:          id,
		name:        name,
		description: description,
		version:     ver,
		priority:    priority,
		blocking:    blocking,
		source:      source,
		hook:        hook,
		metadata:    metadata,
	}, nil
}

func (m *HookModule) ID() string             { return m.id }
func (m *HookModule) Name() string           { return m.name }
func (m *HookModule) Description() string    { return m.description }
func (m *HookModule) CapabilityType() string { return CapabilityTypeHook }
func (m *HookModule) Priority() int          { return m.priority }
func (m *HookModule) Version() string        { return m.version }
func (m *HookModule) Dependencies() []string { return nil }
func (m *HookModule) Source() string         { return m.source }
func (m *HookModule) IsBlocking() bool       { return m.blocking }
func (m *HookModule) Hook() StageHook        { return m.hook }
func (m *HookModule) IsAvailable(context.Context) (bool, error) {
	return m.hook != nil, nil
}
func (m *HookModule) OnRegister(context.Context) error   { return nil }
func (m *HookModule) OnUnregister(context.Context) error { return nil }
func (m *HookModule) Metadata() map[string]string        { return m.metadata }

var (
	_ registry.Capability         = (*HookModule)(nil)
	_ registry.MetadataProvider   = (*HookModule)(nil)
	_ registry.VersionProvider    = (*HookModule)(nil)
	_ registry.DependencyProvider = (*HookModule)(nil)
	_ registry.SourceProvider     = (*HookModule)(nil)
)

// FuncLifecycleHook provides an ergonomic struct implementing LifecycleHook for custom and test hooks.
type FuncLifecycleHook struct {
	ID         string
	HookPrio   int
	Blocking   bool
	BeforeFn   func(ctx context.Context, stage Stage, req *Request) error
	AfterFn    func(ctx context.Context, stage Stage, req *Request, res *Result) error
	BeforeVFn  func(ctx context.Context, req *Request) error
	AfterVFn   func(ctx context.Context, req *Request, res *Result) error
	BeforeAFn  func(ctx context.Context, req *Request) error
	AfterAFn   func(ctx context.Context, req *Request, res *Result) error
	BeforeRBFn func(ctx context.Context, req *Request) error
	AfterRBFn  func(ctx context.Context, req *Request, res *Result) error
}

func (h *FuncLifecycleHook) HookID() string   { return h.ID }
func (h *FuncLifecycleHook) Priority() int    { return h.HookPrio }
func (h *FuncLifecycleHook) IsBlocking() bool { return h.Blocking }

func (h *FuncLifecycleHook) BeforeStage(ctx context.Context, stage Stage, req *Request) error {
	switch stage {
	case StageVerify:
		return h.BeforeVerify(ctx, req)
	case StageApply:
		return h.BeforeApply(ctx, req)
	case StageRollback:
		return h.BeforeRollback(ctx, req)
	default:
		if h.BeforeFn != nil {
			return h.BeforeFn(ctx, stage, req)
		}
		return nil
	}
}

func (h *FuncLifecycleHook) AfterStage(ctx context.Context, stage Stage, req *Request, res *Result) error {
	switch stage {
	case StageVerify:
		return h.AfterVerify(ctx, req, res)
	case StageApply:
		return h.AfterApply(ctx, req, res)
	case StageRollback:
		return h.AfterRollback(ctx, req, res)
	default:
		if h.AfterFn != nil {
			return h.AfterFn(ctx, stage, req, res)
		}
		return nil
	}
}

func (h *FuncLifecycleHook) BeforeVerify(ctx context.Context, req *Request) error {
	if h.BeforeVFn != nil {
		return h.BeforeVFn(ctx, req)
	}
	if h.BeforeFn != nil {
		return h.BeforeFn(ctx, StageVerify, req)
	}
	return nil
}

func (h *FuncLifecycleHook) AfterVerify(ctx context.Context, req *Request, res *Result) error {
	if h.AfterVFn != nil {
		return h.AfterVFn(ctx, req, res)
	}
	if h.AfterFn != nil {
		return h.AfterFn(ctx, StageVerify, req, res)
	}
	return nil
}

func (h *FuncLifecycleHook) BeforeApply(ctx context.Context, req *Request) error {
	if h.BeforeAFn != nil {
		return h.BeforeAFn(ctx, req)
	}
	if h.BeforeFn != nil {
		return h.BeforeFn(ctx, StageApply, req)
	}
	return nil
}

func (h *FuncLifecycleHook) AfterApply(ctx context.Context, req *Request, res *Result) error {
	if h.AfterAFn != nil {
		return h.AfterAFn(ctx, req, res)
	}
	if h.AfterFn != nil {
		return h.AfterFn(ctx, StageApply, req, res)
	}
	return nil
}

func (h *FuncLifecycleHook) BeforeRollback(ctx context.Context, req *Request) error {
	if h.BeforeRBFn != nil {
		return h.BeforeRBFn(ctx, req)
	}
	if h.BeforeFn != nil {
		return h.BeforeFn(ctx, StageRollback, req)
	}
	return nil
}

func (h *FuncLifecycleHook) AfterRollback(ctx context.Context, req *Request, res *Result) error {
	if h.AfterRBFn != nil {
		return h.AfterRBFn(ctx, req, res)
	}
	if h.AfterFn != nil {
		return h.AfterFn(ctx, StageRollback, req, res)
	}
	return nil
}

// DiagnosticLoggerHook logs lifecycle events exclusively to stderr without touching stdout.
type DiagnosticLoggerHook struct {
	id     string
	writer io.Writer
}

// NewDiagnosticLoggerHook builds a non-blocking lifecycle logger writing to stderr.
func NewDiagnosticLoggerHook(id string, stderr io.Writer) *DiagnosticLoggerHook {
	if id == "" {
		id = "hook.diagnostic_logger"
	}
	return &DiagnosticLoggerHook{id: id, writer: stderr}
}

func (h *DiagnosticLoggerHook) HookID() string   { return h.id }
func (h *DiagnosticLoggerHook) Priority() int    { return 100 }
func (h *DiagnosticLoggerHook) IsBlocking() bool { return false }
func (h *DiagnosticLoggerHook) BeforeStage(_ context.Context, stage Stage, req *Request) error {
	if h.writer == nil {
		return nil
	}
	_, err := fmt.Fprintf(h.writer, "[HOOK] before %s patch=%s dir=%s\n", stage, req.Manifest.ID, req.GameDir)
	return err
}
func (h *DiagnosticLoggerHook) AfterStage(_ context.Context, stage Stage, _ *Request, res *Result) error {
	if h.writer == nil {
		return nil
	}
	_, err := fmt.Fprintf(h.writer, "[HOOK] after %s patch=%s success=%t duration=%dms\n", stage, res.PatchID, res.Success, res.DurationMs)
	return err
}

type resolvedHookEntry struct {
	hook     StageHook
	priority int
	blocking bool
	order    int
}

func collectOrderedHooks(ctx context.Context, reg *registry.Registry, directHooks []StageHook) ([]resolvedHookEntry, error) {
	seen := make(map[string]struct{})
	var entries []resolvedHookEntry
	order := 0

	addEntry := func(h StageHook, prio int, blocking bool) {
		if h == nil {
			return
		}
		id := h.HookID()
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		entries = append(entries, resolvedHookEntry{
			hook:     h,
			priority: prio,
			blocking: blocking,
			order:    order,
		})
		order++
	}

	if reg != nil {
		caps, err := reg.ResolveAll(ctx, CapabilityTypeHook)
		if err != nil {
			return nil, err
		}
		for _, c := range caps {
			hm, ok := c.(*HookModule)
			if !ok {
				continue
			}
			blocking := hm.IsBlocking()
			prio := hm.Priority()
			if lh, isLH := hm.Hook().(LifecycleHook); isLH {
				blocking = lh.IsBlocking()
			}
			addEntry(hm.Hook(), prio, blocking)
		}
	}

	for _, h := range directHooks {
		if h == nil {
			continue
		}
		prio := 0
		blocking := true
		if lh, ok := h.(LifecycleHook); ok {
			prio = lh.Priority()
			blocking = lh.IsBlocking()
		}
		addEntry(h, prio, blocking)
	}

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority > entries[j].priority
		}
		return entries[i].order < entries[j].order
	})
	return entries, nil
}
