// Command aicr provides the standalone Bionic Wine + Native DAC runtime orchestrator CLI.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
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
	wantJSON := hasFlag(args, "--json")
	emitter := runtime.NewNDJSONEmitter(stdout, stderr, wantJSON)

	subcmd, subArgs := extractSubcommand(args)
	if subcmd == "" || subcmd == "help" || subcmd == "-h" || subcmd == "--help" {
		return runHelp(emitter, subcmd == "")
	}

	switch subcmd {
	case "probe":
		return runProbe(emitter, subArgs, lookupEnv, deps)
	case "init":
		return runInit(ctx, emitter, subArgs, lookupEnv, deps)
	case "launch":
		return runLaunch(ctx, emitter, subArgs, lookupEnv, deps)
	case "stop":
		return runStop(emitter, subArgs, lookupEnv, deps)
	default:
		if err := emitter.EmitError(subcmd, "UNKNOWN_COMMAND", fmt.Sprintf("unknown subcommand %q", subcmd), "supported: probe, init, launch, stop", nil); err != nil {
			return 2
		}
		return 2
	}
}

func runHelp(emitter *runtime.NDJSONEmitter, noCommand bool) int {
	usage := "Usage: aicr <probe|init|launch|stop> [--json] [options]"
	if noCommand {
		if err := emitter.EmitError("aicr", "MISSING_COMMAND", "subcommand is required", usage, nil); err != nil {
			return 2
		}
		return 2
	}
	if err := emitter.EmitResult("help", map[string]any{
		"usage":       usage,
		"subcommands": []string{"probe", "init", "launch", "stop"},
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
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	prefixDir := fs.String("prefix", envOrDefault(lookupEnv, "AICR_WINE_PREFIX_DIR", ""), "Writable Wine prefix directory")
	dxvkDir := fs.String("dxvk-dir", envOrDefault(lookupEnv, "AICR_DXVK_DIR", ""), "Optional DXVK DLL directory")
	fexRootFS := fs.String("fex-rootfs", envOrDefault(lookupEnv, "FEX_ROOTFS", ""), "Optional FEX RootFS path")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("init", "INVALID_ARGS", "failed parsing init flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	cfg := runtime.SessionConfig{
		SessionID:      "init",
		WineRuntimeDir: *runtimeDir,
		WinePrefixDir:  *prefixDir,
		DXVKDir:        *dxvkDir,
		FEXRootFS:      *fexRootFS,
	}
	probe := deps.Probe
	if probe == nil {
		probe = runtime.OSProbe{LookupEnv: lookupEnv}
	}
	gpu := runtime.ProbeGPU(probe, runtime.DefaultGpuProbeOptions(*runtimeDir))
	builtEnv, err := runtime.BuildBionicEnv(runtime.BionicEnvOptions{
		Session: cfg,
		GPU:     gpu,
		BaseEnv: collectBaseEnv(lookupEnv),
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
	dxvkReport, err := runtime.MountDXVK(cfg.DXVKDir, cfg.WinePrefixDir, nil)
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
	sessionID := fs.String("session-id", envOrDefault(lookupEnv, runtime.EnvDACSessionID, "default-session"), "DAC session ID")
	displaySocket := fs.String("display-socket", envOrDefault(lookupEnv, runtime.EnvDACSocket, ""), "DAC display Unix socket path")
	inputSocket := fs.String("input-socket", envOrDefault(lookupEnv, runtime.EnvDACInputSocket, ""), "DAC input Unix socket path")
	fullscreen := fs.Bool("fullscreen", envOrDefault(lookupEnv, runtime.EnvDACFullscreen, "1") != "0", "Enable fullscreen DAC mode")
	runtimeDir := fs.String("runtime-dir", envOrDefault(lookupEnv, "AICR_WINE_RUNTIME_DIR", ""), "Bionic Wine runtime directory")
	prefixDir := fs.String("prefix", envOrDefault(lookupEnv, "AICR_WINE_PREFIX_DIR", ""), "Writable Wine prefix directory")
	gameDir := fs.String("game-dir", envOrDefault(lookupEnv, "AIC_GAME_DIR", ""), "Game root directory")
	exePath := fs.String("exe", envOrDefault(lookupEnv, "AICR_GAME_EXE", ""), "Target executable path")
	dxvkDir := fs.String("dxvk-dir", envOrDefault(lookupEnv, "AICR_DXVK_DIR", ""), "Optional DXVK DLL directory")
	fexRootFS := fs.String("fex-rootfs", envOrDefault(lookupEnv, "FEX_ROOTFS", ""), "Optional FEX RootFS path")
	pidFile := fs.String("pid-file", envOrDefault(lookupEnv, "AICR_PID_FILE", ""), "Optional PID file path for stop")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("launch", "INVALID_ARGS", "failed parsing launch flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	cfg := runtime.SessionConfig{
		SessionID:         *sessionID,
		DisplaySocketPath: *displaySocket,
		InputSocketPath:   *inputSocket,
		Fullscreen:        *fullscreen,
		WineRuntimeDir:    *runtimeDir,
		WinePrefixDir:     *prefixDir,
		GameRootDir:       *gameDir,
		ExecutablePath:    *exePath,
		DXVKDir:           *dxvkDir,
		FEXRootFS:         *fexRootFS,
		PIDFilePath:       *pidFile,
	}

	probe := deps.Probe
	if probe == nil {
		probe = runtime.OSProbe{LookupEnv: lookupEnv}
	}
	sup := runtime.NewSupervisor(deps.Runner, probe, runtime.NewRegistry(), emitter)
	res, err := sup.Launch(ctx, cfg, collectBaseEnv(lookupEnv))
	if err != nil {
		code := "LAUNCH_FAILED"
		exitStatus := 2
		if strings.Contains(err.Error(), "is required") || strings.Contains(err.Error(), "must not") {
			code = "VALIDATION_FAILED"
			exitStatus = 1
		}
		_ = emitter.EmitError("launch", code, err.Error(), "", res)
		return exitStatus
	}
	if err := emitter.EmitResult("launch", res, fmt.Sprintf("session=%s exitCode=%d", res.SessionID, res.ExitCode)); err != nil {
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
	pidFile := fs.String("pid-file", envOrDefault(lookupEnv, "AICR_PID_FILE", ""), "PID file path to terminate")
	if err := fs.Parse(args); err != nil {
		_ = emitter.EmitError("stop", "INVALID_ARGS", "failed parsing stop flags", err.Error(), nil)
		return 1
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	if strings.TrimSpace(*pidFile) == "" {
		_ = emitter.EmitError("stop", "PID_FILE_REQUIRED", "--pid-file is required", "", nil)
		return 1
	}

	stopFn := deps.StopFn
	if stopFn == nil {
		stopFn = runtime.StopSessionByPIDFile
	}
	pid, err := stopFn(*pidFile)
	if err != nil {
		_ = emitter.EmitError("stop", "STOP_FAILED", err.Error(), "", map[string]any{"pid": pid, "pidFile": *pidFile})
		return 2
	}
	if err := emitter.EmitResult("stop", map[string]any{"stopped": true, "pid": pid, "pidFile": *pidFile}, fmt.Sprintf("stopped pid=%d", pid)); err != nil {
		return 2
	}
	return 0
}

func hasFlag(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func extractSubcommand(args []string) (string, []string) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			rest := make([]string, 0, len(args)-1)
			rest = append(rest, args[:i]...)
			rest = append(rest, args[i+1:]...)
			return a, rest
		}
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
		for _, k := range []string{"PATH", "HOME", "TMPDIR", "AICL_GPU_VENDOR"} {
			if v, ok := lookup(k); ok {
				out[k] = v
			}
		}
	}
	return out
}
