// Package builtin registers the standard decoupled patcher module constructors into ModuleFactory.
package builtin

import (
	"context"
	"io"

	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/modules/shasync"
	"github.com/hazure/aicp/internal/modules/unmosaic"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
)

// NewDefaultFactory creates a ModuleFactory pre-populated with decoupled builtin module constructors.
func NewDefaultFactory() (*patcher.ModuleFactory, error) {
	f := patcher.NewModuleFactory()
	if err := f.RegisterModuleKind(unsafeassem.ActionType, func(entry config.ModuleEntryConfig) (patcher.ActionHandler, error) {
		return unsafeassem.NewModule(entry)
	}); err != nil {
		return nil, err
	}
	if err := f.RegisterModuleKind(unmosaic.ActionType, func(entry config.ModuleEntryConfig) (patcher.ActionHandler, error) {
		return unmosaic.NewModule(entry)
	}); err != nil {
		return nil, err
	}
	if err := f.RegisterModuleKind(shasync.ActionType, func(entry config.ModuleEntryConfig) (patcher.ActionHandler, error) {
		return shasync.NewModule(entry)
	}); err != nil {
		return nil, err
	}
	return f, nil
}

// DefaultModuleEntries returns the soft-coded default module catalog when aicp_modules.json omits them.
func DefaultModuleEntries() []config.ModuleEntryConfig {
	p100 := 100
	p90 := 90
	return []config.ModuleEntryConfig{
		{
			ID:          unsafeassem.DefaultModuleID,
			Kind:        unsafeassem.ActionType,
			Name:        "UnsafeAssem Anti-VM Patcher",
			Description: "Atomic 25-byte IL patcher for XX.IN::Awake() anti-VM checks",
			Version:     "1.0.0",
			Priority:    &p100,
			ActionTypes: []string{unsafeassem.ActionType},
			Source:      "builtin",
		},
		{
			ID:           unmosaic.DefaultModuleID,
			Kind:         unmosaic.ActionType,
			Name:         "ECMA-335 Unmosaic IL Patcher",
			Description:  "Zero-shift Tiny/Fat CIL stub rewriter for Assembly-CSharp.dll FnDrawMosaic",
			Version:      "1.0.0",
			Priority:     &p100,
			Dependencies: []string{unsafeassem.DefaultModuleID},
			ActionTypes:  []string{unmosaic.ActionType},
			Source:       "builtin",
		},
		{
			ID:          shasync.DefaultModuleID,
			Kind:        shasync.ActionType,
			Name:        "StreamingAssets SHA-256 Sync",
			Description: "Verifies and atomically refreshes StreamingAssets/_sha.txt checksums",
			Version:     "1.0.0",
			Priority:    &p90,
			ActionTypes: []string{shasync.ActionType},
			Source:      "builtin",
		},
	}
}

// RegisterAll wires default and config-driven decoupled modules & hooks into reg.
func RegisterAll(
	ctx context.Context,
	reg *registry.Registry,
	modCfg *config.ModulesConfig,
	logWriter io.Writer,
	envDisabled []string,
) error {
	f, err := NewDefaultFactory()
	if err != nil {
		return err
	}
	var overrides []config.ModuleEntryConfig
	var hooks []config.HookEntryConfig
	if modCfg != nil {
		overrides = modCfg.Modules
		hooks = modCfg.Hooks
	}
	if err := f.ApplyModuleEntries(ctx, reg, DefaultModuleEntries(), overrides, envDisabled); err != nil {
		return err
	}
	if len(hooks) > 0 {
		if err := f.ApplyHookEntries(ctx, reg, hooks, logWriter, envDisabled); err != nil {
			return err
		}
	}
	return nil
}
