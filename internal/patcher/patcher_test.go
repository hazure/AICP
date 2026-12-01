package patcher_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

func sampleManifest(id string) contract.PatchManifest {
	return contract.PatchManifest{
		SchemaVersion:          contract.CurrentSchemaVersion,
		ID:                     id,
		Name:                   "Test Unmosaic & Anti-VM",
		Version:                "0.1.0c",
		Category:               contract.CatalogCategoryAICP,
		CompatibleGameVersions: []string{"0.30*"},
		SHA256:                 strings.Repeat("a", 64),
		Actions: []contract.ManifestAction{
			{
				ID:              "patch-unmosaic",
				Type:            "il_method_stub",
				Target:          "AliceInCradle_Data/Managed/Assembly-CSharp.dll",
				Method:          "FnDrawMosaic",
				RequiresBackup:  true,
				SyncSHAManifest: true,
				DependsOn:       []string{"patch-unsafe-assem"},
			},
			{
				ID:              "patch-unsafe-assem",
				Type:            "il_binary_patch",
				Target:          "AliceInCradle_Data/Managed/unsafeAssem.dll",
				Method:          "XX.IN::Awake",
				RequiresBackup:  true,
				SyncSHAManifest: true,
			},
		},
		Rollback: contract.RollbackMetadata{
			Strategy:     "restore_orig_backup",
			BackupSuffix: ".orig",
			ResyncSHA:    true,
		},
	}
}

func setupSyntheticGameDir(t *testing.T) (gameDir string, unsafeOrig []byte, asmOrig []byte, shaOrig string) {
	t.Helper()
	hostRoot := t.TempDir()
	gameDir = filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	unsafeBody := buildUnsafeAssemBlock(0x70000001)
	unsafeOrig = buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: unsafeBody},
	}, unsafeassem.DefaultSceneErrorString)

	mosaicBody := []byte{0x17, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x2A}
	asmOrig = buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "FnDrawMosaic", MethodName: "FnDrawMosaic", HeaderKind: "None", ImplFlags: 0x0003},
		{Namespace: "nel", TypeName: "MosaicShower", MethodName: "FnDrawMosaic", RetElem: 0x02, HeaderKind: "Fat", ILBody: mosaicBody, FatFlags: 0x001B, FatMaxStack: 0},
	})

	unsafePath := filepath.Join(managed, "unsafeAssem.dll")
	asmPath := filepath.Join(managed, "Assembly-CSharp.dll")
	firstpassPath := filepath.Join(managed, "Assembly-CSharp-firstpass.dll")
	if err := os.WriteFile(unsafePath, unsafeOrig, 0o644); err != nil {
		t.Fatalf("write unsafeAssem: %v", err)
	}
	if err := os.WriteFile(asmPath, asmOrig, 0o644); err != nil {
		t.Fatalf("write Assembly-CSharp: %v", err)
	}
	if err := os.WriteFile(firstpassPath, []byte("firstpass"), 0o644); err != nil {
		t.Fatalf("write firstpass: %v", err)
	}

	ctx := context.Background()
	v := compat.SHA256Verifier{}
	uSHA, err := v.ComputeFile(ctx, unsafePath)
	if err != nil {
		t.Fatalf("compute unsafe sha: %v", err)
	}
	aSHA, err := v.ComputeFile(ctx, asmPath)
	if err != nil {
		t.Fatalf("compute asm sha: %v", err)
	}
	fSHA, err := v.ComputeFile(ctx, firstpassPath)
	if err != nil {
		t.Fatalf("compute firstpass sha: %v", err)
	}

	shaOrig = "Managed/Assembly-CSharp-firstpass.dll\n" + fSHA + "\n" +
		"Managed/Assembly-CSharp.dll\n" + aSHA + "\n" +
		"Managed/unsafeAssem.dll\n" + uSHA + "\n"
	if err := os.WriteFile(filepath.Join(saDir, "_sha.txt"), []byte(shaOrig), 0o644); err != nil {
		t.Fatalf("write _sha.txt: %v", err)
	}
	return gameDir, unsafeOrig, asmOrig, shaOrig
}

