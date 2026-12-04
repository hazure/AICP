// Command aicr provides the standalone Bionic Wine + Native DAC runtime orchestrator CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/hazure/aicp/internal/runtime"
)

// Dependencies allows unit tests to inject mocked probe/runner/stop handlers.
type Dependencies struct {
	Probe  runtime.SystemProbe
	Runner runtime.CommandRunner
	StopFn func(pidFile string) (int, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	code := Run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.LookupEnv, Dependencies{})
	os.Exit(code)
}

// Run executes the aicr CLI with injected streams, env lookup, and runtime dependencies.
func Run(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	lookupEnv func(string) (string, bool),
	deps Dependencies,
) int {
	wantJSON := parseBoolFlag(args, "json")
	emitter := runtime.NewNDJSONEmitter(stdout, stderr, wantJSON)

	subcmd, subArgs := extractSubcommand(args)
	if subcmd == "" {
		if parseBoolFlag(args, "help") || hasExactFlag(args, "-h") {
			return runHelp(emitter, false)
		}
		return runHelp(emitter, true)
	}
	if subcmd == "help" || subcmd == "-h" || subcmd == "--help" {
		return runHelp(emitter, false)
	}

	switch subcmd {
	case "probe":
		return runProbe(emitter, subArgs, lookupEnv, deps)
	case "init":
		return runInit(ctx, emitter, subArgs, lookupEnv, deps)
	case "launch":
		return runLaunch(ctx, emitter, subArgs, lookupEnv, deps)
	case "layout":
		return runLayout(emitter, subArgs, lookupEnv)
	case "verify-components":
		return runVerifyComponents(emitter, subArgs, lookupEnv)
	case "stop":
		return runStop(emitter, subArgs, lookupEnv, deps)
	default:
		if err := emitter.EmitError(subcmd, "UNKNOWN_COMMAND", fmt.Sprintf("unknown subcommand %q", subcmd), "supported: probe, init, launch, verify-components, stop", nil); err != nil {
			return 2
		}
		return 2
	}
}

func runHelp(emitter *runtime.NDJSONEmitter, noCommand bool) int {
	usage := "Usage: aicr <probe|init|launch|layout|verify-components|stop> [--json] [options]"
	if noCommand {
		if err := emitter.EmitError("aicr", "MISSING_COMMAND", "subcommand is required", usage, nil); err != nil {
			return 2
		}
		return 2
	}
	if err := emitter.EmitResult("help", map[string]any{
		"usage":       usage,
		"subcommands": []string{"probe", "init", "launch", "layout", "verify-components", "stop"},
	}, usage); err != nil {
		return 1
	}
	return 0
}

func runProbe(
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
	deps Dependencies,
) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	vendorHint := fs.String("vendor", envOrDefault(lookupEnv, "AICL_GPU_VENDOR", ""), "GPU vendor hint")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("probe", "INVALID_ARGS", "failed parsing probe flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	probe := deps.Probe
	if probe == nil {
		probe = runtime.OSProbe{LookupEnv: lookupEnv}
	}
	opts := runtime.DefaultGpuProbeOptions(*runtimeDir)
	opts.VendorHint = *vendorHint
	res := runtime.ProbeGPU(probe, opts)
	human := fmt.Sprintf("gpu=%s hasKgsl=%v icd=%s sysVulkan=%s", res.DriverKind, res.HasKGSL, res.ICDPath, res.SystemVulkanLib)
	if err := emitter.EmitResult("probe", res, human); err != nil {
		return 2
	}
	return 0
}

