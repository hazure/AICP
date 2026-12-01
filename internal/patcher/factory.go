package patcher

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/registry"
)

// ModuleConstructor instantiates an ActionHandler from an external ModuleEntryConfig.
type ModuleConstructor func(entry config.ModuleEntryConfig) (ActionHandler, error)

// HookConstructor instantiates a HookModule from an external HookEntryConfig.
type HookConstructor func(entry config.HookEntryConfig, logWriter io.Writer) (*HookModule, error)

// ModuleFactory dynamically constructs pluggable ActionHandlers and HookModules from config.
type ModuleFactory struct {
	moduleKinds map[string]ModuleConstructor
	hookKinds   map[string]HookConstructor
}

// NewModuleFactory creates an empty ModuleFactory with default diagnostic hook support.
func NewModuleFactory() *ModuleFactory {
	f := &ModuleFactory{
		moduleKinds: make(map[string]ModuleConstructor),
		hookKinds:   make(map[string]HookConstructor),
	}
	f.RegisterHookKind("diagnostic_logger", func(entry config.HookEntryConfig, logWriter io.Writer) (*HookModule, error) {
		prio := 100
		if entry.Priority != nil {
			prio = *entry.Priority
		}
		blocking := false
		if entry.Blocking != nil {
			blocking = *entry.Blocking
		}
		return NewHookModule(
			entry.ID,
			entry.Name,
			"Logs lifecycle verification, apply, and rollback events to stderr",
			"1.0.0",
			prio,
			blocking,
			"config",
			NewDiagnosticLoggerHook(entry.ID, logWriter),
			entry.Params,
		)
	})
	return f
}

// RegisterModuleKind associates a configuration `kind` with an ActionHandler constructor.
func (f *ModuleFactory) RegisterModuleKind(kind string, ctor ModuleConstructor) error {
	clean := strings.TrimSpace(kind)
	if clean == "" || ctor == nil {
		return fmt.Errorf("module kind and constructor are required")
	}
	f.moduleKinds[clean] = ctor
	return nil
}

// RegisterHookKind associates a configuration `kind` with a HookModule constructor.
func (f *ModuleFactory) RegisterHookKind(kind string, ctor HookConstructor) error {
	clean := strings.TrimSpace(kind)
	if clean == "" || ctor == nil {
		return fmt.Errorf("hook kind and constructor are required")
	}
	f.hookKinds[clean] = ctor
	return nil
}

// BuildModule instantiates an ActionHandler from entry using registered constructors.
func (f *ModuleFactory) BuildModule(entry config.ModuleEntryConfig) (ActionHandler, error) {
	ctor, ok := f.moduleKinds[strings.TrimSpace(entry.Kind)]
	if !ok {
		return nil, fmt.Errorf("%w: unknown module kind %q for module %q", ErrModuleUnavailable, entry.Kind, entry.ID)
	}
	handler, err := ctor(entry)
	if err != nil {
		return nil, err
	}
	if len(entry.Params) > 0 {
		if cfgErr := handler.Configure(entry.Params); cfgErr != nil {
			return nil, fmt.Errorf("configure module %q: %w", entry.ID, cfgErr)
		}
	}
	return handler, nil
}

// BuildHook instantiates a HookModule from entry using registered hook constructors.
func (f *ModuleFactory) BuildHook(entry config.HookEntryConfig, logWriter io.Writer) (*HookModule, error) {
	ctor, ok := f.hookKinds[strings.TrimSpace(entry.Kind)]
	if !ok {
		return nil, fmt.Errorf("%w: unknown hook kind %q for hook %q", ErrModuleUnavailable, entry.Kind, entry.ID)
	}
	return ctor(entry, logWriter)
}

