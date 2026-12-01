// Package config loads soft-coded runtime configuration from defaults, optional JSON files,
// and environment variables without embedding hardcoded absolute paths.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/storage"
)

// DefaultEnvPrefix is the environment variable namespace for AICP configuration overrides.
const DefaultEnvPrefix = "AICP_"

// DefaultModulesConfigName is the soft-coded default filename for runtime module overrides.
const DefaultModulesConfigName = "aicp_modules.json"

// Config holds soft-coded paths, runtime toggles, performance tunables, and registry controls.
type Config struct {
	GameDir           string            `json:"gameDir"`
	GamesRoot         string            `json:"gamesRoot"`
	ModsRoot          string            `json:"modsRoot"`
	ConfigRoot        string            `json:"configRoot"`
	LogsRoot          string            `json:"logsRoot"`
	StubName          string            `json:"stubName"`
	ModulesConfigPath string            `json:"modulesConfigPath"`
	DisabledModules   []string          `json:"disabledModules"`
	ProtectedPaths    []string          `json:"protectedPaths,omitempty"`
	WineDrivePrefix   string            `json:"wineDrivePrefix"`
	WineHostRoot      string            `json:"wineHostRoot"`
	Concurrency       int               `json:"concurrency,omitempty"`
	StreamBufferSize  int               `json:"streamBufferSize,omitempty"`
	EnableProgress    bool              `json:"enableProgress,omitempty"`
	Runtime           RuntimeEnvConfig  `json:"runtime,omitempty"`
	Extra             map[string]string `json:"extra,omitempty"`
}

// LoadOptions configures soft-coded config loading and env resolution.
type LoadOptions struct {
	ConfigPath  string
	EnvPrefix   string
	LookupEnv   func(string) (string, bool)
	RequireFile bool
}

// DefaultConfig returns relative, platform-neutral baseline settings.
func DefaultConfig() Config {
	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}
	return Config{
		GameDir:           "",
		GamesRoot:         "Games",
		ModsRoot:          "Mods",
		ConfigRoot:        "config",
		LogsRoot:          "logs",
		StubName:          "stub.exe",
		ModulesConfigPath: DefaultModulesConfigName,
		DisabledModules:   []string{},
		ProtectedPaths:    []string{},
		WineDrivePrefix:   "Z:",
		WineHostRoot:      "",
		Concurrency:       workers,
		StreamBufferSize:  perf.DefaultBufferSize,
		EnableProgress:    false,
		Runtime:           DefaultRuntimeEnvConfig(),
		Extra:             map[string]string{},
	}
}

// Load merges DefaultConfig -> optional JSON file -> environment variables.
// Returns non-fatal warnings separately so callers can route them to stderr.
func Load(_ context.Context, opts LoadOptions) (Config, []string, error) {
	cfg := DefaultConfig()
	var warnings []string

	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	prefix := opts.EnvPrefix
	if strings.TrimSpace(prefix) == "" {
		prefix = DefaultEnvPrefix
	}

	cfgPath := strings.TrimSpace(opts.ConfigPath)
	explicitPath := cfgPath != ""
	if cfgPath == "" {
		if envPath, ok := lookup(prefix + "CONFIG"); ok && strings.TrimSpace(envPath) != "" {
			cfgPath = strings.TrimSpace(envPath)
			explicitPath = true
		}
	}

	if cfgPath != "" {
		if err := loadJSONConfigFile(&cfg, cfgPath); err != nil {
			if errors.Is(err, os.ErrNotExist) && !opts.RequireFile && !explicitPath {
				warnings = append(warnings, fmt.Sprintf("config file %q not found; using defaults", cfgPath))
			} else {
				return Config{}, warnings, err
			}
		}
	}

	applyEnvOverrides(&cfg, prefix, lookup)
	if cfg.Concurrency < 1 {
		cfg.Concurrency = 1
	}
	cfg.StreamBufferSize = perf.ClampBufferSize(cfg.StreamBufferSize)
	return cfg, warnings, nil
}

// PathResolver builds a storage.PathResolver configured from Config.
func (c Config) PathResolver() *storage.PathResolver {
	return storage.NewPathResolver(storage.ResolverConfig{
		GamesRoot:       c.GamesRoot,
		ModsRoot:        c.ModsRoot,
		ConfigRoot:      c.ConfigRoot,
		LogsRoot:        c.LogsRoot,
		WineDrivePrefix: c.WineDrivePrefix,
		WineHostRoot:    c.WineHostRoot,
	})
}

func loadJSONConfigFile(cfg *Config, cfgPath string) (err error) {
	f, err := os.Open(cfgPath)
	if err != nil {
		return fmt.Errorf("read config file %q: %w", cfgPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close config file %q: %w", cfgPath, closeErr)
		}
	}()

	var fileCfg Config
	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	if err := dec.Decode(&fileCfg); err != nil {
		return fmt.Errorf("parse config file %q: %w", cfgPath, err)
	}
	mergeConfigFields(cfg, fileCfg)
	return nil
}

