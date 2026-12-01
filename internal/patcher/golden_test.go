package patcher_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/modules/shasync"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

type goldenBaseline struct {
	UnsafeAssemInputSHA256       string `json:"unsafeAssemInputSha256"`
	UnsafeAssemExpectedSHA256    string `json:"unsafeAssemExpectedSha256"`
	AssemblyCSharpInputSHA256    string `json:"assemblyCSharpInputSha256"`
	AssemblyCSharpExpectedSHA256 string `json:"assemblyCSharpExpectedSha256"`
	FirstpassSHA256              string `json:"firstpassSha256"`
	SHAInputSHA256               string `json:"shaInputSha256"`
	SHAExpectedSHA256            string `json:"shaExpectedSha256"`
}

func goldenRoot(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "testdata", "golden")
}

func mustReadGoldenFile(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(goldenRoot(t), rel))
	if err != nil {
		t.Fatalf("read golden %q: %v", rel, err)
	}
	return b
}

func loadGoldenBaseline(t *testing.T) goldenBaseline {
	t.Helper()
	raw := mustReadGoldenFile(t, "baseline_sha256.json")
	var b goldenBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("unmarshal baseline_sha256.json: %v", err)
	}
	return b
}

func loadGoldenManifest(t *testing.T) contract.PatchManifest {
	t.Helper()
	p := filepath.Join(goldenRoot(t), "manifest", "valid_unmosaic_manifest.json")
	res, err := manifest.ParseAndValidateFile(p, manifest.DefaultValidationOptions())
	if err != nil || !res.Valid || res.Manifest == nil {
		t.Fatalf("load golden manifest failed: valid=%v errs=%v err=%v", res.Valid, res.Errors, err)
	}
	return *res.Manifest
}

