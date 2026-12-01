package patcher_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

type recordingHook struct {
	before []patcher.Stage
	after  []patcher.Stage
}

func (h *recordingHook) HookID() string { return "hook.recorder" }
func (h *recordingHook) BeforeStage(_ context.Context, stage patcher.Stage, _ *patcher.Request) error {
	h.before = append(h.before, stage)
	return nil
}
func (h *recordingHook) AfterStage(_ context.Context, stage patcher.Stage, _ *patcher.Request, _ *patcher.Result) error {
	h.after = append(h.after, stage)
	return nil
}

func sampleManifest(id string) contract.PatchManifest {
	return contract.PatchManifest{
		SchemaVersion:          contract.CurrentSchemaVersion,
		ID:                     id,
		Name:                   "Test Unmosaic & Anti-VM",
		Version:                "0.1.0b",
		Category:               contract.CatalogCategoryAICP,
		CompatibleGameVersions: []string{"0.30*"},
		SHA256:                 strings.Repeat("a", 64),
		Actions: []contract.ManifestAction{
			{
				ID:              "patch-unsafe",
				Type:            patcher.ActionTypeILBinaryPatch,
				Target:          "AliceInCradle_Data/Managed/unsafeAssem.dll",
				Method:          "XX.IN::Awake",
				RequiresBackup:  true,
				SyncSHAManifest: true,
			},
			{
				ID:              "patch-unmosaic",
				Type:            patcher.ActionTypeILMethodStub,
				Target:          "AliceInCradle_Data/Managed/Assembly-CSharp.dll",
				Method:          "FnDrawMosaic",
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

	// #US token for first string after leading 0x00 byte is 0x70000001.
	unsafeBody := buildUnsafeAssemBlock(0x70000001)
	unsafeOrig = buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: unsafeBody},
	}, patcher.DefaultSceneErrorString)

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

func TestCorePipelineRegistryVerifyApplyIdempotentRollback(t *testing.T) {
	ctx := context.Background()
	gameDir, unsafeOrig, asmOrig, shaOrig := setupSyntheticGameDir(t)

	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	hook := &recordingHook{}
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Hooks: []patcher.StageHook{hook},
	})
	mod, err := patcher.NewModule(
		patcher.DefaultPatcherID,
		"AICP Core Patch Pipeline",
		"Production PE/IL patcher",
		100,
		pipe,
		nil,
		map[string]string{"phase": "R2"},
	)
	if err != nil {
		t.Fatalf("NewModule: %v", err)
	}
	if err := reg.Register(ctx, mod); err != nil {
		t.Fatalf("Register: %v", err)
	}

	resolved, err := reg.Resolve(ctx, patcher.CapabilityTypePatcher)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	pm, ok := resolved.(*patcher.Module)
	if !ok {
		t.Fatalf("expected *patcher.Module")
	}

	req := patcher.Request{
		GameDir:  gameDir,
		Manifest: sampleManifest("aicp-test-patch"),
		Options:  map[string]string{"gameVersion": "0.30i"},
	}

	// 1. Verify (strictly read-only).
	vres, err := pm.Pipeline().Verify(ctx, req)
	if err != nil || !vres.Success || vres.VerifiedCount != 2 {
		t.Fatalf("Verify failed: res=%+v err=%v", vres, err)
	}
	if _, statErr := os.Stat(filepath.Join(gameDir, ".aicp")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Verify must not create .aicp directory")
	}

	// 2. DryRun Apply (must not mutate files).
	dryReq := req
	dryReq.DryRun = true
	dres, err := pm.Pipeline().Apply(ctx, dryReq)
	if err != nil || !dres.Success || dres.ChangedCount != 0 {
		t.Fatalf("DryRun Apply failed: res=%+v err=%v", dres, err)
	}

	// 3. Real Apply.
	ares, err := pm.Pipeline().Apply(ctx, req)
	if err != nil || !ares.Success || ares.ChangedCount != 3 {
		t.Fatalf("Apply failed: res=%+v err=%v", ares, err)
	}
	if ares.SHASummary == nil || !ares.SHASummary.Synced || len(ares.SHASummary.UpdatedEntries) != 2 {
		t.Fatalf("unexpected SHASummary: %+v", ares.SHASummary)
	}

	unsafePatched, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmPatched, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	if len(unsafePatched) != len(unsafeOrig) || len(asmPatched) != len(asmOrig) {
		t.Fatalf("file size invariant violated")
	}
	if bytes.Equal(unsafePatched, unsafeOrig) || bytes.Equal(asmPatched, asmOrig) {
		t.Fatalf("expected patched DLL bytes to differ from original")
	}

	// 4. Repeated Apply (idempotent: zero mutations, backup preserved).
	ares2, err := pm.Pipeline().Apply(ctx, req)
	if err != nil || !ares2.Success || ares2.ChangedCount != 0 {
		t.Fatalf("idempotent Apply failed: res=%+v err=%v", ares2, err)
	}
	unsafeAfter2, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	if !bytes.Equal(unsafeAfter2, unsafePatched) {
		t.Fatalf("repeated Apply altered patched file")
	}

	// 5. Rollback (must restore byte-for-byte original DLLs & _sha.txt and clean up .orig/.prev/.aicp).
	rres, err := pm.Pipeline().Rollback(ctx, req)
	if err != nil || !rres.Success || rres.RestoredCount != 3 {
		t.Fatalf("Rollback failed: res=%+v err=%v", rres, err)
	}

	unsafeRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	shaRestored, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets", "_sha.txt"))
	if !bytes.Equal(unsafeRestored, unsafeOrig) {
		t.Fatalf("unsafeAssem.dll not restored byte-for-byte")
	}
	if !bytes.Equal(asmRestored, asmOrig) {
		t.Fatalf("Assembly-CSharp.dll not restored byte-for-byte")
	}
	if string(shaRestored) != shaOrig {
		t.Fatalf("_sha.txt not restored byte-for-byte:\ngot:\n%s\nwant:\n%s", string(shaRestored), shaOrig)
	}
	if _, statErr := os.Stat(filepath.Join(gameDir, ".aicp")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .aicp dir removed after full rollback")
	}

	// 6. Second Rollback without backup must fail explicitly with ErrBackupNotFound.
	if _, err := pm.Pipeline().Rollback(ctx, req); !errors.Is(err, patcher.ErrBackupNotFound) {
		t.Fatalf("expected ErrBackupNotFound on second Rollback, got %v", err)
	}

	if len(hook.before) == 0 || len(hook.before) != len(hook.after) {
		t.Fatalf("expected matching stage hook invocations, before=%v after=%v", hook.before, hook.after)
	}
}