func mergeConfigFields(cfg *Config, fileCfg Config) {
	if fileCfg.GameDir != "" {
		cfg.GameDir = fileCfg.GameDir
	}
	if fileCfg.GamesRoot != "" {
		cfg.GamesRoot = fileCfg.GamesRoot
	}
	if fileCfg.ModsRoot != "" {
		cfg.ModsRoot = fileCfg.ModsRoot
	}
	if fileCfg.ConfigRoot != "" {
		cfg.ConfigRoot = fileCfg.ConfigRoot
	}
	if fileCfg.LogsRoot != "" {
		cfg.LogsRoot = fileCfg.LogsRoot
	}
	if fileCfg.StubName != "" {
		cfg.StubName = fileCfg.StubName
	}
	if fileCfg.ModulesConfigPath != "" {
		cfg.ModulesConfigPath = fileCfg.ModulesConfigPath
	}
	if len(fileCfg.DisabledModules) > 0 {
		cfg.DisabledModules = append([]string(nil), fileCfg.DisabledModules...)
	}
	if len(fileCfg.ProtectedPaths) > 0 {
		cfg.ProtectedPaths = append([]string(nil), fileCfg.ProtectedPaths...)
	}
	if fileCfg.WineDrivePrefix != "" {
		cfg.WineDrivePrefix = fileCfg.WineDrivePrefix
	}
	if fileCfg.WineHostRoot != "" {
		cfg.WineHostRoot = fileCfg.WineHostRoot
	}
	if fileCfg.Concurrency > 0 {
		cfg.Concurrency = fileCfg.Concurrency
	}
	if fileCfg.StreamBufferSize > 0 {
		cfg.StreamBufferSize = fileCfg.StreamBufferSize
	}
	if fileCfg.EnableProgress {
		cfg.EnableProgress = true
	}
	mergeRuntimeEnvConfig(&cfg.Runtime, fileCfg.Runtime)
	for k, v := range fileCfg.Extra {
		if cfg.Extra == nil {
			cfg.Extra = map[string]string{}
		}
		cfg.Extra[k] = v
	}
}

func applyEnvOverrides(cfg *Config, prefix string, lookup func(string) (string, bool)) {
	applyStr := func(key string, dst *string) {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			*dst = strings.TrimSpace(v)
		}
	}

	// Legacy Python variable AIC_GAME_DIR is supported as fallback before AICP_GAME_DIR.
	applyStr("AIC_GAME_DIR", &cfg.GameDir)
	applyStr(prefix+"GAME_DIR", &cfg.GameDir)
	applyStr(prefix+"GAMES_ROOT", &cfg.GamesRoot)
	applyStr(prefix+"MODS_ROOT", &cfg.ModsRoot)
	applyStr(prefix+"CONFIG_ROOT", &cfg.ConfigRoot)
	applyStr(prefix+"LOGS_ROOT", &cfg.LogsRoot)
	applyStr(prefix+"STUB_NAME", &cfg.StubName)
	applyStr(prefix+"MODULES_CONFIG", &cfg.ModulesConfigPath)
	applyStr(prefix+"WINE_DRIVE_PREFIX", &cfg.WineDrivePrefix)
	applyStr(prefix+"WINE_HOST_ROOT", &cfg.WineHostRoot)

	if rawConc, ok := lookup(prefix + "CONCURRENCY"); ok && strings.TrimSpace(rawConc) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(rawConc)); err == nil && parsed > 0 {
			cfg.Concurrency = parsed
		}
	}
	if rawBuf, ok := lookup(prefix + "STREAM_BUFFER_SIZE"); ok && strings.TrimSpace(rawBuf) != "" {
		if parsed, err := strconv.Atoi(strings.TrimSpace(rawBuf)); err == nil && parsed > 0 {
			cfg.StreamBufferSize = parsed
		}
	}
	if rawProg, ok := lookup(prefix + "PROGRESS"); ok && strings.TrimSpace(rawProg) != "" {
		if parsed, err := strconv.ParseBool(strings.TrimSpace(rawProg)); err == nil {
			cfg.EnableProgress = parsed
		}
	}

	if rawProt, ok := lookup(prefix + "PROTECTED_PATHS"); ok {
		parts := strings.Split(rawProt, ",")
		var cleaned []string
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		if len(cleaned) > 0 {
			cfg.ProtectedPaths = cleaned
		}
	}

	if rawDis, ok := lookup(prefix + "DISABLED_MODULES"); ok {
		parts := strings.Split(rawDis, ",")
		var cleaned []string
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		if len(cleaned) > 0 {
			cfg.DisabledModules = cleaned
		}
	}

	applyRuntimeEnvOverrides(&cfg.Runtime, prefix, lookup)
}