func stageGoldenGameDir(t *testing.T, root string) (gameDir, unsafePath, asmPath, firstpassPath, shaPath string) {
	t.Helper()
	gameDir = filepath.Join(root, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	unsafePath = filepath.Join(managed, "unsafeAssem.dll")
	asmPath = filepath.Join(managed, "Assembly-CSharp.dll")
	firstpassPath = filepath.Join(managed, "Assembly-CSharp-firstpass.dll")
	shaPath = filepath.Join(saDir, "_sha.txt")

	if err := os.WriteFile(unsafePath, mustReadGoldenFile(t, filepath.Join("patch_unsafe_assem", "unsafeAssem_input.bin")), 0o644); err != nil {
		t.Fatalf("stage unsafeAssem.dll: %v", err)
	}
	if err := os.WriteFile(asmPath, mustReadGoldenFile(t, filepath.Join("unmosaic", "Assembly-CSharp_input.bin")), 0o644); err != nil {
		t.Fatalf("stage Assembly-CSharp.dll: %v", err)
	}
	if err := os.WriteFile(firstpassPath, mustReadGoldenFile(t, filepath.Join("sha_sync", "firstpass_input.bin")), 0o644); err != nil {
		t.Fatalf("stage firstpass: %v", err)
	}
	if err := os.WriteFile(shaPath, mustReadGoldenFile(t, filepath.Join("sha_sync", "_sha_input.txt")), 0o644); err != nil {
		t.Fatalf("stage _sha.txt: %v", err)
	}
	return gameDir, unsafePath, asmPath, firstpassPath, shaPath
}

func TestGoldenPythonEquivalenceVerifyApplyRollback(t *testing.T) {
	ctx := context.Background()
	baseline := loadGoldenBaseline(t)
	m := loadGoldenManifest(t)
	hostRoot := t.TempDir()
	gameDir, unsafePath, asmPath, firstpassPath, shaPath := stageGoldenGameDir(t, hostRoot)

	// Verify via Wine Z:\ mapped path to exercise cross-platform resolution end-to-end.
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := builtin.RegisterAll(ctx, reg, nil, nil, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	resolver := storage.NewPathResolver(storage.ResolverConfig{
		WineDrivePrefix: "Z:",
		WineHostRoot:    hostRoot,
	})
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry: reg,
		Resolver: resolver,
		Sandbox:  storage.NewSandbox(resolver, storage.DefaultSandboxPolicy()),
	})
	verifier := compat.SHA256Verifier{}
	wineGameDir := `Z:\Games\0.30i-AliceInCradle`

	req := patcher.Request{
		GameDir:  wineGameDir,
		Manifest: m,
		Options:  map[string]string{"gameVersion": "0.30i"},
	}

	// 1. Read-only Verify.
	vres, err := pipe.Verify(ctx, req)
	if err != nil || !vres.Success || vres.VerifiedCount != 2 {
		t.Fatalf("Golden Verify failed: res=%+v err=%v", vres, err)
	}
	for rel, wantSHA := range map[string]string{
		unsafePath:    baseline.UnsafeAssemInputSHA256,
		asmPath:       baseline.AssemblyCSharpInputSHA256,
		firstpassPath: baseline.FirstpassSHA256,
		shaPath:       baseline.SHAInputSHA256,
	} {
		gotSHA, hashErr := verifier.ComputeFile(ctx, rel)
		if hashErr != nil || gotSHA != wantSHA {
			t.Fatalf("Verify altered %q: got %s want %s (err=%v)", rel, gotSHA, wantSHA, hashErr)
		}
	}

	// 2. Apply and verify exact byte-for-byte + SHA-256 parity with Python golden outputs.
	ares, err := pipe.Apply(ctx, req)
	if err != nil || !ares.Success || ares.ChangedCount != 3 {
		t.Fatalf("Golden Apply failed: res=%+v err=%v", ares, err)
	}

	unsafeExpected := mustReadGoldenFile(t, filepath.Join("patch_unsafe_assem", "unsafeAssem_expected.bin"))
	asmExpected := mustReadGoldenFile(t, filepath.Join("unmosaic", "Assembly-CSharp_expected.bin"))
	shaExpected := mustReadGoldenFile(t, filepath.Join("sha_sync", "_sha_expected.txt"))

	unsafeActual, _ := os.ReadFile(unsafePath)
	asmActual, _ := os.ReadFile(asmPath)
	shaActual, _ := os.ReadFile(shaPath)

	if !bytes.Equal(unsafeActual, unsafeExpected) {
		t.Fatalf("Go unsafeAssem.dll diverges from Python golden output")
	}
	if !bytes.Equal(asmActual, asmExpected) {
		t.Fatalf("Go Assembly-CSharp.dll diverges from Python golden output")
	}
	if !bytes.Equal(shaActual, shaExpected) {
		t.Fatalf("Go _sha.txt diverges from Python golden output:\ngot:\n%s\nwant:\n%s", string(shaActual), string(shaExpected))
	}

	for path, wantSHA := range map[string]string{
		unsafePath:    baseline.UnsafeAssemExpectedSHA256,
		asmPath:       baseline.AssemblyCSharpExpectedSHA256,
		firstpassPath: baseline.FirstpassSHA256,
		shaPath:       baseline.SHAExpectedSHA256,
	} {
		gotSHA, hashErr := verifier.ComputeFile(ctx, path)
		if hashErr != nil || gotSHA != wantSHA {
			t.Fatalf("Post-Apply SHA mismatch for %q: got %s want %s (err=%v)", path, gotSHA, wantSHA, hashErr)
		}
	}

	// 3. Repeated Apply idempotency.
	ares2, err := pipe.Apply(ctx, req)
	if err != nil || !ares2.Success || ares2.ChangedCount != 0 {
		t.Fatalf("Repeated Golden Apply failed: res=%+v err=%v", ares2, err)
	}
	for path, wantSHA := range map[string]string{
		unsafePath: baseline.UnsafeAssemExpectedSHA256,
		asmPath:    baseline.AssemblyCSharpExpectedSHA256,
		shaPath:    baseline.SHAExpectedSHA256,
	} {
		gotSHA, _ := verifier.ComputeFile(ctx, path)
		if gotSHA != wantSHA {
			t.Fatalf("Idempotent Apply mutated %q", path)
		}
	}

	// 4. Lossless Rollback back to initial pre-patch tree.
	rres, err := pipe.Rollback(ctx, req)
	if err != nil || !rres.Success || rres.RestoredCount != 3 {
		t.Fatalf("Golden Rollback failed: res=%+v err=%v", rres, err)
	}

	for path, wantSHA := range map[string]string{
		unsafePath:    baseline.UnsafeAssemInputSHA256,
		asmPath:       baseline.AssemblyCSharpInputSHA256,
		firstpassPath: baseline.FirstpassSHA256,
		shaPath:       baseline.SHAInputSHA256,
	} {
		gotSHA, hashErr := verifier.ComputeFile(ctx, path)
		if hashErr != nil || gotSHA != wantSHA {
			t.Fatalf("Post-Rollback SHA mismatch for %q: got %s want %s (err=%v)", path, gotSHA, wantSHA, hashErr)
		}
	}

	if _, statErr := os.Stat(filepath.Join(gameDir, ".aicp")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .aicp directory removed after rollback")
	}
}

