// Command aicp provides the standalone Go CLI entrypoint consumed by AICL via --json contracts.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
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
	wantJSON := hasFlag(args, "--json")
	emitter := contract.NewEmitter(stdout, stderr, wantJSON)

	subcmd, subArgs := extractSubcommand(args)
	if subcmd == "" || subcmd == "help" || subcmd == "-h" || subcmd == "--help" {
		return runHelp(emitter, subcmd == "")
	}

	switch subcmd {
	case "version":
		return runVersion(emitter, subArgs)
	case "modules":
		return runModules(ctx, emitter, subArgs, lookupEnv)
	case "validate-manifest":
		return runValidateManifest(emitter, subArgs)
	default:
		if err := emitter.EmitFailure(subcmd, "UNKNOWN_COMMAND", fmt.Sprintf("unknown subcommand %q", subcmd), "supported: version, modules, validate-manifest", nil); err != nil {
			return 2
		}
		return 2
	}
}

func runHelp(emitter *contract.Emitter, noCommand bool) int {
	usage := "Usage: aicp <version|modules|validate-manifest> [--json] [options]"
	if noCommand {
		if err := emitter.EmitFailure("aicp", "MISSING_COMMAND", "subcommand is required", usage, nil); err != nil {
			return 2
		}
		return 2
	}
	if err := emitter.EmitSuccess("help", map[string]any{
		"usage":       usage,
		"subcommands": []string{"version", "modules", "validate-manifest"},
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
	capType := fs.String("type", "", "filter by capability type")
	if _, err := parseFlexibleFlags(fs, args); err != nil {
		return emitFlagError(emitter, "modules", err)
	}
	emitter.JSONMode = emitter.JSONMode || *jsonFlag

	cfg, warnings, err := config.Load(ctx, config.LoadOptions{
		ConfigPath: *cfgPath,
		LookupEnv:  lookupEnv,
	})
	if err != nil {
		return emitFlagOrRuntimeError(emitter, "modules", "CONFIG_LOAD_FAILED", err)
	}
	for _, w := range warnings {
		if logErr := emitter.Logf("[WARN] %s", w); logErr != nil {
			return 1
		}
	}

	reg, err := bootstrapRegistry(ctx, cfg)
	if err != nil {
		return emitFlagOrRuntimeError(emitter, "modules", "REGISTRY_INIT_FAILED", err)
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
			Priority:       st.Priority,
			Enabled:        st.Enabled,
			Available:      st.Available,
			Metadata:       st.Metadata,
		})
		lines = append(lines, fmt.Sprintf("%s\t[%s]\tpriority=%d\tenabled=%t\tavailable=%t", st.ID, st.CapabilityType, st.Priority, st.Enabled, st.Available))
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

func bootstrapRegistry(ctx context.Context, cfg config.Config) (*registry.Registry, error) {
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore(cfg.DisabledModules...))
	if err != nil {
		return nil, err
	}

	patchMod, err := patcher.NewModule(
		"patcher.stub",
		"R1 Stub Patcher",
		"Placeholder patch pipeline contract for R2 migration",
		10,
		patcher.StubPipeline{PatcherID: "patcher.stub"},
		nil,
		map[string]string{"stage": "R1"},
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
		Priority:       100,
		Metadata:       map[string]string{"algorithm": "sha256"},
	})
	if err != nil {
		return nil, err
	}
	if err := reg.Register(ctx, verifierMod); err != nil {
		return nil, err
	}

	resolver := cfg.PathResolver()
	storageMod, err := registry.NewFuncModule(registry.FuncModuleSpec{
		ID:             "storage.path_resolver",
		Name:           "Cross-Platform PathResolver",
		Description:    "Resolves AICL/AICP game paths and Wine drive mappings",
		CapabilityType: "storage",
		Priority:       100,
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
		Description:    "Validates standalone AICP v2 patch manifests",
		CapabilityType: "manifest",
		Priority:       100,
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

func extractSubcommand(args []string) (string, []string) {
	var prefixFlags []string
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			prefixFlags = append(prefixFlags, a)
			continue
		}
		rest := make([]string, 0, len(prefixFlags)+len(args)-i-1)
		rest = append(rest, prefixFlags...)
		rest = append(rest, args[i+1:]...)
		return a, rest
	}
	return "", prefixFlags
}

func hasFlag(args []string, flagName string) bool {
	for _, a := range args {
		if a == flagName || strings.HasPrefix(a, flagName+"=") {
			return true
		}
	}
	return false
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