func TestCorePipelineMidFailureAutoRollback(t *testing.T) {
	ctx := context.Background()
	gameDir, unsafeOrig, asmOrig, shaOrig := setupSyntheticGameDir(t)

	req := patcher.Request{
		GameDir:  gameDir,
		Manifest: sampleManifest("aicp-midfail"),
	}
	failingVerifier := &failNthComputeVerifier{
		inner:    compat.SHA256Verifier{},
		failCall: 5, // Calls 1,2 in Verify; Call 3 in tx.prepare(Action1); Call 4 in tx.prepare(Action2); Call 5 in sha sync.
	}
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Verifier: failingVerifier,
	})
	res, err := pipe.Apply(ctx, req)
	if err == nil {
		t.Fatalf("expected mid-Apply failure")
	}
	if !res.AutoRolledBack {
		t.Fatalf("expected AutoRolledBack=true on mid-Apply failure")
	}

	unsafeNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	shaNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets", "_sha.txt"))
	if !bytes.Equal(unsafeNow, unsafeOrig) || !bytes.Equal(asmNow, asmOrig) || string(shaNow) != shaOrig {
		t.Fatalf("auto-rollback did not restore original files cleanly")
	}
	if _, statErr := os.Stat(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll.orig")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("auto-rollback left .orig sidecar behind")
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

func TestUnmosaicMalformedAndReturnTypes(t *testing.T) {
	ctx := context.Background()
	malformed := [][]byte{
		{},
		[]byte("MZ\x00\x00"),
		make([]byte, 4096),
	}
	for i, blob := range malformed {
		if _, err := patcher.ScanUnmosaicReader(ctx, bytes.NewReader(blob), int64(len(blob)), patcher.UnmosaicOptions{}); !errors.Is(err, patcher.ErrIncompatibleVersion) {
			t.Fatalf("malformed[%d]: expected ErrIncompatibleVersion, got %v", i, err)
		}
	}

	// Test Tiny bool + Fat void + reference return types in PE32+
	body := append(make([]byte, 20), 0x2A)
	dll := buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "T", MethodName: "FnDrawMosaic", RetElem: 0x01, HeaderKind: "Fat", ILBody: body, FatFlags: 0x001B},
		{Namespace: "nel", TypeName: "T2", MethodName: "FnDrawMosaicStr", RetElem: 0x0E, HeaderKind: "Tiny", ILBody: []byte{0x00, 0x00, 0x00, 0x2A}},
	})
	scanVoid, err := patcher.ScanUnmosaicReader(ctx, bytes.NewReader(dll), int64(len(dll)), patcher.UnmosaicOptions{MethodName: "FnDrawMosaic"})
	if err != nil || len(scanVoid.Plans) != 1 || !bytes.Equal(scanVoid.Plans[0].PatchBytes[12:13], []byte{0x2A}) {
		t.Fatalf("unexpected void scan: res=%+v err=%v", scanVoid, err)
	}
	flagsAfter := binary.LittleEndian.Uint16(scanVoid.Plans[0].PatchBytes[0:2])
	if flagsAfter&0x0018 != 0 {
		t.Fatalf("expected MoreSects and InitLocals cleared, got flags 0x%04X", flagsAfter)
	}

	scanStr, err := patcher.ScanUnmosaicReader(ctx, bytes.NewReader(dll), int64(len(dll)), patcher.UnmosaicOptions{MethodName: "FnDrawMosaicStr"})
	if err != nil || len(scanStr.Plans) != 1 || !bytes.Equal(scanStr.Plans[0].PatchBytes[1:3], []byte{0x14, 0x2A}) {
		t.Fatalf("unexpected string/ref scan: res=%+v err=%v", scanStr, err)
	}

	// Test Wine path resolution via PathResolver in CorePipeline
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	unsafeDLL := buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: buildUnsafeAssemBlock(0x70000001)},
	}, patcher.DefaultSceneErrorString)
	if err := os.WriteFile(filepath.Join(managed, "unsafeAssem.dll"), unsafeDLL, 0o644); err != nil {
		t.Fatalf("write unsafeAssem: %v", err)
	}
	resolver := storage.NewPathResolver(storage.ResolverConfig{
		WineDrivePrefix: "Z:",
		WineHostRoot:    hostRoot,
	})
	winePipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{Resolver: resolver})
	m := sampleManifest("wine-test")
	m.Actions = m.Actions[:1]
	vres, err := winePipe.Verify(ctx, patcher.Request{
		GameDir:  `Z:\Games\0.30i-AliceInCradle`,
		Manifest: m,
	})
	if err != nil || !vres.Success || vres.GameDir != gameDir {
		t.Fatalf("Wine Verify failed: res=%+v err=%v", vres, err)
	}
}
