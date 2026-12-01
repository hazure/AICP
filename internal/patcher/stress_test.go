package patcher_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/modules/shasync"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/registry"
)

func TestStress200ConcurrentPatchesAndFullRollback(t *testing.T) {
	ctx := context.Background()
	hostRoot := t.TempDir()
	gameDir := filepath.Join(hostRoot, "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	saDir := filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll managed: %v", err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		t.Fatalf("MkdirAll saDir: %v", err)
	}

	unsafeTemplate := buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: buildUnsafeAssemBlock(0x70000001)},
	}, unsafeassem.DefaultSceneErrorString)
	mosaicTemplate := buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "MosaicShower", MethodName: "FnDrawMosaic", RetElem: 0x02, HeaderKind: "Fat", ILBody: []byte{0x17, 0, 0, 0, 0, 0, 0, 0x2A}, FatFlags: 0x001B, FatMaxStack: 0},
	})

	const numTargets = 200
	actions := make([]contract.ManifestAction, 0, numTargets+1)
	depIDs := make([]string, 0, numTargets)
	origHashes := make(map[string]string, numTargets)
	var shaBuilder strings.Builder
	verifier := compat.SHA256Verifier{}

	for i := 0; i < numTargets; i++ {
		var name string
		var payload []byte
		var actionType string
		var method string
		if i%2 == 0 {
			name = fmt.Sprintf("mod_unsafe_%03d.dll", i)
			payload = unsafeTemplate
			actionType = unsafeassem.ActionType
			method = "XX.IN::Awake"
		} else {
			name = fmt.Sprintf("mod_unmosaic_%03d.dll", i)
			payload = mosaicTemplate
			actionType = "il_method_stub"
			method = "FnDrawMosaic"
		}
		rel := "AliceInCradle_Data/Managed/" + name
		fullPath := filepath.Join(managed, name)
		if err := os.WriteFile(fullPath, payload, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		h, err := verifier.ComputeFile(ctx, fullPath)
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		origHashes[fullPath] = h
		shaBuilder.WriteString("Managed/" + name + "\n" + h + "\n")

		actID := fmt.Sprintf("act-%03d", i)
		depIDs = append(depIDs, actID)
		actions = append(actions, contract.ManifestAction{
			ID:             actID,
			Type:           actionType,
			Target:         rel,
			Method:         method,
			RequiresBackup: true,
		})
	}
	// Layer 1 depends on all 200 Layer 0 actions.
	actions = append(actions, contract.ManifestAction{
		ID:             "final-sha-refresh",
		Type:           shasync.ActionType,
		Target:         "AliceInCradle_Data/StreamingAssets/_sha.txt",
		DependsOn:      depIDs,
		RequiresBackup: true,
	})
	shaOrig := shaBuilder.String()
	shaPath := filepath.Join(saDir, "_sha.txt")
	if err := os.WriteFile(shaPath, []byte(shaOrig), 0o644); err != nil {
		t.Fatalf("write _sha.txt: %v", err)
	}

	var stderr bytes.Buffer
	reg := newTestRegistryWithModules(t, ctx, nil, &stderr)
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
		Registry:    reg,
		Concurrency: 8,
		LogWriter:   &stderr,
		Progress:    perf.NewProgressReporter(&stderr, 0),
	})

	m := sampleManifest("stress-200")
	m.Actions = actions
	req := patcher.Request{GameDir: gameDir, Manifest: m}

	ares, err := pipe.Apply(ctx, req)
	if err != nil || !ares.Success || ares.ChangedCount != numTargets+1 {
		t.Fatalf("Stress Apply failed: res=%+v err=%v", ares, err)
	}
	if len(ares.ExecutionLayers) != 2 || len(ares.ExecutionLayers[0].Actions) != numTargets {
		t.Fatalf("expected 2 execution layers with %d peers in layer 0", numTargets)
	}
	if !strings.Contains(stderr.String(), "[PROGRESS] 100%") {
		t.Fatalf("expected [PROGRESS] 100%% on stderr, got %q", stderr.String())
	}

	// Confirm every target DLL was mutated and _sha.txt contains updated hashes.
	shaAfterBytes, _ := os.ReadFile(shaPath)
	for fullPath, origH := range origHashes {
		curH, hErr := verifier.ComputeFile(ctx, fullPath)
		if hErr != nil || curH == origH {
			t.Fatalf("target %s not patched properly (orig=%s cur=%s err=%v)", fullPath, origH, curH, hErr)
		}
		if !bytes.Contains(shaAfterBytes, []byte(curH)) {
			t.Fatalf("_sha.txt missing updated hash %s for %s", curH, fullPath)
		}
	}

	// Full reverse rollback.
	rres, err := pipe.Rollback(ctx, req)
	if err != nil || !rres.Success || rres.RestoredCount != numTargets+1 {
		t.Fatalf("Stress Rollback failed: res=%+v err=%v", rres, err)
	}
	for fullPath, origH := range origHashes {
		curH, hErr := verifier.ComputeFile(ctx, fullPath)
		if hErr != nil || curH != origH {
			t.Fatalf("target %s not restored to original hash: got %s want %s (err=%v)", fullPath, curH, origH, hErr)
		}
	}
	shaRestored, _ := os.ReadFile(shaPath)
	if string(shaRestored) != shaOrig {
		t.Fatalf("_sha.txt not restored byte-for-byte after 200-target rollback")
	}
	if _, statErr := os.Stat(filepath.Join(gameDir, ".aicp")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .aicp dir removed after stress rollback")
	}
}