func runInit(
	ctx context.Context,
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
	deps Dependencies,
) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	configPath := fs.String("config", "", "path to SessionConfig JSON file")
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	prefixDir := fs.String("prefix", envOrDefault(lookupEnv, "AICR_WINE_PREFIX_DIR", ""), "Writable Wine prefix directory")
	dxvkDir := fs.String("dxvk-dir", envOrDefault(lookupEnv, "AICR_DXVK_DIR", ""), "Optional DXVK DLL directory")
	translator := fs.String("translator", envOrDefault(lookupEnv, runtime.EnvTranslatorMode, runtime.TranslatorBox64), "Translator mode (box64)")
	box64Dir := fs.String("box64-dir", envOrDefault(lookupEnv, runtime.EnvBox64Dir, ""), "Optional Box64 DLL/runtime directory")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("init", "INVALID_ARGS", "failed parsing init flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	var cfg runtime.SessionConfig
	if strings.TrimSpace(*configPath) != "" {
		loaded, err := loadSessionConfigFile(*configPath)
		if err != nil {
			_ = emitter.EmitError("init", "CONFIG_LOAD_FAILED", err.Error(), "", nil)
			return 1
		}
		cfg = loaded
	}
	visited := visitedFlags(fs)
	if cfg.SessionID == "" {
		cfg.SessionID = "init"
	}
	if visited["runtime-dir"] || cfg.WineRuntimeDir == "" {
		cfg.WineRuntimeDir = *runtimeDir
	}
	if visited["prefix"] || cfg.WinePrefixDir == "" {
		cfg.WinePrefixDir = *prefixDir
	}
	if visited["dxvk-dir"] || cfg.DXVKDir == "" {
		cfg.DXVKDir = *dxvkDir
	}
	if visited["translator"] || cfg.Translator == "" {
		cfg.Translator = *translator
	}
	if visited["box64-dir"] || cfg.Box64Dir == "" {
		cfg.Box64Dir = *box64Dir
	}

	probe := deps.Probe
	if probe == nil {
		probe = runtime.OSProbe{LookupEnv: lookupEnv}
	}
	gpu := runtime.ProbeGPU(probe, runtime.DefaultGpuProbeOptions(cfg.WineRuntimeDir))
	execPrep := runtime.PrepareRuntimeExecutables(cfg)
	var vulkanShimDir string
	if strings.TrimSpace(cfg.WinePrefixDir) != "" {
		candidateShim := filepath.Join(cfg.WinePrefixDir, ".aicl_vulkan_shim")
		targetLib := strings.TrimSpace(gpu.SystemVulkanLib)
		if targetLib == "" {
			targetLib = runtime.DefaultAndroidVulkanLoaderPath
		}
		if _, shimErr := runtime.EnsureVulkanShimDir(candidateShim, targetLib); shimErr != nil {
			emitter.Logf("[WARN] failed preparing vulkan shim dir %s: %v", candidateShim, shimErr)
		} else {
			vulkanShimDir = candidateShim
		}
	}
	var selfLibDir string
	if exePath, exeErr := os.Executable(); exeErr == nil && strings.TrimSpace(exePath) != "" {
		selfLibDir = filepath.Dir(exePath)
	}
	baseEnvMap := collectBaseEnv(lookupEnv)
	builtEnv, err := runtime.BuildBox64Env(runtime.Box64EnvOptions{
		Session:        cfg,
		GPU:            gpu,
		BaseEnv:        baseEnvMap,
		VulkanShimDir:  vulkanShimDir,
		SelfLibDir:     selfLibDir,
		WineLoaderPath: execPrep.WineLoaderPath,
		WineServerPath: execPrep.WineServerPath,
		Box64Dir:       cfg.Box64Dir,
	})
	if err != nil {
		_ = emitter.EmitError("init", "ENV_BUILD_FAILED", err.Error(), "", nil)
		return 1
	}

	sup := runtime.NewSupervisor(deps.Runner, probe, runtime.NewRegistry(), emitter)
	initialized, err := sup.InitPrefix(ctx, cfg, builtEnv.EnvSlice)
	if err != nil {
		_ = emitter.EmitError("init", "PREFIX_INIT_FAILED", err.Error(), "", nil)
		return 2
	}
	dxvkReport, err := runtime.MountDXVK(cfg.DXVKDir, cfg.WinePrefixDir, cfg.DXVKDLLs)
	if err != nil {
		_ = emitter.EmitError("init", "DXVK_MOUNT_FAILED", err.Error(), "", nil)
		return 2
	}

	payload := map[string]any{
		"prefixInitialized": initialized,
		"winePrefixDir":     cfg.WinePrefixDir,
		"gpu":               gpu,
		"dxvk":              dxvkReport,
	}
	if err := emitter.EmitResult("init", payload, fmt.Sprintf("prefix=%s initialized=%v", cfg.WinePrefixDir, initialized)); err != nil {
		return 2
	}
	return 0
}

