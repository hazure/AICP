package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/hazure/aicp/internal/storage"
)

const (
	// DefaultDepsRoot is the relative dependency root containing fex/, wine/, and dxvk/.
	DefaultDepsRoot = "deps"
	// DefaultDXVKSubDir is the soft-coded template pointing at extracted DXVK DLLs.
	DefaultDXVKSubDir = "${DEPS_ROOT}/dxvk"
)

var (
	// ErrMissingFEXRootFS indicates FEX_ROOTFS was not configured when path readiness validation is requested.
	ErrMissingFEXRootFS = errors.New("FEX_ROOTFS is not configured")
	// ErrFEXRootFSNotFound indicates the resolved FEX_ROOTFS target does not exist on disk.
	ErrFEXRootFSNotFound = errors.New("FEX_ROOTFS path not found")
)

// RuntimeEnvConfig declares soft-coded FEX-Emu, Wine/Proton, and DXVK environment settings.
// Relative paths resolve against BaseDir (or stay relative to repo/app root when BaseDir is empty),
// avoiding hardcoded host paths across Termux ARM64 and Wine/Windows builds.
type RuntimeEnvConfig struct {
	BaseDir                string            `json:"baseDir,omitempty"`
	DepsRoot               string            `json:"depsRoot,omitempty"`
	FEXRootFS              string            `json:"fexRootfs,omitempty"`
	FEXX87ReducedPrecision *bool             `json:"fexX87ReducedPrecision,omitempty"`
	WinePrefix             string            `json:"winePrefix,omitempty"`
	WineDLLOverrides       string            `json:"wineDllOverrides,omitempty"`
	DXVKDir                string            `json:"dxvkDir,omitempty"`
	Env                    map[string]string `json:"env,omitempty"`
}

// BuildEnvOptions customizes template expansion, path validation, and parent environment merging.
type BuildEnvOptions struct {
	BaseDir        string
	ExtraVars      map[string]string
	IncludeBaseEnv []string
	ValidatePaths  bool
}