func newTestRegistryWithModules(t *testing.T, ctx context.Context, modCfg *config.ModulesConfig, logOut *bytes.Buffer) *registry.Registry {
	t.Helper()
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := builtin.RegisterAll(ctx, reg, modCfg, logOut, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	return reg
}

func TestCorePipelineTopologicalOrderHooksAndHotSwap(t *testing.T) {
	ctx := context.Background()
	gameDir, unsafeOrig, asmOrig, shaOrig := setupSyntheticGameDir(t)

	var hookLog bytes.Buffer
	reg := newTestRegistryWithModules(t, ctx, nil, &hookLog)

	var hookTrace []string
	highHook, err := patcher.NewHookModule("hook.high", "High Prio", "", "1.0.0", 200, true, "test", &patcher.FuncLifecycleHook{
		ID:       "hook.high",
		HookPrio: 200,
		Blocking: true,
		BeforeVFn: func(context.Context, *patcher.Request) error {
			hookTrace = append(hookTrace, "high:before_verify")
			return nil
		},
		AfterVFn: func(context.Context, *patcher.Request, *patcher.Result) error {
			hookTrace = append(hookTrace, "high:after_verify")
			return nil
		},
		BeforeAFn: func(context.Context, *patcher.Request) error {
			hookTrace = append(hookTrace, "high:before_apply")
			return nil
		},
		AfterAFn: func(context.Context, *patcher.Request, *patcher.Result) error {
			hookTrace = append(hookTrace, "high:after_apply")
			return nil
		},
		BeforeRBFn: func(context.Context, *patcher.Request) error {
			hookTrace = append(hookTrace, "high:before_rollback")
			return nil
		},
		AfterRBFn: func(context.Context, *patcher.Request, *patcher.Result) error {
			hookTrace = append(hookTrace, "high:after_rollback")
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewHookModule high: %v", err)
	}
	advisoryHook, err := patcher.NewHookModule("hook.advisory", "Advisory", "", "1.0.0", 50, false, "test", &patcher.FuncLifecycleHook{
		ID:       "hook.advisory",
		HookPrio: 50,
		Blocking: false,
		BeforeFn: func(_ context.Context, stage patcher.Stage, _ *patcher.Request) error {
			hookTrace = append(hookTrace, "low:before_"+string(stage))
			return errors.New("non-blocking diagnostic hiccup")
		},
		AfterFn: func(_ context.Context, stage patcher.Stage, _ *patcher.Request, _ *patcher.Result) error {
			hookTrace = append(hookTrace, "low:after_"+string(stage))
			return nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewHookModule advisory: %v", err)
	}
	if err := reg.Register(ctx, advisoryHook); err != nil {
		t.Fatalf("Register advisoryHook: %v", err)
	}
	if err := reg.Register(ctx, highHook); err != nil {
		t.Fatalf("Register highHook: %v", err)
	}

	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry:  reg,
		LogWriter: &hookLog,
	})
	mod, err := patcher.NewModule(patcher.DefaultPatcherID, "AICP Core", "Decoupled pipeline", 100, pipe, nil, nil)
	if err != nil {
		t.Fatalf("NewModule: %v", err)
	}
	if err := reg.Register(ctx, mod); err != nil {
		t.Fatalf("Register pipeline: %v", err)
	}

	req := patcher.Request{
		GameDir:  gameDir,
		Manifest: sampleManifest("aicp-r3-topo"),
		Options:  map[string]string{"gameVersion": "0.30i"},
	}

	// 1. Verify executes in topological order (patch-unsafe-assem BEFORE patch-unmosaic)
	// and non-blocking hook warning does not abort Verify.
	vres, err := pipe.Verify(ctx, req)
	if err != nil || !vres.Success || len(vres.Steps) != 2 {
		t.Fatalf("Verify failed: res=%+v err=%v", vres, err)
	}
	if vres.Steps[0].ActionID != "patch-unsafe-assem" || vres.Steps[1].ActionID != "patch-unmosaic" {
		t.Fatalf("expected topological order [patch-unsafe-assem, patch-unmosaic], got %+v", vres.Steps)
	}
	if len(vres.ExecutionLayers) != 2 || len(vres.Warnings) == 0 {
		t.Fatalf("expected 2 execution layers and non-blocking warning, got layers=%d warnings=%v", len(vres.ExecutionLayers), vres.Warnings)
	}
	if !strings.Contains(hookLog.String(), "[WARN]") {
		t.Fatalf("expected non-blocking hook warning logged to stderr writer, got %q", hookLog.String())
	}

	// 2. Apply & Rollback reverse order verification.
	ares, err := pipe.Apply(ctx, req)
	if err != nil || !ares.Success || ares.ChangedCount != 3 {
		t.Fatalf("Apply failed: res=%+v err=%v", ares, err)
	}
	if ares.Steps[0].ActionID != "patch-unsafe-assem" || ares.Steps[1].ActionID != "patch-unmosaic" {
		t.Fatalf("unexpected Apply order: %+v", ares.Steps)
	}

	rres, err := pipe.Rollback(ctx, req)
	if err != nil || !rres.Success || rres.RestoredCount != 3 {
		t.Fatalf("Rollback failed: res=%+v err=%v", rres, err)
	}
	// Rollback executes in strict reverse order: sha-manifest-sync -> patch-unmosaic -> patch-unsafe-assem.
	if rres.Steps[0].ActionID != "sha-manifest-sync" || rres.Steps[1].ActionID != "patch-unmosaic" || rres.Steps[2].ActionID != "patch-unsafe-assem" {
		t.Fatalf("expected strict reverse topological rollback order, got %+v", rres.Steps)
	}

	unsafeRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	shaRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets", "_sha.txt"))
	if !bytes.Equal(unsafeRestored, unsafeOrig) || !bytes.Equal(asmRestored, asmOrig) || string(shaRestored) != shaOrig {
		t.Fatalf("Rollback did not restore original files cleanly")
	}

	wantTrace := []string{
		"high:before_verify", "low:before_verify", "high:after_verify", "low:after_verify",
		"high:before_apply", "low:before_apply", "high:after_apply", "low:after_apply",
		"high:before_rollback", "low:before_rollback", "high:after_rollback", "low:after_rollback",
	}
	if !reflect.DeepEqual(hookTrace, wantTrace) {
		t.Fatalf("hook priority/lifecycle sequence mismatch:\ngot:  %v\nwant: %v", hookTrace, wantTrace)
	}

	// 3. Disabling patch-unsafe-assem leaves patch-unmosaic fully functional on single-action manifests,
	// while requesting il_binary_patch fails with ErrModuleUnavailable.
	if err := reg.SetEnabled("patch-unsafe-assem", false); err != nil {
		t.Fatalf("SetEnabled false: %v", err)
	}
	if _, err := pipe.Verify(ctx, req); !errors.Is(err, patcher.ErrModuleUnavailable) {
		t.Fatalf("expected ErrModuleUnavailable when patch-unsafe-assem disabled, got %v", err)
	}

	unmosaicOnly := sampleManifest("only-unmosaic")
	unmosaicOnly.Actions = []contract.ManifestAction{
		{
			ID:              "patch-unmosaic",
			Type:            "il_method_stub",
			Target:          "AliceInCradle_Data/Managed/Assembly-CSharp.dll",
			Method:          "FnDrawMosaic",
			RequiresBackup:  true,
			SyncSHAManifest: true,
		},
	}
	if aOnly, err := pipe.Apply(ctx, patcher.Request{GameDir: gameDir, Manifest: unmosaicOnly}); err != nil || !aOnly.Success {
		t.Fatalf("expected unmosaic-only Apply to succeed while patch-unsafe-assem is disabled: res=%+v err=%v", aOnly, err)
	}
	if _, err := pipe.Rollback(ctx, patcher.Request{GameDir: gameDir, Manifest: unmosaicOnly}); err != nil {
		t.Fatalf("unmosaic-only Rollback failed: %v", err)
	}
}

func TestCorePipelineBlockingHookAndMidFailureRollback(t *testing.T) {
	ctx := context.Background()
	gameDir, unsafeOrig, asmOrig, shaOrig := setupSyntheticGameDir(t)

	reg := newTestRegistryWithModules(t, ctx, nil, nil)
	blockingHook, err := patcher.NewHookModule("hook.blocker", "Blocker", "", "1.0.0", 100, true, "test", &patcher.FuncLifecycleHook{
		ID:       "hook.blocker",
		HookPrio: 100,
		Blocking: true,
		BeforeVFn: func(context.Context, *patcher.Request) error {
			return errors.New("process running guard triggered")
		},
		AfterAFn: func(context.Context, *patcher.Request, *patcher.Result) error {
			return errors.New("post-apply validation hook rejected")
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewHookModule: %v", err)
	}
	if err := reg.Register(ctx, blockingHook); err != nil {
		t.Fatalf("Register blockingHook: %v", err)
	}

	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{Registry: reg})
	req := patcher.Request{
		GameDir:  gameDir,
		Manifest: sampleManifest("hook-block-test"),
	}

	// Blocking BeforeVerify aborts before scanning.
	if _, err := pipe.Verify(ctx, req); !errors.Is(err, patcher.ErrHookBlocked) {
		t.Fatalf("expected ErrHookBlocked on BeforeVerify, got %v", err)
	}

	// Blocking AfterApply triggers automatic rollback of all mutated files!
	ares, err := pipe.Apply(ctx, req)
	if !errors.Is(err, patcher.ErrHookBlocked) || !ares.AutoRolledBack {
		t.Fatalf("expected ErrHookBlocked with AutoRolledBack=true, got res=%+v err=%v", ares, err)
	}
	unsafeNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	shaNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets", "_sha.txt"))
	if !bytes.Equal(unsafeNow, unsafeOrig) || !bytes.Equal(asmNow, asmOrig) || string(shaNow) != shaOrig {
		t.Fatalf("blocking AfterApply hook did not auto-rollback cleanly")
	}

	// Unregister blocking hook and verify mid-Apply verifier failure auto-rollbacks too.
	if err := reg.Unregister(ctx, "hook.blocker"); err != nil {
		t.Fatalf("Unregister blockingHook: %v", err)
	}
	failingPipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry: reg,
		Verifier: &failNthComputeVerifier{inner: compat.SHA256Verifier{}, failCall: 5},
	})
	fRes, fErr := failingPipe.Apply(ctx, req)
	if fErr == nil || !fRes.AutoRolledBack {
		t.Fatalf("expected mid-Apply failure auto-rollback, got res=%+v err=%v", fRes, fErr)
	}
	unsafeNow, _ = os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	if !bytes.Equal(unsafeNow, unsafeOrig) {
		t.Fatalf("mid-Apply auto-rollback did not restore unsafeAssem.dll")
	}
}

func TestCorePipelineSandboxAndWineIntegration(t *testing.T) {
	ctx := context.Background()
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	outsideFile := filepath.Join(hostRoot, "outside.dll")
	if err := os.WriteFile(outsideFile, []byte("MZ"), 0o644); err != nil {
		t.Fatalf("WriteFile outside: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(managed, "escape.dll")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	unsafeDLL := buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: buildUnsafeAssemBlock(0x70000001)},
	}, unsafeassem.DefaultSceneErrorString)
	if err := os.WriteFile(filepath.Join(managed, "unsafeAssem.dll"), unsafeDLL, 0o644); err != nil {
		t.Fatalf("write unsafeAssem: %v", err)
	}

	reg := newTestRegistryWithModules(t, ctx, nil, nil)
	resolver := storage.NewPathResolver(storage.ResolverConfig{
		WineDrivePrefix: "Z:",
		WineHostRoot:    hostRoot,
	})
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry: reg,
		Resolver: resolver,
		Sandbox:  storage.NewSandbox(resolver, storage.DefaultSandboxPolicy()),
	})

	// Wine path works cleanly.
	m := sampleManifest("wine-test")
	m.Actions = m.Actions[1:]
	vres, err := pipe.Verify(ctx, patcher.Request{
		GameDir:  `Z:\Games\0.30i-AliceInCradle`,
		Manifest: m,
	})
	if err != nil || !vres.Success || vres.GameDir != gameDir {
		t.Fatalf("Wine Verify failed: res=%+v err=%v", vres, err)
	}

	// Symlink escape target blocked by Sandbox in Verify.
	escapeManifest := sampleManifest("escape-test")
	escapeManifest.Actions = []contract.ManifestAction{
		{ID: "bad", Type: "il_binary_patch", Target: "AliceInCradle_Data/Managed/escape.dll"},
	}
	if _, err := pipe.Verify(ctx, patcher.Request{GameDir: gameDir, Manifest: escapeManifest}); !errors.Is(err, patcher.ErrSandboxViolation) {
		t.Fatalf("expected ErrSandboxViolation for symlink escape, got %v", err)
	}

	// Protected Windows/System32 target blocked by Sandbox in Verify.
	protectedManifest := sampleManifest("protected-test")
	protectedManifest.Actions = []contract.ManifestAction{
		{ID: "bad-sys", Type: "il_binary_patch", Target: "Windows/System32/kernel32.dll"},
	}
	if _, err := pipe.Verify(ctx, patcher.Request{GameDir: gameDir, Manifest: protectedManifest}); !errors.Is(err, patcher.ErrSandboxViolation) {
		t.Fatalf("expected ErrSandboxViolation for protected system path, got %v", err)
	}

	// Dynamic config override disabling unmosaic via aicp_modules.json model.
	disabled := false
	prio200 := 200
	modCfg := &config.ModulesConfig{
		SchemaVersion: 2,
		Modules: []config.ModuleEntryConfig{
			{ID: "patch-unmosaic", Kind: "il_method_stub", Enabled: &disabled, Priority: &prio200, Source: "config:test.json"},
		},
	}
	cfgReg := newTestRegistryWithModules(t, ctx, modCfg, nil)
	statuses := cfgReg.Statuses(ctx, patcher.CapabilityTypeActionHandler)
	foundDisabled := false
	for _, st := range statuses {
		if st.ID == "patch-unmosaic" && !st.Enabled && st.Priority == 200 && st.Source == "config:test.json" {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("expected config override applied to patch-unmosaic status: %+v", statuses)
	}
}

type failNthComputeVerifier struct {
	inner    compat.Verifier
	calls    int
	failCall int
}

func (v *failNthComputeVerifier) ID() string { return "verifier.fail_nth" }
func (v *failNthComputeVerifier) VerifyFile(ctx context.Context, path, expected string) error {
	return v.inner.VerifyFile(ctx, path, expected)
}
func (v *failNthComputeVerifier) ComputeFile(ctx context.Context, path string) (string, error) {
	v.calls++
	if v.calls == v.failCall {
		return "", errors.New("injected mid-apply verifier I/O failure")
	}
	return v.inner.ComputeFile(ctx, path)
}