func TestGoldenEdgeCasesAndSHARefreshAction(t *testing.T) {
	ctx := context.Background()
	m := loadGoldenManifest(t)
	hostRoot := t.TempDir()
	gameDir, _, asmPath, _, shaPath := stageGoldenGameDir(t, hostRoot)

	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := builtin.RegisterAll(ctx, reg, nil, nil, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry: reg,
	})

	// 1. Incompatible game version rejected before touching files.
	if _, err := pipe.Apply(ctx, patcher.Request{
		GameDir:  gameDir,
		Manifest: m,
		Options:  map[string]string{"gameVersion": "0.29a"},
	}); !errors.Is(err, patcher.ErrCompatMismatch) {
		t.Fatalf("expected ErrCompatMismatch, got %v", err)
	}

	// 2. Package SHA-256 mismatch rejected.
	pkgPath := filepath.Join(hostRoot, "patch.zip")
	if err := os.WriteFile(pkgPath, []byte("corrupted-package"), 0o644); err != nil {
		t.Fatalf("write pkg: %v", err)
	}
	if _, err := pipe.Verify(ctx, patcher.Request{
		GameDir:  gameDir,
		Manifest: m,
		Options:  map[string]string{"packagePath": pkgPath},
	}); !errors.Is(err, patcher.ErrSecurityVerification) {
		t.Fatalf("expected ErrSecurityVerification, got %v", err)
	}

	// 3. Rollback without backup fails explicitly.
	if _, err := pipe.Rollback(ctx, patcher.Request{
		GameDir:  gameDir,
		Manifest: m,
	}); !errors.Is(err, patcher.ErrBackupNotFound) {
		t.Fatalf("expected ErrBackupNotFound, got %v", err)
	}

	// 4. Standalone sha_sync action refreshes stale _sha.txt and supports lossless Rollback.
	if err := os.WriteFile(shaPath, []byte("Managed/Assembly-CSharp.dll\nstalehash\n"), 0o644); err != nil {
		t.Fatalf("write stale _sha.txt: %v", err)
	}
	shaManifest := contract.PatchManifest{
		SchemaVersion:          contract.CurrentSchemaVersion,
		ID:                     "aicp-sha-refresh",
		Name:                   "SHA Refresh",
		Version:                "0.1.0b",
		Category:               contract.CatalogCategoryAICP,
		CompatibleGameVersions: []string{"*"},
		SHA256:                 m.SHA256,
		Actions: []contract.ManifestAction{
			{
				ID:             "refresh-sha",
				Type:           shasync.ActionType,
				Target:         "AliceInCradle_Data/StreamingAssets/_sha.txt",
				RequiresBackup: true,
			},
		},
		Rollback: contract.RollbackMetadata{
			Strategy:     "restore_orig_backup",
			BackupSuffix: ".prev",
		},
	}
	applyRes, err := pipe.Apply(ctx, patcher.Request{GameDir: gameDir, Manifest: shaManifest})
	if err != nil || !applyRes.Success || applyRes.ChangedCount != 1 {
		t.Fatalf("sha_sync Apply failed: res=%+v err=%v", applyRes, err)
	}
	wantAsmSHA, _ := (compat.SHA256Verifier{}).ComputeFile(ctx, asmPath)
	refreshedSHA, _ := os.ReadFile(shaPath)
	if !bytes.Contains(refreshedSHA, []byte(wantAsmSHA)) {
		t.Fatalf("expected refreshed SHA %s in _sha.txt, got:\n%s", wantAsmSHA, string(refreshedSHA))
	}
	rbRes, err := pipe.Rollback(ctx, patcher.Request{GameDir: gameDir, Manifest: shaManifest})
	if err != nil || !rbRes.Success || rbRes.RestoredCount != 1 {
		t.Fatalf("sha_sync Rollback failed: res=%+v err=%v", rbRes, err)
	}
	restoredSHA, _ := os.ReadFile(shaPath)
	if string(restoredSHA) != "Managed/Assembly-CSharp.dll\nstalehash\n" {
		t.Fatalf("sha_sync Rollback did not restore stale _sha.txt, got:\n%s", string(restoredSHA))
	}

	// 5. Missing target asset fails cleanly.
	if err := os.Remove(asmPath); err != nil {
		t.Fatalf("remove Assembly-CSharp.dll: %v", err)
	}
	if _, err := pipe.Verify(ctx, patcher.Request{GameDir: gameDir, Manifest: m}); !errors.Is(err, patcher.ErrMissingGameAsset) {
		t.Fatalf("expected ErrMissingGameAsset, got %v", err)
	}
}