// ApplyModuleEntries merges defaults with override entries, registers them into reg,
// and applies per-entry enabled toggles while respecting env/CLI pre-disabled IDs.
func (f *ModuleFactory) ApplyModuleEntries(
	ctx context.Context,
	reg *registry.Registry,
	defaults []config.ModuleEntryConfig,
	overrides []config.ModuleEntryConfig,
	envDisabled []string,
) error {
	if f == nil || reg == nil {
		return fmt.Errorf("factory and registry are required")
	}

	envDisabledSet := make(map[string]bool, len(envDisabled))
	for _, id := range envDisabled {
		if t := strings.TrimSpace(id); t != "" {
			envDisabledSet[t] = true
		}
	}

	merged := make([]config.ModuleEntryConfig, 0, len(defaults)+len(overrides))
	byID := make(map[string]int, len(defaults)+len(overrides))
	for _, d := range defaults {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		if d.Source == "" {
			d.Source = "builtin"
		}
		byID[id] = len(merged)
		merged = append(merged, d)
	}

	for _, ov := range overrides {
		id := strings.TrimSpace(ov.ID)
		if id == "" {
			continue
		}
		if idx, exists := byID[id]; exists {
			merged[idx] = mergeModuleEntry(merged[idx], ov)
		} else {
			byID[id] = len(merged)
			merged = append(merged, ov)
		}
	}

	for _, entry := range merged {
		handler, err := f.BuildModule(entry)
		if err != nil {
			return err
		}
		if err := reg.Register(ctx, handler); err != nil {
			return err
		}
		if entry.Enabled != nil && !envDisabledSet[entry.ID] {
			if err := reg.SetEnabled(entry.ID, *entry.Enabled); err != nil {
				return err
			}
		}
	}
	return nil
}

// ApplyHookEntries instantiates and registers HookModules from config into reg.
func (f *ModuleFactory) ApplyHookEntries(
	ctx context.Context,
	reg *registry.Registry,
	hooks []config.HookEntryConfig,
	logWriter io.Writer,
	envDisabled []string,
) error {
	if f == nil || reg == nil {
		return fmt.Errorf("factory and registry are required")
	}
	envDisabledSet := make(map[string]bool, len(envDisabled))
	for _, id := range envDisabled {
		if t := strings.TrimSpace(id); t != "" {
			envDisabledSet[t] = true
		}
	}

	for _, entry := range hooks {
		hm, err := f.BuildHook(entry, logWriter)
		if err != nil {
			return err
		}
		if err := reg.Register(ctx, hm); err != nil {
			return err
		}
		if entry.Enabled != nil && !envDisabledSet[entry.ID] {
			if err := reg.SetEnabled(entry.ID, *entry.Enabled); err != nil {
				return err
			}
		}
	}
	return nil
}

func mergeModuleEntry(base, ov config.ModuleEntryConfig) config.ModuleEntryConfig {
	out := base
	if strings.TrimSpace(ov.Kind) != "" {
		out.Kind = ov.Kind
	}
	if strings.TrimSpace(ov.Name) != "" {
		out.Name = ov.Name
	}
	if strings.TrimSpace(ov.Description) != "" {
		out.Description = ov.Description
	}
	if strings.TrimSpace(ov.Version) != "" {
		out.Version = ov.Version
	}
	if ov.Enabled != nil {
		out.Enabled = ov.Enabled
	}
	if ov.Priority != nil {
		out.Priority = ov.Priority
	}
	if ov.Dependencies != nil {
		out.Dependencies = append([]string(nil), ov.Dependencies...)
	}
	if ov.ActionTypes != nil {
		out.ActionTypes = append([]string(nil), ov.ActionTypes...)
	}
	if len(ov.Params) > 0 {
		mergedParams := make(map[string]string, len(base.Params)+len(ov.Params))
		for k, v := range base.Params {
			mergedParams[k] = v
		}
		for k, v := range ov.Params {
			mergedParams[k] = v
		}
		out.Params = mergedParams
	}
	if strings.TrimSpace(ov.Source) != "" {
		out.Source = ov.Source
	}
	return out
}
