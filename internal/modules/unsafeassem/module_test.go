package unsafeassem_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/config"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
)

func TestUnsafeAssemModuleMetadataVerifyAndRejectTraversalSuffix(t *testing.T) {
	mod, err := unsafeassem.NewModule(config.ModuleEntryConfig{})
	if err != nil {
		t.Fatalf("NewModule: %v", err)
	}
	if mod.ID() == "" {
		t.Fatalf("expected non-empty module ID")
	}
	if len(mod.ActionTypes()) == 0 {
		t.Fatalf("expected non-empty ActionTypes")
	}

	goldenPath := filepath.Join("..", "..", "..", "testdata", "golden", "patch_unsafe_assem", "unsafeAssem_input.bin")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden unsafeAssem.dll: %v", err)
	}
	tmpDir := t.TempDir()
	dllPath := filepath.Join(tmpDir, "unsafeAssem.dll")
	if err := os.WriteFile(dllPath, raw, 0o644); err != nil {
		t.Fatalf("write temp unsafeAssem.dll: %v", err)
	}

	verifier := compat.SHA256Verifier{}
	sha, err := verifier.ComputeFile(context.Background(), dllPath)
	if err != nil {
		t.Fatalf("ComputeFile: %v", err)
	}

	actCtx := patcher.ActionContext{
		TargetPath:    dllPath,
		RelativePath:  "AliceInCradle_Data/Managed/unsafeAssem.dll",
		CurrentSHA256: sha,
		Verifier:      verifier,
		Action: contract.ManifestAction{
			ID:             "patch-unsafe",
			Type:           "binary_patch",
			RequiresBackup: true,
		},
		SidecarSuffix: "/../../escape.bak",
		PrepareBackup: func(actionID, targetPath, sidecarSuffix string) (patcher.BackupTicket, error) {
			return patcher.BackupTicket{}, nil
		},
	}

	verifyOut, err := mod.VerifyAction(context.Background(), actCtx)
	if err != nil {
		t.Fatalf("VerifyAction failed on golden unsafeAssem.dll: %v", err)
	}
	if verifyOut.StepStatus == "" {
		t.Fatalf("expected non-empty StepStatus from VerifyAction")
	}

	_, err = mod.ApplyAction(context.Background(), actCtx)
	if !errors.Is(err, patcher.ErrSandboxViolation) {
		t.Fatalf("expected ErrSandboxViolation for traversal SidecarSuffix, got %v", err)
	}
}