func runLaunch(
	ctx context.Context,
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
	deps Dependencies,
) int {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	configPath := fs.String("config", "", "path to SessionConfig JSON file")
	sessionID := fs.String("session-id", envOrDefault(lookupEnv, runtime.EnvDACSessionID, "default-session"), "DAC session ID")
	displaySocket := fs.String("display-socket", envOrDefault(lookupEnv, runtime.EnvDACSocket, ""), "DAC display Unix socket path")
	inputSocket := fs.String("input-socket", envOrDefault(lookupEnv, runtime.EnvDACInputSocket, ""), "DAC input Unix socket path")
	fullscreen := fs.Bool("fullscreen", envOrDefault(lookupEnv, runtime.EnvDACFullscreen, "1") != "0", "Enable fullscreen DAC mode")
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	prefixDir := fs.String("prefix", envOrDefault(lookupEnv, "AICR_WINE_PREFIX_DIR", ""), "Writable Wine prefix directory")
	gameDir := fs.String("game-dir", envOrDefault(lookupEnv, "AIC_GAME_DIR", ""), "Game root directory")
	exePath := fs.String("exe", envOrDefault(lookupEnv, "AICR_GAME_EXE", ""), "Target executable path")
	dxvkDir := fs.String("dxvk-dir", envOrDefault(lookupEnv, "AICR_DXVK_DIR", ""), "Optional DXVK DLL directory")
	translator := fs.String("translator", envOrDefault(lookupEnv, runtime.EnvTranslatorMode, runtime.TranslatorBox64), "Translator mode (box64)")
	box64Dir := fs.String("box64-dir", envOrDefault(lookupEnv, runtime.EnvBox64Dir, ""), "Optional Box64 DLL/runtime directory")
	componentManifest := fs.String("component-manifest", envOrDefault(lookupEnv, runtime.EnvComponentManifest, ""), "Optional component checksum manifest path")
	pidFile := fs.String("pid-file", envOrDefault(lookupEnv, "AICR_PID_FILE", ""), "Optional PID file path for stop")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("launch", "INVALID_ARGS", "failed parsing launch flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	var cfg runtime.SessionConfig
	hasConfig := strings.TrimSpace(*configPath) != ""
	if hasConfig {
		loaded, err := loadSessionConfigFile(*configPath)
		if err != nil {
			_ = emitter.EmitError("launch", "CONFIG_LOAD_FAILED", err.Error(), "", nil)
			return 1
		}
		cfg = loaded
	}
	visited := visitedFlags(fs)
	if visited["session-id"] || cfg.SessionID == "" {
		cfg.SessionID = *sessionID
	}
	if visited["display-socket"] || cfg.DisplaySocketPath == "" {
		cfg.DisplaySocketPath = *displaySocket
	}
	if visited["input-socket"] || cfg.InputSocketPath == "" {
		cfg.InputSocketPath = *inputSocket
	}
	if visited["fullscreen"] || !hasConfig {
		cfg.Fullscreen = *fullscreen
	}
	if visited["runtime-dir"] || cfg.WineRuntimeDir == "" {
		cfg.WineRuntimeDir = *runtimeDir
	}
	if visited["prefix"] || cfg.WinePrefixDir == "" {
		cfg.WinePrefixDir = *prefixDir
	}
	if visited["game-dir"] || cfg.GameRootDir == "" {
		cfg.GameRootDir = *gameDir
	}
	if visited["exe"] || cfg.ExecutablePath == "" {
		cfg.ExecutablePath = *exePath
	}
	if visited["dxvk-dir"] || cfg.DXVKDir == "" {
		cfg.DXVKDir = *dxvkDir
	}
	if visited["translator"] || cfg.Translator == "" {
		cfg.Translator = *translator
	}
	if visited["box64-dir"] || cfg.Box64Dir == "" {
		cfg.Box64Dir = *box64Dir
	}
	if visited["component-manifest"] || cfg.ComponentManifestPath == "" {
		cfg.ComponentManifestPath = *componentManifest
	}
	if visited["pid-file"] || cfg.PIDFilePath == "" {
		cfg.PIDFilePath = *pidFile
	}
	if strings.TrimSpace(cfg.DisplayBackend) == "" {
		cfg.DisplayBackend = envOrDefault(lookupEnv, "AICL_DISPLAY_BACKEND", "")
	}
	if strings.TrimSpace(cfg.DACLayerDir) == "" {
		cfg.DACLayerDir = envOrDefault(lookupEnv, "AICL_DAC_LAYER_DIR", "")
	}

	probe := deps.Probe
	if probe == nil {
		probe = runtime.OSProbe{LookupEnv: lookupEnv}
	}
	sup := runtime.NewSupervisor(deps.Runner, probe, runtime.NewRegistry(), emitter)
	baseEnv := collectBaseEnv(lookupEnv)
	res, err := sup.Launch(ctx, cfg, baseEnv)
	if err != nil {
		code := "LAUNCH_FAILED"
		details := ""
		exitStatus := 2
		var verifyErr *runtime.ComponentVerifyError
		if errors.As(err, &verifyErr) {
			code = "COMPONENT_HASH_MISMATCH"
			details = "uninstall_and_reinstall_required"
			exitStatus = 1
			_ = emitter.EmitError("launch", code, verifyErr.Error(), details, verifyErr)
			return exitStatus
		}
		if strings.Contains(err.Error(), "is required") || strings.Contains(err.Error(), "must not") {
			code = "VALIDATION_FAILED"
			exitStatus = 1
		}
		_ = emitter.EmitError("launch", code, err.Error(), details, res)
		return exitStatus
	}
	if err := emitter.EmitResult("launch", res, fmt.Sprintf("session=%s exitCode=%d", res.SessionID, res.ExitCode)); err != nil {
		return 2
	}
	return 0
}

func runVerifyComponents(
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
) int {
	fs := flag.NewFlagSet("verify-components", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	configPath := fs.String("config", "", "path to SessionConfig JSON file")
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	dxvkDir := fs.String("dxvk-dir", envOrDefault(lookupEnv, "AICR_DXVK_DIR", ""), "Optional DXVK DLL directory")
	box64Dir := fs.String("box64-dir", envOrDefault(lookupEnv, runtime.EnvBox64Dir, ""), "Optional Box64 DLL/runtime directory")
	dacLayerDir := fs.String("dac-layer-dir", envOrDefault(lookupEnv, "AICL_DAC_LAYER_DIR", ""), "Optional DAC Vulkan layer directory")
	componentManifest := fs.String("component-manifest", envOrDefault(lookupEnv, runtime.EnvComponentManifest, ""), "Optional component checksum manifest path")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("verify-components", "INVALID_ARGS", "failed parsing verify-components flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	var cfg runtime.SessionConfig
	if strings.TrimSpace(*configPath) != "" {
		loaded, err := loadSessionConfigFile(*configPath)
		if err != nil {
			_ = emitter.EmitError("verify-components", "CONFIG_LOAD_FAILED", err.Error(), "", nil)
			return 1
		}
		cfg = loaded
	}
	visited := visitedFlags(fs)
	if visited["runtime-dir"] || cfg.WineRuntimeDir == "" {
		cfg.WineRuntimeDir = *runtimeDir
	}
	if visited["dxvk-dir"] || cfg.DXVKDir == "" {
		cfg.DXVKDir = *dxvkDir
	}
	if visited["box64-dir"] || cfg.Box64Dir == "" {
		cfg.Box64Dir = *box64Dir
	}
	if visited["dac-layer-dir"] || cfg.DACLayerDir == "" {
		cfg.DACLayerDir = *dacLayerDir
	}
	if visited["component-manifest"] || cfg.ComponentManifestPath == "" {
		cfg.ComponentManifestPath = *componentManifest
	}

	report, err := runtime.VerifyRuntimeComponents(cfg, collectBaseEnv(lookupEnv))
	if err != nil {
		var verifyErr *runtime.ComponentVerifyError
		if errors.As(err, &verifyErr) {
			_ = emitter.EmitError("verify-components", "COMPONENT_HASH_MISMATCH", verifyErr.Error(), "uninstall_and_reinstall_required", verifyErr)
			return 1
		}
		_ = emitter.EmitError("verify-components", "COMPONENT_VERIFY_FAILED", err.Error(), "uninstall_and_reinstall_required", nil)
		return 1
	}
	if err := emitter.EmitResult("verify-components", report, fmt.Sprintf("verified=%d", report.VerifiedCount)); err != nil {
		return 2
	}
	return 0
}

func runLayout(
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
) int {
	fs := flag.NewFlagSet("layout", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	outPath := fs.String("out", "", "optional path to write self-describing layout.json atomically")
	manifestPath := fs.String("manifest", envOrDefault(lookupEnv, runtime.EnvComponentManifest, ""), "optional deps_manifest.json path")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("layout", "INVALID_ARGS", "failed parsing layout flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	desc, err := runtime.BuildComponentLayoutDescriptor(*manifestPath)
	if err != nil {
		_ = emitter.EmitError("layout", "LAYOUT_BUILD_FAILED", err.Error(), "", nil)
		return 1
	}
	if strings.TrimSpace(*outPath) != "" {
		if writeErr := runtime.WriteComponentLayoutAtomic(*outPath, desc); writeErr != nil {
			_ = emitter.EmitError("layout", "LAYOUT_WRITE_FAILED", writeErr.Error(), "", nil)
			return 2
		}
	}
	if err := emitter.EmitResult("layout", desc, fmt.Sprintf("component=%s version=%s actions=%d groups=%d", desc.ComponentID, desc.Version, len(desc.Home.Actions), len(desc.Settings.Groups))); err != nil {
		return 2
	}
	return 0
}

func runStop(
	emitter *runtime.NDJSONEmitter,
	args []string,
	lookupEnv func(string) (string, bool),
	deps Dependencies,
) int {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output NDJSON to stdout")
	configPath := fs.String("config", "", "path to SessionConfig JSON file")
	pidFile := fs.String("pid-file", envOrDefault(lookupEnv, "AICR_PID_FILE", ""), "PID file path to terminate")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("stop", "INVALID_ARGS", "failed parsing stop flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	var cfg runtime.SessionConfig
	if strings.TrimSpace(*configPath) != "" {
		loaded, err := loadSessionConfigFile(*configPath)
		if err != nil {
			_ = emitter.EmitError("stop", "CONFIG_LOAD_FAILED", err.Error(), "", nil)
			return 1
		}
		cfg = loaded
	}
	visited := visitedFlags(fs)
	resolvedPIDFile := cfg.PIDFilePath
	if visited["pid-file"] || resolvedPIDFile == "" {
		resolvedPIDFile = *pidFile
	}

	if strings.TrimSpace(resolvedPIDFile) == "" {
		_ = emitter.EmitError("stop", "PID_FILE_REQUIRED", "--pid-file is required", "", nil)
		return 1
	}

	stopFn := deps.StopFn
	if stopFn == nil {
		stopFn = runtime.StopSessionByPIDFile
	}
	pid, err := stopFn(resolvedPIDFile)
	if err != nil {
		_ = emitter.EmitError("stop", "STOP_FAILED", err.Error(), "", map[string]any{"pid": pid, "pidFile": resolvedPIDFile})
		return 2
	}
	if err := emitter.EmitResult("stop", map[string]any{"stopped": true, "pid": pid, "pidFile": resolvedPIDFile}, fmt.Sprintf("stopped pid=%d", pid)); err != nil {
		return 2
	}
	return 0
}

func loadSessionConfigFile(path string) (runtime.SessionConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return runtime.SessionConfig{}, fmt.Errorf("read session config %s: %w", path, err)
	}
	var cfg runtime.SessionConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return runtime.SessionConfig{}, fmt.Errorf("parse session config %s: %w", path, err)
	}
	return cfg, nil
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})
	return visited
}

func hasExactFlag(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func parseBoolFlag(args []string, name string) bool {
	val := false
	longFlag := "--" + name
	shortFlag := "-" + name
	for _, a := range args {
		if a == "--" {
			break
		}
		switch {
		case a == longFlag || a == shortFlag:
			val = true
		case strings.HasPrefix(a, longFlag+"="):
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, longFlag+"=")))
			val = v == "" || v == "1" || v == "true" || v == "yes"
		case strings.HasPrefix(a, shortFlag+"="):
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, shortFlag+"=")))
			val = v == "" || v == "1" || v == "true" || v == "yes"
		}
	}
	return val
}

func isAICRBoolFlag(token string) bool {
	trimmed := strings.TrimLeft(token, "-")
	switch trimmed {
	case "json", "help", "h", "fullscreen":
		return true
	default:
		return false
	}
}

func extractSubcommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			if !strings.Contains(a, "=") && !isAICRBoolFlag(a) && i+1 < len(args) {
				i++
			}
			continue
		}
		rest := make([]string, 0, len(args)-1)
		rest = append(rest, args[:i]...)
		rest = append(rest, args[i+1:]...)
		return a, rest
	}
	return "", args
}

func envOrDefault(lookup func(string) (string, bool), key, def string) string {
	if lookup != nil {
		if v, ok := lookup(key); ok && v != "" {
			return v
		}
	}
	return def
}

func collectBaseEnv(lookup func(string) (string, bool)) map[string]string {
	out := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			out[kv[:idx]] = kv[idx+1:]
		}
	}
	if lookup != nil {
		for _, k := range []string{"PATH", "HOME", "TMPDIR", "AICL_GPU_VENDOR", runtime.EnvComponentManifest} {
			if v, ok := lookup(k); ok {
				out[k] = v
			}
		}
	}
	return out
}
