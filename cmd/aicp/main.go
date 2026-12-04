// Command aicp provides the standalone Go CLI entrypoint consumed by AICL via --json contracts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/runtime"
	"github.com/hazure/aicp/internal/storage"
	"github.com/hazure/aicp/internal/version"
)

func main() {
	code := Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, os.LookupEnv)
	os.Exit(code)
}

// Run executes the AICP CLI using injected streams and environment lookup for testability.
func Run(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	lookupEnv func(string) (string, bool),
) int {
	wantJSON := parseBoolFlag(args, "json")
	emitter := contract.NewEmitter(stdout, stderr, wantJSON)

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
	case "version":
		return runVersion(emitter, subArgs)
	case "layout":
		return runLayout(emitter, subArgs, lookupEnv)
	case "modules":
		return runModules(ctx, emitter, subArgs, lookupEnv)
	case "validate-manifest":
		return runValidateManifest(emitter, subArgs)
	case "verify":
		return runPipelineCommand(ctx, emitter, "verify", subArgs, lookupEnv)
	case "apply":
		return runPipelineCommand(ctx, emitter, "apply", subArgs, lookupEnv)
	case "rollback":
		return runPipelineCommand(ctx, emitter, "rollback", subArgs, lookupEnv)
	default:
		if err := emitter.EmitFailure(subcmd, "UNKNOWN_COMMAND", fmt.Sprintf("unknown subcommand %q", subcmd), "supported: version, modules, validate-manifest, verify, apply, rollback", nil); err != nil {
			return 2
		}
		return 2
	}
}

func runHelp(emitter *contract.Emitter, noCommand bool) int {
	usage := "Usage: aicp <version|layout|modules|validate-manifest|verify|apply|rollback> [--json] [options]"
	if noCommand {
		if err := emitter.EmitFailure("aicp", "MISSING_COMMAND", "subcommand is required", usage, nil); err != nil {
			return 2
		}
		return 2
	}
	if err := emitter.EmitSuccess("help", map[string]any{
		"usage":       usage,
		"subcommands": []string{"version", "layout", "modules", "validate-manifest", "verify", "apply", "rollback"},
	}, usage); err != nil {
		return 1
	}
	return 0
}

func runVersion(emitter *contract.Emitter, args []string) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		return emitFlagError(emitter, "version", err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	v := version.Current()
	payload := contract.VersionPayload{
		SchemaVersion: contract.CurrentSchemaVersion,
		Version:       v.Version,
		BuildNumber:   v.BuildNumber,
		Commit:        v.Commit,
		GoVersion:     v.GoVersion,
		OS:            v.OS,
		Arch:          v.Arch,
	}
	human := fmt.Sprintf("aicp %s (build %s, commit %s, %s/%s, %s)", v.Version, v.BuildNumber, v.Commit, v.OS, v.Arch, v.GoVersion)
	if err := emitter.EmitSuccess("version", payload, human); err != nil {
		return 1
	}
	return 0
}

