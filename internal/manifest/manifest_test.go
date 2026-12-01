package manifest_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
)

func TestValidateGoldenManifests(t *testing.T) {
	opts := manifest.DefaultValidationOptions()

	validPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "valid_unmosaic_manifest.json")
	res, err := manifest.ParseAndValidateFile(validPath, opts)
	if err != nil {
		t.Fatalf("ParseAndValidateFile valid failed: %v", err)
	}
	if !res.Valid || len(res.Errors) != 0 {
		t.Fatalf("expected valid manifest, got errors=%v", res.Errors)
	}

	invalidPath := filepath.Join("..", "..", "testdata", "golden", "manifest", "invalid_missing_id.json")
	badRes, err := manifest.ParseAndValidateFile(invalidPath, opts)
	if err != nil {
		t.Fatalf("ParseAndValidateFile invalid JSON read failed: %v", err)
	}
	if badRes.Valid || len(badRes.Errors) == 0 {
		t.Fatalf("expected validation errors on invalid fixture, got valid=%v", badRes.Valid)
	}
}

func TestResolveExecutionOrderLayersAndErrors(t *testing.T) {
	actions := []contract.ManifestAction{
		{ID: "step-c", Type: "sha_sync", Target: "AliceInCradle_Data/StreamingAssets/_sha.txt", DependsOn: []string{"step-a", "step-b"}},
		{ID: "step-b", Type: "il_method_stub", Target: "AliceInCradle_Data/Managed/Assembly-CSharp.dll", After: []string{"step-a"}},
		{ID: "step-a", Type: "il_binary_patch", Target: "AliceInCradle_Data/Managed/unsafeAssem.dll", Before: []string{"step-c"}},
		{ID: "step-peer", Type: "il_binary_patch", Target: "AliceInCradle_Data/Managed/other.dll"},
	}

	plan, err := manifest.ResolveExecutionOrder(actions)
	if err != nil {
		t.Fatalf("ResolveExecutionOrder failed: %v", err)
	}
	if len(plan.Ordered) != 4 {
		t.Fatalf("expected 4 ordered actions, got %d", len(plan.Ordered))
	}
	if len(plan.Layers) != 3 {
		t.Fatalf("expected 3 layers, got %d (%+v)", len(plan.Layers), plan.Layers)
	}
	if len(plan.Layers[0].Actions) != 2 || plan.Layers[0].Actions[0].ID != "step-a" || plan.Layers[0].Actions[1].ID != "step-peer" {
		t.Fatalf("unexpected layer 0: %+v", plan.Layers[0])
	}
	if len(plan.Layers[1].Actions) != 1 || plan.Layers[1].Actions[0].ID != "step-b" {
		t.Fatalf("unexpected layer 1: %+v", plan.Layers[1])
	}
	if len(plan.Layers[2].Actions) != 1 || plan.Layers[2].Actions[0].ID != "step-c" {
		t.Fatalf("unexpected layer 2: %+v", plan.Layers[2])
	}

	// Cycle detection
	cyclic := []contract.ManifestAction{
		{ID: "a", Type: "t", Target: "a.dll", DependsOn: []string{"b"}},
		{ID: "b", Type: "t", Target: "b.dll", DependsOn: []string{"a"}},
	}
	if _, err := manifest.ResolveExecutionOrder(cyclic); !errors.Is(err, manifest.ErrCyclicDependency) {
		t.Fatalf("expected ErrCyclicDependency, got %v", err)
	}

	// Missing dependency detection
	missing := []contract.ManifestAction{
		{ID: "a", Type: "t", Target: "a.dll", DependsOn: []string{"ghost"}},
	}
	if _, err := manifest.ResolveExecutionOrder(missing); !errors.Is(err, manifest.ErrMissingDependency) {
		t.Fatalf("expected ErrMissingDependency, got %v", err)
	}

	// Duplicate ID detection via ValidateManifest
	dupManifest := contract.PatchManifest{
		SchemaVersion:          contract.CurrentSchemaVersion,
		ID:                     "dup-test",
		Name:                   "Dup",
		Version:                "0.1.0",
		Category:               contract.CatalogCategoryAICP,
		CompatibleGameVersions: []string{"*"},
		SHA256:                 strings.Repeat("a", 64),
		Actions: []contract.ManifestAction{
			{ID: "dup", Type: "il_binary_patch", Target: "a.dll"},
			{ID: "dup", Type: "il_method_stub", Target: "b.dll"},
		},
		Rollback: contract.RollbackMetadata{Strategy: "restore_orig_backup"},
	}
	errs, _ := manifest.ValidateManifest(&dupManifest, manifest.DefaultValidationOptions())
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, " "), "duplicate") {
		t.Fatalf("expected duplicate action id error from ValidateManifest, got %v", errs)
	}
}