func TestStressLargePE32PlusStreaming(t *testing.T) {
	ctx := context.Background()
	gameDir := filepath.Join(t.TempDir(), "Games", "0.30i-AliceInCradle")
	managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	// Build valid synthetic PE32+ DLL and extend it with a 16 MiB trailing section payload
	// to verify streaming chunk scans & zero-shift in-place replacement without full-file reads.
	baseDLL := buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "MosaicShower", MethodName: "FnDrawMosaic", RetElem: 0x02, HeaderKind: "Fat", ILBody: []byte{0x17, 0, 0, 0, 0, 0, 0, 0x2A}, FatFlags: 0x001B, FatMaxStack: 0},
	})
	const largeSize = 16 << 20
	largePath := filepath.Join(managed, "Assembly-CSharp.dll")
	f, err := os.OpenFile(largePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("create large dll: %v", err)
	}
	if _, err := f.Write(baseDLL); err != nil {
		_ = f.Close()
		t.Fatalf("write base dll: %v", err)
	}
	// Extend file size sparsely/zero-filled to 16 MiB.
	if err := f.Truncate(largeSize); err != nil {
		_ = f.Close()
		t.Fatalf("truncate large dll: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close large dll: %v", err)
	}

	verifier := compat.SHA256Verifier{}
	origSHA, err := verifier.ComputeFile(ctx, largePath)
	if err != nil {
		t.Fatalf("hash large dll: %v", err)
	}

	perf.ConfigureDefaultBufferSize(64 * 1024)
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if err := builtin.RegisterAll(ctx, reg, nil, nil, nil); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{Registry: reg})

	m := sampleManifest("large-pe64")
	m.Actions = []contract.ManifestAction{m.Actions[0]}
	m.Actions[0].DependsOn = nil
	m.Actions[0].SyncSHAManifest = false
	m.Rollback.ResyncSHA = false
	req := patcher.Request{GameDir: gameDir, Manifest: m}

	ares, err := pipe.Apply(ctx, req)
	if err != nil || !ares.Success || ares.ChangedCount != 1 {
		t.Fatalf("Large DLL Apply failed: res=%+v err=%v", ares, err)
	}
	info, err := os.Stat(largePath)
	if err != nil || info.Size() != largeSize {
		t.Fatalf("expected size invariant %d, got %v (err=%v)", largeSize, info, err)
	}

	rres, err := pipe.Rollback(ctx, req)
	if err != nil || !rres.Success {
		t.Fatalf("Large DLL Rollback failed: res=%+v err=%v", rres, err)
	}
	restoredSHA, err := verifier.ComputeFile(ctx, largePath)
	if err != nil || restoredSHA != origSHA {
		t.Fatalf("Large DLL SHA mismatch after rollback: got %s want %s (err=%v)", restoredSHA, origSHA, err)
	}
}

func TestStressHighFrequencyApplyRollbackCycles(t *testing.T) {
	ctx := context.Background()
	gameDir, unsafeOrig, asmOrig, shaOrig := setupSyntheticGameDir(t)
	reg := newTestRegistryWithModules(t, ctx, nil, nil)
	pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{Registry: reg, Concurrency: 4})
	req := patcher.Request{GameDir: gameDir, Manifest: sampleManifest("cycle-stress")}

	for cycle := 0; cycle < 20; cycle++ {
		if ares, err := pipe.Apply(ctx, req); err != nil || !ares.Success || ares.ChangedCount != 3 {
			t.Fatalf("cycle %d Apply failed: res=%+v err=%v", cycle, ares, err)
		}
		if rres, err := pipe.Rollback(ctx, req); err != nil || !rres.Success || rres.RestoredCount != 3 {
			t.Fatalf("cycle %d Rollback failed: res=%+v err=%v", cycle, rres, err)
		}
	}

	unsafeNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "unsafeAssem.dll"))
	asmNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "Managed", "Assembly-CSharp.dll"))
	shaNow, _ := os.ReadFile(filepath.Join(gameDir, "AliceInCradle_Data", "StreamingAssets", "_sha.txt"))
	if !bytes.Equal(unsafeNow, unsafeOrig) || !bytes.Equal(asmNow, asmOrig) || string(shaNow) != shaOrig {
		t.Fatalf("files drifted after 20 rapid Apply/Rollback cycles")
	}

	// Ensure zero leftover .tmp/.bak/.orig/.prev files inside gameDir.
	var leftovers []string
	if walkErr := filepath.WalkDir(gameDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".orig") || strings.HasSuffix(name, ".prev") || name == ".aicp" {
			leftovers = append(leftovers, path)
		}
		return nil
	}); walkErr != nil {
		t.Fatalf("WalkDir: %v", walkErr)
	}
	if len(leftovers) > 0 {
		t.Fatalf("found leaked temp/backup artifacts after cycles: %v", leftovers)
	}
	_ = binary.LittleEndian // keep import if needed
}
