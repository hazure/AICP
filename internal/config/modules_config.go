package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/storage"
)

// ModuleEntryConfig declares one dynamically loaded/configured patch module in aicp_modules.json.
type ModuleEntryConfig struct {
	ID           string            `json:"id"`
	Kind         string            `json:"kind"`
	Name         string            `json:"name,omitempty"`
	Description  string            `json:"description,omitempty"`
	Version      string            `json:"version,omitempty"`
	Enabled      *bool             `json:"enabled,omitempty"`
	Priority     *int              `json:"priority,omitempty"`
	Dependencies []string          `json:"dependencies,omitempty"`
	ActionTypes  []string          `json:"actionTypes,omitempty"`
	Params       map[string]string `json:"params,omitempty"`
	Source       string            `json:"source,omitempty"`
}

// HookEntryConfig declares one configurable StageHook in aicp_modules.json.
type HookEntryConfig struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Name     string            `json:"name,omitempty"`
	Enabled  *bool             `json:"enabled,omitempty"`
	Priority *int              `json:"priority,omitempty"`
	Blocking *bool             `json:"blocking,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
}

// ModulesConfig holds runtime plugin definitions, hook declarations, and sandbox policy overrides.
type ModulesConfig struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Sandbox       *storage.SandboxPolicy `json:"sandbox,omitempty"`
	Hooks         []HookEntryConfig      `json:"hooks,omitempty"`
	Modules       []ModuleEntryConfig    `json:"modules"`
}

// ModulesLoadOptions configures loading an external modules JSON configuration file.
type ModulesLoadOptions struct {
	Path        string
	RequireFile bool
}

// LoadModulesConfig reads and decodes aicp_modules.json without failing when an optional
// default path does not exist on disk.
func LoadModulesConfig(ctx context.Context, opts ModulesLoadOptions) (cfg ModulesConfig, found bool, err error) {
	if err := ctx.Err(); err != nil {
		return ModulesConfig{}, false, err
	}
	trimmed := strings.TrimSpace(opts.Path)
	if trimmed == "" {
		return ModulesConfig{}, false, nil
	}

	f, err := os.Open(trimmed)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !opts.RequireFile {
			return ModulesConfig{}, false, nil
		}
		return ModulesConfig{}, false, fmt.Errorf("open modules config %q: %w", trimmed, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close modules config %q: %w", trimmed, closeErr)
		}
	}()

	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	if err := dec.Decode(&cfg); err != nil {
		return ModulesConfig{}, false, fmt.Errorf("decode modules config %q: %w", trimmed, err)
	}
	for i := range cfg.Modules {
		if strings.TrimSpace(cfg.Modules[i].Source) == "" {
			cfg.Modules[i].Source = "config:" + trimmed
		}
	}
	return cfg, true, nil
}
