package patcher_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

func TestBackupSuffixTraversalBlockedAndDirectDLLTargetResolves(t *testing.T) {
	root := t.TempDir()
	gameDir, _, asmPath, _, _ := stageGoldenGameDir(t, root)

	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := builtin.RegisterAll(context.Background(), reg, nil, nil, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	resolver := storage.NewPathResolver(storage.ResolverConfig{})
	sb := storage.NewSandbox(resolver, storage.DefaultSandboxPolicy())
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		PatcherID: patcher.DefaultPatcherID,
		Registry:  reg,
		Resolver:  resolver,
		Sandbox:   sb,
		Verifier:  compat.SHA256Verifier{},
	})

	// 1. Malicious backupSuffix attempting escape outside gameDir must fail with ErrSandboxViolation.
	m := loadGoldenManifest(t)
	m.Rollback.BackupSuffix = "/../../../../escaped_b3_test"
	_, err = pipe.Apply(context.Background(), patcher.Request{
		GameDir:  gameDir,
		Manifest: m,
	})
	if !errors.Is(err, patcher.ErrSandboxViolation) {
		t.Fatalf("expected ErrSandboxViolation for traversal backupSuffix, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "escaped_b3_test")); !os.IsNotExist(statErr) {
		t.Fatalf("escaped backup file must not be created outside gameDir")
	}

	// 2. Direct DLL path passed as GameDir resolves Assembly-CSharp.dll without path duplication.
	mDirect := loadGoldenManifest(t)
	mDirect.Actions = []contract.ManifestAction{
		{
			ID:     "unmosaic-direct",
			Type:   "il_method_stub",
			Target: "AliceInCradle_Data/Managed/Assembly-CSharp.dll",
		},
	}
	res, err := pipe.Verify(context.Background(), patcher.Request{
		GameDir:  asmPath,
		Manifest: mDirect,
	})
	if err != nil {
		t.Fatalf("Verify with direct DLL path failed: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected Verify success for direct DLL path, got %+v", res)
	}
}