func runLayout(emitter *contract.Emitter, args []string, lookupEnv func(string) (string, bool)) int {
	fs := flag.NewFlagSet("layout", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	outPath := fs.String("out", "", "optional path to write self-describing layout.json atomically")
	manifestFlag := fs.String("manifest", "", "optional deps_manifest.json path")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		return emitFlagError(emitter, "layout", err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	manifestPath := strings.TrimSpace(*manifestFlag)
	if manifestPath == "" && lookupEnv != nil {
		if v, ok := lookupEnv(runtime.EnvComponentManifest); ok {
			manifestPath = strings.TrimSpace(v)
		}
	}
	desc, err := runtime.BuildComponentLayoutDescriptor(manifestPath)
	if err != nil {
		_ = emitter.EmitFailure("layout", "LAYOUT_BUILD_FAILED", err.Error(), "", nil)
		return 1
	}
	if strings.TrimSpace(*outPath) != "" {
		if writeErr := runtime.WriteComponentLayoutAtomic(*outPath, desc); writeErr != nil {
			_ = emitter.EmitFailure("layout", "LAYOUT_WRITE_FAILED", writeErr.Error(), "", nil)
			return 2
		}
	}
	human := fmt.Sprintf("layout %s v%s (actions=%d, settingsGroups=%d)", desc.ComponentID, desc.Version, len(desc.Home.Actions), len(desc.Settings.Groups))
	if err := emitter.EmitSuccess("layout", desc, human); err != nil {
		return 1
	}
	return 0
}

func runModules(
	ctx context.Context,
	emitter *contract.Emitter,
	args []string,
	lookupEnv func(string) (string, bool),
) int {
	fs := flag.NewFlagSet("modules", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	cfgPath := fs.String("config", "", "path to JSON config file")
	modCfgPath := fs.String("modules-config", "", "path to external modules JSON file (e.g. aicp_modules.json)")
	capType := fs.String("type", "", "filter by capability type")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		return emitFlagError(emitter, "modules", err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	_, reg, code := loadConfigAndRegistry(ctx, emitter, "modules", *cfgPath, *modCfgPath, lookupEnv)
	if code != 0 {
		return code
	}

	statuses := reg.Statuses(ctx, strings.TrimSpace(*capType))
	descriptors := make([]contract.ModuleDescriptor, 0, len(statuses))
	var lines []string
	for _, st := range statuses {
		descriptors = append(descriptors, contract.ModuleDescriptor{
			ID:             st.ID,
			Name:           st.Name,
			Description:    st.Description,
			CapabilityType: st.CapabilityType,
			Version:        st.Version,
			Priority:       st.Priority,
			Enabled:        st.Enabled,
			Available:      st.Available,
			Dependencies:   st.Dependencies,
			Source:         st.Source,
			Metadata:       st.Metadata,
		})
		lines = append(lines, fmt.Sprintf("%s\t[%s]\tv=%s\tpriority=%d\tenabled=%t\tavailable=%t\tsource=%s", st.ID, st.CapabilityType, st.Version, st.Priority, st.Enabled, st.Available, st.Source))
	}

	payload := contract.ModulesPayload{
		Count:   len(descriptors),
		Modules: descriptors,
	}
	human := strings.Join(lines, "\n")
	if human == "" {
		human = "no modules registered"
	}
	if err := emitter.EmitSuccess("modules", payload, human); err != nil {
		return 1
	}
	return 0
}

func runValidateManifest(emitter *contract.Emitter, args []string) int {
	fs := flag.NewFlagSet("validate-manifest", flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	positional, err := parseFlexibleFlags(fs, args)
	if err != nil {
		return emitFlagError(emitter, "validate-manifest", err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag
	if len(positional) != 1 {
		if emitErr := emitter.EmitFailure("validate-manifest", "INVALID_ARGS", "expected exactly one manifest path", "usage: aicp validate-manifest <path> [--json]", nil); emitErr != nil {
			return 2
		}
		return 2
	}

	targetPath := positional[0]
	if logErr := emitter.Logf("[INFO] validating manifest %s", targetPath); logErr != nil {
		return 1
	}

	res, err := manifest.ParseAndValidateFile(targetPath, manifest.DefaultValidationOptions())
	if err != nil {
		if emitErr := emitter.EmitFailure("validate-manifest", "MANIFEST_READ_ERROR", "failed to load manifest", err.Error(), res); emitErr != nil {
			return 1
		}
		return 1
	}
	if !res.Valid {
		if emitErr := emitter.EmitFailure("validate-manifest", "MANIFEST_VALIDATION_FAILED", "manifest validation failed", strings.Join(res.Errors, "; "), res); emitErr != nil {
			return 1
		}
		return 1
	}

	human := fmt.Sprintf("VALID: %s (id=%s, version=%s)", res.Path, res.Manifest.ID, res.Manifest.Version)
	if err := emitter.EmitSuccess("validate-manifest", res, human); err != nil {
		return 1
	}
	return 0
}

func runPipelineCommand(
	ctx context.Context,
	emitter *contract.Emitter,
	cmd string,
	args []string,
	lookupEnv func(string) (string, bool),
) int {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(emitter.Stderr)
	jsonFlag := fs.Bool("json", false, "output JSON")
	cfgPath := fs.String("config", "", "path to JSON config file")
	modCfgPath := fs.String("modules-config", "", "path to external modules JSON file (e.g. aicp_modules.json)")
	manifestFlag := fs.String("manifest", "", "path to patch manifest JSON")
	gameDirFlag := fs.String("game-dir", "", "target AliceInCradle directory or assembly path")
	gameVerFlag := fs.String("game-version", "", "target game version (used for compat check and GamesRoot resolution)")
	pkgFlag := fs.String("package", "", "optional patch archive path for SHA-256 verification")
	patchIDFlag := fs.String("id", "", "patch ID override (used by rollback when manifest is omitted)")
	dryRunFlag := fs.Bool("dry-run", false, "simulate execution without modifying files")
	forceSkipSHA := fs.Bool("force-skip-sha", false, "skip binary patching and recalculate SHA-256 manifest")
	noSHA := fs.Bool("no-sha", false, "disable StreamingAssets/_sha.txt synchronization")
	requireStub := fs.Bool("require-stub", false, "require stub executable to exist in game directory")
	progressFlag := fs.Bool("progress", false, "emit throttled [PROGRESS] updates to stderr")
	concurrencyFlag := fs.Int("concurrency", 0, "max concurrent worker goroutines (defaults to CPU count)")
	unmosaicMode := fs.String("mode", "", "override unmosaic stub mode (auto|false|void)")
	typeFilter := fs.String("type-filter", "", "optional declaring type filter for unmosaic")

	positional, err := parseFlexibleFlags(fs, args)
	if err != nil {
		return emitFlagError(emitter, cmd, err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	manifestPath := strings.TrimSpace(*manifestFlag)
	if manifestPath == "" && len(positional) > 0 {
		manifestPath = strings.TrimSpace(positional[0])
		positional = positional[1:]
	}
	if len(positional) > 0 {
		if emitErr := emitter.EmitFailure(cmd, "INVALID_ARGS", "unexpected extra positional arguments", strings.Join(positional, " "), nil); emitErr != nil {
			return 2
		}
		return 2
	}

	if cmd != "rollback" && manifestPath == "" {
		if emitErr := emitter.EmitFailure(cmd, "INVALID_ARGS", "manifest path is required", fmt.Sprintf("usage: aicp %s --manifest <path> --game-dir <dir> [--json]", cmd), nil); emitErr != nil {
			return 2
		}
		return 2
	}

	cfg, reg, code := loadConfigAndRegistry(ctx, emitter, cmd, *cfgPath, *modCfgPath, lookupEnv)
	if code != 0 {
		return code
	}

	resolvedCap, err := reg.Resolve(ctx, patcher.CapabilityTypePatcher)
	if err != nil {
		return emitFlagOrRuntimeError(emitter, cmd, "PATCHER_UNAVAILABLE", err)
	}
	if resolvedCap == nil {
		return emitFlagOrRuntimeError(emitter, cmd, "PATCHER_UNAVAILABLE", fmt.Errorf("no enabled patcher module available"))
	}
	patchMod, ok := resolvedCap.(*patcher.Module)
	if !ok {
		return emitFlagOrRuntimeError(emitter, cmd, "PATCHER_UNAVAILABLE", fmt.Errorf("resolved capability %q is not a patcher module", resolvedCap.ID()))
	}

	var parsedManifest contract.PatchManifest
	if manifestPath != "" {
		if logErr := emitter.Logf("[INFO] loading manifest %s", manifestPath); logErr != nil {
			return 1
		}
		valRes, valErr := manifest.ParseAndValidateFile(manifestPath, manifest.DefaultValidationOptions())
		if valErr != nil {
			if emitErr := emitter.EmitFailure(cmd, "MANIFEST_READ_ERROR", "failed to load manifest", valErr.Error(), valRes); emitErr != nil {
				return 1
			}
			return 1
		}
		if !valRes.Valid || valRes.Manifest == nil {
			codeName := "MANIFEST_VALIDATION_FAILED"
			joinedErrs := strings.Join(valRes.Errors, "; ")
			switch {
			case strings.Contains(joinedErrs, manifest.ErrCyclicDependency.Error()):
				codeName = "CYCLIC_DEPENDENCY"
			case strings.Contains(joinedErrs, manifest.ErrMissingDependency.Error()):
				codeName = "MISSING_DEPENDENCY"
			case strings.Contains(joinedErrs, manifest.ErrDuplicateActionID.Error()):
				codeName = "DUPLICATE_ACTION_ID"
			}
			if emitErr := emitter.EmitFailure(cmd, codeName, "manifest validation failed", joinedErrs, valRes); emitErr != nil {
				return 1
			}
			return 1
		}
		parsedManifest = *valRes.Manifest
	}

	targetGameDir, err := resolveTargetGameDir(cfg, *gameDirFlag, *gameVerFlag)
	if err != nil {
		if emitErr := emitter.EmitFailure(cmd, "GAME_DIR_REQUIRED", "target game directory could not be resolved", err.Error(), nil); emitErr != nil {
			return 1
		}
		return 1
	}

	if logErr := emitter.Logf("[INFO] executing %s using module %s on %s", cmd, patchMod.ID(), targetGameDir); logErr != nil {
		return 1
	}

	effectiveProgress := cfg.EnableProgress || *progressFlag
	effectiveConc := cfg.Concurrency
	if *concurrencyFlag > 0 {
		effectiveConc = *concurrencyFlag
	}

	req := patcher.Request{
		GameDir:  targetGameDir,
		Manifest: parsedManifest,
		DryRun:   *dryRunFlag || cmd == "verify",
		Options: map[string]string{
			"gameVersion":  strings.TrimSpace(*gameVerFlag),
			"packagePath":  strings.TrimSpace(*pkgFlag),
			"patchId":      strings.TrimSpace(*patchIDFlag),
			"forceSkipSha": fmt.Sprintf("%t", *forceSkipSHA),
			"noSha":        fmt.Sprintf("%t", *noSHA),
			"requireStub":  fmt.Sprintf("%t", *requireStub),
			"progress":     fmt.Sprintf("%t", effectiveProgress),
			"concurrency":  fmt.Sprintf("%d", effectiveConc),
			"unmosaicMode": strings.TrimSpace(*unmosaicMode),
			"typeFilter":   strings.TrimSpace(*typeFilter),
		},
	}

	var pRes patcher.Result
	switch cmd {
	case "verify":
		pRes, err = patchMod.Pipeline().Verify(ctx, req)
	case "apply":
		pRes, err = patchMod.Pipeline().Apply(ctx, req)
	case "rollback":
		pRes, err = patchMod.Pipeline().Rollback(ctx, req)
	}

	payload := buildContractResult(cmd, pRes, err)
	if err != nil {
		errCode, exitCode := classifyPipelineError(err)
		if emitErr := emitter.EmitFailure(cmd, errCode, fmt.Sprintf("%s failed", cmd), err.Error(), payload); emitErr != nil {
			return exitCode
		}
		return exitCode
	}

	human := formatPipelineHuman(cmd, pRes)
	if emitErr := emitter.EmitSuccess(cmd, payload, human); emitErr != nil {
		return 1
	}
	return 0
}

func loadConfigAndRegistry(
	ctx context.Context,
	emitter *contract.Emitter,
	cmd string,
	cfgPath string,
	modCfgFlag string,
	lookupEnv func(string) (string, bool),
) (config.Config, *registry.Registry, int) {
	cfg, warnings, err := config.Load(ctx, config.LoadOptions{
		ConfigPath: cfgPath,
		LookupEnv:  lookupEnv,
	})
	if err != nil {
		return config.Config{}, nil, emitFlagOrRuntimeError(emitter, cmd, "CONFIG_LOAD_FAILED", err)
	}
	for _, w := range warnings {
		if logErr := emitter.Logf("[WARN] %s", w); logErr != nil {
			return config.Config{}, nil, 1
		}
	}

	modCfgPath := strings.TrimSpace(modCfgFlag)
	explicitModCfg := modCfgPath != ""
	if !explicitModCfg {
		if lookupEnv != nil {
			if envModPath, ok := lookupEnv(config.DefaultEnvPrefix + "MODULES_CONFIG"); ok && strings.TrimSpace(envModPath) != "" {
				modCfgPath = strings.TrimSpace(envModPath)
				explicitModCfg = true
			}
		}
		if !explicitModCfg && strings.TrimSpace(cfgPath) != "" &&
			strings.TrimSpace(cfg.ModulesConfigPath) != "" &&
			strings.TrimSpace(cfg.ModulesConfigPath) != config.DefaultModulesConfigName {
			modCfgPath = strings.TrimSpace(cfg.ModulesConfigPath)
			explicitModCfg = true
		}
	}

	var modCfgPtr *config.ModulesConfig
	if explicitModCfg {
		modCfg, foundModCfg, err := config.LoadModulesConfig(ctx, config.ModulesLoadOptions{
			Path:        modCfgPath,
			RequireFile: true,
		})
		if err != nil {
			return config.Config{}, nil, emitFlagOrRuntimeError(emitter, cmd, "MODULES_CONFIG_FAILED", err)
		}
		if foundModCfg {
			modCfgPtr = &modCfg
		}
	}

	reg, err := bootstrapRegistry(ctx, cfg, modCfgPtr, emitter.Stderr)
	if err != nil {
		return config.Config{}, nil, emitFlagOrRuntimeError(emitter, cmd, "REGISTRY_INIT_FAILED", err)
	}
	return cfg, reg, 0
}

func resolveTargetGameDir(cfg config.Config, gameDirFlag, gameVersion string) (string, error) {
	if trimmed := strings.TrimSpace(gameDirFlag); trimmed != "" {
		return trimmed, nil
	}
	if trimmed := strings.TrimSpace(cfg.GameDir); trimmed != "" {
		return trimmed, nil
	}
	if gv := strings.TrimSpace(gameVersion); gv != "" && strings.TrimSpace(cfg.GamesRoot) != "" {
		return cfg.PathResolver().GameDir(gv)
	}
	return "", fmt.Errorf("specify --game-dir, AICP_GAME_DIR / AIC_GAME_DIR, or gamesRoot with --game-version")
}

func buildContractResult(cmd string, res patcher.Result, runErr error) any {
	var errDetail *contract.ErrorDetail
	if runErr != nil {
		errCode, _ := classifyPipelineError(runErr)
		errDetail = &contract.ErrorDetail{
			Code:    errCode,
			Message: runErr.Error(),
		}
	}

	files := res.Files
	if files == nil {
		files = []contract.FileChangeDetail{}
	}
	steps := make([]contract.StepDetail, 0, len(res.Steps))
	for _, st := range res.Steps {
		steps = append(steps, contract.StepDetail{
			ActionID: st.ActionID,
			Target:   st.Target,
			Status:   st.Status,
			Detail:   st.Detail,
		})
	}

	switch cmd {
	case "verify":
		return contract.VerifyResult{
			OK:            res.Success,
			Command:       cmd,
			GameDir:       res.GameDir,
			PatchID:       res.PatchID,
			PatchVersion:  res.PatchVersion,
			DryRun:        res.DryRun,
			VerifiedCount: res.VerifiedCount,
			Files:         files,
			Steps:         steps,
			SHASummary:    res.SHASummary,
			DurationMs:    res.DurationMs,
			Error:         errDetail,
		}
	case "apply":
		return contract.ApplyResult{
			OK:             res.Success,
			Command:        cmd,
			GameDir:        res.GameDir,
			PatchID:        res.PatchID,
			PatchVersion:   res.PatchVersion,
			DryRun:         res.DryRun,
			ChangedCount:   res.ChangedCount,
			Files:          files,
			Steps:          steps,
			SHASummary:     res.SHASummary,
			BackupDir:      res.BackupDir,
			AutoRolledBack: res.AutoRolledBack,
			DurationMs:     res.DurationMs,
			Error:          errDetail,
		}
	default:
		return contract.RollbackResult{
			OK:            res.Success,
			Command:       cmd,
			GameDir:       res.GameDir,
			PatchID:       res.PatchID,
			PatchVersion:  res.PatchVersion,
			DryRun:        res.DryRun,
			RestoredCount: res.RestoredCount,
			Files:         files,
			Steps:         steps,
			SHASummary:    res.SHASummary,
			DurationMs:    res.DurationMs,
			Error:         errDetail,
		}
	}
}

func classifyPipelineError(err error) (code string, exitCode int) {
	switch {
	case errors.Is(err, patcher.ErrSecurityVerification):
		return "SECURITY_VERIFICATION_FAILED", 2
	case errors.Is(err, patcher.ErrIncompatibleVersion):
		return "INCOMPATIBLE_VERSION", 2
	case errors.Is(err, patcher.ErrPatchConflict):
		return "PATCH_CONFLICT", 2
	case errors.Is(err, patcher.ErrSandboxViolation):
		return "SANDBOX_VIOLATION", 2
	case errors.Is(err, patcher.ErrHookBlocked):
		return "HOOK_BLOCKED", 2
	case errors.Is(err, manifest.ErrCyclicDependency):
		return "CYCLIC_DEPENDENCY", 1
	case errors.Is(err, manifest.ErrMissingDependency):
		return "MISSING_DEPENDENCY", 1
	case errors.Is(err, manifest.ErrDuplicateActionID):
		return "DUPLICATE_ACTION_ID", 1
	case errors.Is(err, patcher.ErrModuleUnavailable):
		return "MODULE_UNAVAILABLE", 1
	case errors.Is(err, patcher.ErrBackupNotFound):
		return "BACKUP_NOT_FOUND", 1
	case errors.Is(err, patcher.ErrCompatMismatch):
		return "COMPAT_MISMATCH", 1
	case errors.Is(err, patcher.ErrMissingGameAsset):
		return "MISSING_GAME_ASSET", 1
	default:
		return "PIPELINE_FAILED", 1
	}
}

func formatPipelineHuman(cmd string, res patcher.Result) string {
	switch cmd {
	case "verify":
		return fmt.Sprintf("VERIFY OK: patch=%s dir=%s verified=%d duration=%dms", res.PatchID, res.GameDir, res.VerifiedCount, res.DurationMs)
	case "apply":
		return fmt.Sprintf("APPLY OK: patch=%s dir=%s changed=%d dryRun=%t duration=%dms", res.PatchID, res.GameDir, res.ChangedCount, res.DryRun, res.DurationMs)
	default:
		return fmt.Sprintf("ROLLBACK OK: patch=%s dir=%s restored=%d dryRun=%t duration=%dms", res.PatchID, res.GameDir, res.RestoredCount, res.DryRun, res.DurationMs)
	}
}

func buildSandboxPolicy(cfg config.Config, modCfg *config.ModulesConfig) storage.SandboxPolicy {
	policy := storage.DefaultSandboxPolicy()
	if modCfg != nil && modCfg.Sandbox != nil {
		// Built-in security blocklists are append-only and can never be weakened by external config.
		if len(modCfg.Sandbox.BlockedRelativePrefixes) > 0 {
			policy.BlockedRelativePrefixes = append(policy.BlockedRelativePrefixes, modCfg.Sandbox.BlockedRelativePrefixes...)
		}
		if len(modCfg.Sandbox.BlockedHostPrefixes) > 0 {
			policy.BlockedHostPrefixes = append(policy.BlockedHostPrefixes, modCfg.Sandbox.BlockedHostPrefixes...)
		}
		policy.AllowSymlinksWithinRoot = policy.AllowSymlinksWithinRoot && modCfg.Sandbox.AllowSymlinksWithinRoot
	}
	if len(cfg.ProtectedPaths) > 0 {
		policy.BlockedRelativePrefixes = append(policy.BlockedRelativePrefixes, cfg.ProtectedPaths...)
	}
	return policy
}

func bootstrapRegistry(
	ctx context.Context,
	cfg config.Config,
	modCfg *config.ModulesConfig,
	logWriter io.Writer,
) (*registry.Registry, error) {
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore(cfg.DisabledModules...))
	if err != nil {
		return nil, err
	}

	if err := builtin.RegisterAll(ctx, reg, modCfg, logWriter, cfg.DisabledModules); err != nil {
		return nil, err
	}

	perf.ConfigureDefaultBufferSize(cfg.StreamBufferSize)
	var progressReporter *perf.ProgressReporter
	if cfg.EnableProgress && logWriter != nil {
		progressReporter = perf.NewProgressReporter(logWriter, 0)
	}

	resolver := cfg.PathResolver()
	sandbox := storage.NewSandbox(resolver, buildSandboxPolicy(cfg, modCfg))
	corePipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		PatcherID:   patcher.DefaultPatcherID,
		Registry:    reg,
		Resolver:    resolver,
		Sandbox:     sandbox,
		Verifier:    compat.SHA256Verifier{},
		StubName:    cfg.StubName,
		LogWriter:   logWriter,
		Concurrency: cfg.Concurrency,
		Progress:    progressReporter,
	})
	patchMod, err := patcher.NewModule(
		patcher.DefaultPatcherID,
		"AICP Core Patch Pipeline",
		"Configuration-driven plugin patch orchestrator with hooks, topological sort, and sandbox",
		100,
		corePipe,
		nil,
		map[string]string{
			"phase": "R3",
		},
	)
	if err != nil {
		return nil, err
	}
	if err := reg.Register(ctx, patchMod); err != nil {
		return nil, err
	}

	verifierMod, err := registry.NewFuncModule(registry.FuncModuleSpec{
		ID:             compat.SHA256Verifier{}.ID(),
		Name:           "SHA-256 Integrity Verifier",
		Description:    "Verifies archive and game assembly SHA-256 digests",
		CapabilityType: "verifier",
		Version:        "1.0.0",
		Priority:       100,
		Source:         "builtin",
		Metadata:       map[string]string{"algorithm": "sha256"},
	})
	if err != nil {
		return nil, err
	}
	if err := reg.Register(ctx, verifierMod); err != nil {
		return nil, err
	}

	storageMod, err := registry.NewFuncModule(registry.FuncModuleSpec{
		ID:             "storage.path_resolver",
		Name:           "Cross-Platform PathResolver & Sandbox",
		Description:    "Resolves AICL/AICP game paths, Wine drive mappings, and sandbox boundaries",
		CapabilityType: "storage",
		Version:        "1.0.0",
		Priority:       100,
		Source:         "builtin",
		Probe: func(context.Context) (bool, error) {
			return resolver != nil, nil
		},
		Metadata: map[string]string{
			"wineDrivePrefix": cfg.WineDrivePrefix,
			"gamesRoot":       cfg.GamesRoot,
		},
	})
	if err != nil {
		return nil, err
	}
	if err := reg.Register(ctx, storageMod); err != nil {
		return nil, err
	}

	manifestMod, err := registry.NewFuncModule(registry.FuncModuleSpec{
		ID:             "manifest.validator",
		Name:           "AICP Manifest Validator",
		Description:    "Validates standalone AICP v2 patch manifests and dependency graphs",
		CapabilityType: "manifest",
		Version:        "1.0.0",
		Priority:       100,
		Source:         "builtin",
		Metadata:       map[string]string{"schemaVersion": fmt.Sprintf("%d", contract.CurrentSchemaVersion)},
	})
	if err != nil {
		return nil, err
	}
	if err := reg.Register(ctx, manifestMod); err != nil {
		return nil, err
	}

	return reg, nil
}

func parseFlexibleFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	cur := args
	for len(cur) > 0 {
		if err := fs.Parse(cur); err != nil {
			return nil, err
		}
		rem := fs.Args()
		if len(rem) == 0 {
			break
		}
		if rem[0] == "--" {
			positional = append(positional, rem[1:]...)
			break
		}
		positional = append(positional, rem[0])
		cur = rem[1:]
	}
	return positional, nil
}

func isAICPBoolFlag(token string) bool {
	trimmed := strings.TrimLeft(token, "-")
	switch trimmed {
	case "json", "help", "h", "dry-run", "progress", "no-sha", "force-skip-sha", "strict", "verbose":
		return true
	default:
		return false
	}
}

func extractSubcommand(args []string) (string, []string) {
	var prefixFlags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			prefixFlags = append(prefixFlags, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			prefixFlags = append(prefixFlags, a)
			if !strings.Contains(a, "=") && !isAICPBoolFlag(a) && i+1 < len(args) {
				i++
				prefixFlags = append(prefixFlags, args[i])
			}
			continue
		}
		rest := make([]string, 0, len(prefixFlags)+len(args)-i-1)
		rest = append(rest, prefixFlags...)
		rest = append(rest, args[i+1:]...)
		return a, rest
	}
	return "", prefixFlags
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

func emitFlagError(emitter *contract.Emitter, cmd string, err error) int {
	if emitErr := emitter.EmitFailure(cmd, "INVALID_FLAGS", "invalid command flags", err.Error(), nil); emitErr != nil {
		return 2
	}
	return 2
}

func emitFlagOrRuntimeError(emitter *contract.Emitter, cmd, code string, err error) int {
	if emitErr := emitter.EmitFailure(cmd, code, "command execution failed", err.Error(), nil); emitErr != nil {
		return 1
	}
	return 1
}
