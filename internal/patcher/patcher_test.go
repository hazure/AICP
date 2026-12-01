package patcher_test

import (
	"context"
	"testing"

	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/registry"
)

func TestStubPipelineAndRegistryIntegration(t *testing.T) {
	ctx := context.Background()
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry failed: %v", err)
	}

	mod, err := patcher.NewModule(
		"patcher.stub",
		"R1 Stub Patcher",
		"Dry-run contract placeholder",
		100,
		patcher.StubPipeline{PatcherID: "patcher.stub"},
		nil,
		map[string]string{"phase": "R1"},
	)
	if err != nil {
		t.Fatalf("NewModule failed: %v", err)
	}
	if err := reg.Register(ctx, mod); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	resolved, err := reg.Resolve(ctx, patcher.CapabilityTypePatcher)
	if err != nil || resolved == nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	pm, ok := resolved.(*patcher.Module)
	if !ok {
		t.Fatalf("expected *patcher.Module")
	}

	req := patcher.Request{
		GameDir: ".",
		DryRun:  true,
		Manifest: contract.PatchManifest{
			ID: "test",
			Actions: []contract.ManifestAction{
				{ID: "act-1", Target: "AliceInCradle_Data/Managed/unsafeAssem.dll"},
			},
		},
	}

	res, err := pm.Pipeline().Verify(ctx, req)
	if err != nil || !res.Success || len(res.Steps) != 1 {
		t.Fatalf("Verify failed: res=%+v err=%v", res, err)
	}
	resApply, err := pm.Pipeline().Apply(ctx, req)
	if err != nil || !resApply.Success {
		t.Fatalf("DryRun Apply failed: res=%+v err=%v", resApply, err)
	}

	req.DryRun = false
	if _, err := pm.Pipeline().Apply(ctx, req); err == nil {
		t.Fatalf("expected non-dry-run Apply to reject in R1 baseline")
	}
}