// ReadinessCheck describes the existence status of one runtime dependency path.
type ReadinessCheck struct {
	Key    string `json:"key"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	IsDir  bool   `json:"isDir"`
	Detail string `json:"detail,omitempty"`
}

// RuntimeReadinessReport summarizes resolved FEX/Wine/DXVK paths and on-disk availability.
type RuntimeReadinessReport struct {
	Ready       bool              `json:"ready"`
	Checks      []ReadinessCheck  `json:"checks"`
	Missing     []string          `json:"missing,omitempty"`
	ResolvedEnv map[string]string `json:"resolvedEnv"`
}

// DefaultRuntimeEnvConfig returns soft-coded defaults with zero hardcoded absolute paths.
func DefaultRuntimeEnvConfig() RuntimeEnvConfig {
	return RuntimeEnvConfig{
		DepsRoot: DefaultDepsRoot,
		DXVKDir:  DefaultDXVKSubDir,
		Env:      map[string]string{},
	}
}

// BuildEnv resolves declared FEX/Wine/DXVK configuration into sorted `KEY=VALUE` pairs.
// Missing optional files on disk do not error unless ValidatePaths is enabled via BuildEnvWithOptions.
func (r RuntimeEnvConfig) BuildEnv() ([]string, error) {
	return r.BuildEnvWithOptions(BuildEnvOptions{})
}

// BuildEnvWithOptions resolves path templates, merges optional parent environment slices,
// and optionally enforces that FEX_ROOTFS and referenced runtime directories exist on disk.
func (r RuntimeEnvConfig) BuildEnvWithOptions(opts BuildEnvOptions) ([]string, error) {
	resolvedMap, _, err := r.resolveAll(opts)
	if err != nil {
		return nil, err
	}

	merged := make(map[string]string, len(opts.IncludeBaseEnv)+len(resolvedMap))
	for _, entry := range opts.IncludeBaseEnv {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.TrimSpace(k) != "" {
			merged[k] = v
		}
	}
	for k, v := range resolvedMap {
		merged[k] = v
	}

	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out, nil
}

// ValidateReadiness inspects configured dependency paths without hardcoding OS-specific locations.
func (r RuntimeEnvConfig) ValidateReadiness(opts BuildEnvOptions) (RuntimeReadinessReport, error) {
	resolvedMap, paths, err := r.resolvePathsOnly(opts)
	if err != nil {
		return RuntimeReadinessReport{}, err
	}

	checks := make([]ReadinessCheck, 0, len(paths))
	var missing []string
	for _, p := range paths {
		if strings.TrimSpace(p.Path) == "" {
			if p.Key == "FEX_ROOTFS" {
				missing = append(missing, p.Key)
				checks = append(checks, ReadinessCheck{
					Key:    p.Key,
					Path:   "",
					Exists: false,
					Detail: ErrMissingFEXRootFS.Error(),
				})
			}
			continue
		}
		info, statErr := os.Stat(p.Path)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				missing = append(missing, p.Key)
				checks = append(checks, ReadinessCheck{
					Key:    p.Key,
					Path:   p.Path,
					Exists: false,
					Detail: "path does not exist",
				})
				continue
			}
			return RuntimeReadinessReport{}, fmt.Errorf("stat runtime path %s (%q): %w", p.Key, p.Path, statErr)
		}
		checks = append(checks, ReadinessCheck{
			Key:    p.Key,
			Path:   p.Path,
			Exists: true,
			IsDir:  info.IsDir(),
		})
	}

	return RuntimeReadinessReport{
		Ready:       len(missing) == 0,
		Checks:      checks,
		Missing:     missing,
		ResolvedEnv: resolvedMap,
	}, nil
}

// BuildRuntimeEnv resolves Runtime using Config's soft-coded roots as template context.
func (c Config) BuildRuntimeEnv(opts BuildEnvOptions) ([]string, error) {
	mergedOpts := opts
	if strings.TrimSpace(mergedOpts.BaseDir) == "" && strings.TrimSpace(c.Runtime.BaseDir) == "" {
		mergedOpts.BaseDir = strings.TrimSpace(c.WineHostRoot)
	}
	vars := make(map[string]string, 4+len(opts.ExtraVars))
	if strings.TrimSpace(c.GamesRoot) != "" {
		vars["GAMES_ROOT"] = c.GamesRoot
	}
	if strings.TrimSpace(c.ModsRoot) != "" {
		vars["MODS_ROOT"] = c.ModsRoot
	}
	if strings.TrimSpace(c.ConfigRoot) != "" {
		vars["CONFIG_ROOT"] = c.ConfigRoot
	}
	if strings.TrimSpace(c.LogsRoot) != "" {
		vars["LOGS_ROOT"] = c.LogsRoot
	}
	for k, v := range opts.ExtraVars {
		vars[k] = v
	}
	mergedOpts.ExtraVars = vars
	return c.Runtime.BuildEnvWithOptions(mergedOpts)
}

type pathProbe struct {
	Key      string
	Path     string
	Required bool
}

func (r RuntimeEnvConfig) resolveAll(opts BuildEnvOptions) (map[string]string, []pathProbe, error) {
	resolvedMap, probes, err := r.resolvePathsOnly(opts)
	if err != nil {
		return nil, nil, err
	}
	if opts.ValidatePaths {
		fexPath := strings.TrimSpace(resolvedMap["FEX_ROOTFS"])
		if fexPath == "" {
			return nil, nil, ErrMissingFEXRootFS
		}
		if _, statErr := os.Stat(fexPath); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, nil, fmt.Errorf("%w: %q", ErrFEXRootFSNotFound, fexPath)
			}
			return nil, nil, fmt.Errorf("stat FEX_ROOTFS %q: %w", fexPath, statErr)
		}
		for _, p := range probes {
			if !p.Required || p.Key == "FEX_ROOTFS" || strings.TrimSpace(p.Path) == "" {
				continue
			}
			if _, statErr := os.Stat(p.Path); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					return nil, nil, fmt.Errorf("runtime path %s not found: %q", p.Key, p.Path)
				}
				return nil, nil, fmt.Errorf("stat runtime path %s (%q): %w", p.Key, p.Path, statErr)
			}
		}
	}
	return resolvedMap, probes, nil
}

func (r RuntimeEnvConfig) resolvePathsOnly(opts BuildEnvOptions) (map[string]string, []pathProbe, error) {
	baseDir := strings.TrimSpace(opts.BaseDir)
	if baseDir == "" {
		baseDir = strings.TrimSpace(r.BaseDir)
	}
	if baseDir != "" {
		baseDir = storage.CleanCrossPlatform(baseDir)
	}

	vars := make(map[string]string, 8+len(opts.ExtraVars)+len(r.Env))
	for k, v := range opts.ExtraVars {
		vars[k] = v
	}
	if baseDir != "" {
		vars["BASE_DIR"] = baseDir
	}

	rawDeps := strings.TrimSpace(r.DepsRoot)
	if rawDeps == "" {
		rawDeps = DefaultDepsRoot
	}
	depsRoot, err := resolveRuntimePath(baseDir, rawDeps, vars)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve depsRoot: %w", err)
	}
	vars["DEPS_ROOT"] = depsRoot

	dxvkRaw := strings.TrimSpace(r.DXVKDir)
	if dxvkRaw == "" {
		dxvkRaw = DefaultDXVKSubDir
	}
	dxvkDir, err := resolveRuntimePath(baseDir, dxvkRaw, vars)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve dxvkDir: %w", err)
	}
	vars["DXVK_DIR"] = dxvkDir

	resolved := make(map[string]string, 4+len(r.Env))
	probes := []pathProbe{
		{Key: "DEPS_ROOT", Path: depsRoot, Required: false},
		{Key: "DXVK_DIR", Path: dxvkDir, Required: strings.Contains(strings.ToLower(r.WineDLLOverrides), "d3d11") || strings.Contains(strings.ToLower(r.WineDLLOverrides), "dxgi")},
	}

	var fexRootFS string
	if strings.TrimSpace(r.FEXRootFS) != "" {
		fexRootFS, err = resolveRuntimePath(baseDir, r.FEXRootFS, vars)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve FEX_ROOTFS: %w", err)
		}
		vars["FEX_ROOTFS"] = fexRootFS
		resolved["FEX_ROOTFS"] = fexRootFS
	}
	probes = append(probes, pathProbe{Key: "FEX_ROOTFS", Path: fexRootFS, Required: true})

	if r.FEXX87ReducedPrecision != nil {
		if *r.FEXX87ReducedPrecision {
			resolved["FEX_X87REDUCEDPRECISION"] = "1"
		} else {
			resolved["FEX_X87REDUCEDPRECISION"] = "0"
		}
	}

	if strings.TrimSpace(r.WinePrefix) != "" {
		winePrefix, err := resolveRuntimePath(baseDir, r.WinePrefix, vars)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve WINEPREFIX: %w", err)
		}
		vars["WINEPREFIX"] = winePrefix
		resolved["WINEPREFIX"] = winePrefix
		probes = append(probes, pathProbe{Key: "WINEPREFIX", Path: winePrefix, Required: true})
	}

	if strings.TrimSpace(r.WineDLLOverrides) != "" {
		resolved["WINEDLLOVERRIDES"] = strings.TrimSpace(r.WineDLLOverrides)
	}

	// Expand arbitrary extensible Env keys deterministically.
	extKeys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		extKeys = append(extKeys, k)
	}
	sort.Strings(extKeys)

	for _, rawKey := range extKeys {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			return nil, nil, fmt.Errorf("runtime env contains empty key")
		}
		if strings.ContainsRune(k, '=') {
			return nil, nil, fmt.Errorf("invalid runtime env key %q containing '='", k)
		}
		rawVal := r.Env[rawKey]
		expanded, expErr := expandTemplateVars(rawVal, vars)
		if expErr != nil {
			return nil, nil, fmt.Errorf("expand runtime env %q: %w", k, expErr)
		}
		if isPathRuntimeEnvKey(k) && strings.TrimSpace(expanded) != "" {
			pathVal, pathErr := resolveRuntimePath(baseDir, expanded, vars)
			if pathErr != nil {
				return nil, nil, fmt.Errorf("resolve path for env %q: %w", k, pathErr)
			}
			expanded = pathVal
			probes = appendOrReplaceProbe(probes, k, expanded)
		}
		vars[k] = expanded
		resolved[k] = expanded
	}

	return resolved, probes, nil
}

func appendOrReplaceProbe(probes []pathProbe, key, pathVal string) []pathProbe {
	for i := range probes {
		if probes[i].Key == key {
			probes[i].Path = pathVal
			return probes
		}
	}
	return append(probes, pathProbe{Key: key, Path: pathVal, Required: strings.EqualFold(key, "FEX_ROOTFS")})
}

func resolveRuntimePath(baseDir, raw string, vars map[string]string) (string, error) {
	expanded, err := expandTemplateVars(strings.TrimSpace(raw), vars)
	if err != nil {
		return "", err
	}
	expanded = strings.TrimSpace(expanded)
	if expanded == "" {
		return "", fmt.Errorf("resolved path is empty")
	}
	if storage.DetectPathStyle(expanded) != storage.StyleRelative {
		return storage.CleanCrossPlatform(expanded), nil
	}
	safeRel, err := storage.ValidateRelativePath(expanded)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(baseDir) == "" {
		return storage.CleanCrossPlatform(safeRel), nil
	}
	return storage.JoinCrossPlatform(baseDir, safeRel)
}

func expandTemplateVars(raw string, vars map[string]string) (string, error) {
	current := raw
	for pass := 0; pass < 8; pass++ {
		changed := false
		var out strings.Builder
		i := 0
		for i < len(current) {
			if i+2 < len(current) && current[i] == '$' && current[i+1] == '{' {
				end := strings.IndexByte(current[i+2:], '}')
				if end >= 0 {
					name := strings.TrimSpace(current[i+2 : i+2+end])
					val, ok := vars[name]
					if !ok {
						return "", fmt.Errorf("unknown template variable ${%s}", name)
					}
					out.WriteString(val)
					i = i + 2 + end + 1
					changed = true
					continue
				}
			}
			out.WriteByte(current[i])
			i++
		}
		current = out.String()
		if !changed {
			return current, nil
		}
	}
	return "", fmt.Errorf("template variable expansion exceeded depth limit (possible cycle in %q)", raw)
}

func isPathRuntimeEnvKey(key string) bool {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "FEX_ROOTFS", "WINEPREFIX", "WINE_ROOT", "PROTON_PATH", "DXVK_STATE_CACHE_PATH", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME":
		return true
	default:
		return false
	}
}

func mergeRuntimeEnvConfig(dst *RuntimeEnvConfig, src RuntimeEnvConfig) {
	if strings.TrimSpace(src.BaseDir) != "" {
		dst.BaseDir = strings.TrimSpace(src.BaseDir)
	}
	if strings.TrimSpace(src.DepsRoot) != "" {
		dst.DepsRoot = strings.TrimSpace(src.DepsRoot)
	}
	if strings.TrimSpace(src.FEXRootFS) != "" {
		dst.FEXRootFS = strings.TrimSpace(src.FEXRootFS)
	}
	if src.FEXX87ReducedPrecision != nil {
		v := *src.FEXX87ReducedPrecision
		dst.FEXX87ReducedPrecision = &v
	}
	if strings.TrimSpace(src.WinePrefix) != "" {
		dst.WinePrefix = strings.TrimSpace(src.WinePrefix)
	}
	if strings.TrimSpace(src.WineDLLOverrides) != "" {
		dst.WineDLLOverrides = strings.TrimSpace(src.WineDLLOverrides)
	}
	if strings.TrimSpace(src.DXVKDir) != "" {
		dst.DXVKDir = strings.TrimSpace(src.DXVKDir)
	}
	for k, v := range src.Env {
		if dst.Env == nil {
			dst.Env = map[string]string{}
		}
		dst.Env[k] = v
	}
}

func applyRuntimeEnvOverrides(dst *RuntimeEnvConfig, prefix string, lookup func(string) (string, bool)) {
	applyStr := func(keys []string, target *string) {
		for _, key := range keys {
			if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
				*target = strings.TrimSpace(v)
			}
		}
	}

	applyStr([]string{prefix + "RUNTIME_BASE_DIR"}, &dst.BaseDir)
	applyStr([]string{prefix + "DEPS_ROOT"}, &dst.DepsRoot)
	applyStr([]string{prefix + "DXVK_DIR"}, &dst.DXVKDir)
	applyStr([]string{"FEX_ROOTFS", prefix + "FEX_ROOTFS"}, &dst.FEXRootFS)
	applyStr([]string{"WINEPREFIX", prefix + "WINEPREFIX"}, &dst.WinePrefix)
	applyStr([]string{"WINEDLLOVERRIDES", prefix + "WINEDLLOVERRIDES"}, &dst.WineDLLOverrides)

	for _, key := range []string{"FEX_X87REDUCEDPRECISION", prefix + "FEX_X87REDUCEDPRECISION"} {
		if raw, ok := lookup(key); ok && strings.TrimSpace(raw) != "" {
			if parsed, err := parseEnvBool(strings.TrimSpace(raw)); err == nil {
				v := parsed
				dst.FEXX87ReducedPrecision = &v
			}
		}
	}

	// Explicit process env overrides any extensible key already declared in config.Env.
	for k := range dst.Env {
		if v, ok := lookup(k); ok && strings.TrimSpace(v) != "" {
			dst.Env[k] = strings.TrimSpace(v)
		}
	}
}

func parseEnvBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return strconv.ParseBool(raw)
	}
}
