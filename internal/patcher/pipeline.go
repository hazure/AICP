package patcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/storage"
)

const (
	ActionTypeILBinaryPatch = "il_binary_patch"
	ActionTypeILMethodStub  = "il_method_stub"
	ActionTypeSHASync       = "sha_sync"

	rollbackMetaFilename = "metadata.json"
)

// CorePipelineOptions configures dependencies for the production R2 PatchPipeline.
type CorePipelineOptions struct {
	PatcherID string
	Resolver  *storage.PathResolver
	Verifier  compat.Verifier
	StubName  string
	Hooks     []StageHook
	Now       func() time.Time
}

// CorePipeline implements real Verify, Apply, and Rollback behavior backed by
// PE32/PE32+ & ECMA-335 IL patchers, streaming SHA-256 verification, and atomic backups.
type CorePipeline struct {
	id       string
	resolver *storage.PathResolver
	verifier compat.Verifier
	stubName string
	hooks    []StageHook
	now      func() time.Time
}

// NewCorePipeline creates a CorePipeline with soft-coded defaults.
func NewCorePipeline(opts CorePipelineOptions) *CorePipeline {
	id := strings.TrimSpace(opts.PatcherID)
	if id == "" {
		id = DefaultPatcherID
	}
	res := opts.Resolver
	if res == nil {
		res = storage.NewPathResolver(storage.ResolverConfig{})
	}
	ver := opts.Verifier
	if ver == nil {
		ver = compat.SHA256Verifier{}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &CorePipeline{
		id:       id,
		resolver: res,
		verifier: ver,
		stubName: strings.TrimSpace(opts.StubName),
		hooks:    append([]StageHook(nil), opts.Hooks...),
		now:      nowFn,
	}
}

// Ensure CorePipeline satisfies Pipeline at compile time.
var _ Pipeline = (*CorePipeline)(nil)

type verifiedAction struct {
	action          contract.ManifestAction
	targetPath      string
	relPath         string
	currentSHA      string
	alreadyPatched  bool
	forceSkipSHA    bool
	unsafeScan      UnsafeAssemScan
	unmosaicScan    UnmosaicScan
	shaManifestInfo compat.SHASyncResult
}

type verifiedPlan struct {
	layout     storage.GameLayout
	actions    []verifiedAction
	steps      []StepResult
	files      []contract.FileChangeDetail
	shaSummary *contract.SHASummary
}

type rollbackEntry struct {
	ActionID       string `json:"actionId"`
	RelativePath   string `json:"relativePath"`
	BackupRelPath  string `json:"backupRelPath,omitempty"`
	SidecarRelPath string `json:"sidecarRelPath,omitempty"`
	SidecarCreated bool   `json:"sidecarCreated,omitempty"`
	OriginalSHA256 string `json:"originalSha256,omitempty"`
	PatchedSHA256  string `json:"patchedSha256,omitempty"`
	ExistedBefore  bool   `json:"existedBefore"`
	IsNewFile      bool   `json:"isNewFile,omitempty"`
}

type rollbackMetadata struct {
	SchemaVersion int             `json:"schemaVersion"`
	PatchID       string          `json:"patchId"`
	PatchVersion  string          `json:"patchVersion"`
	GameRoot      string          `json:"gameRoot"`
	AppliedAt     string          `json:"appliedAt"`
	Entries       []rollbackEntry `json:"entries"`
	CreatedDirs   []string        `json:"createdDirs,omitempty"`
}

// Verify inspects manifest, version compatibility, game directory layout, and target binaries
// without mutating any files on disk.
func (p *CorePipeline) Verify(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := p.runBeforeHooks(ctx, StageVerify, &req); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageVerify, req)

	plan, err := p.buildVerifiedPlan(ctx, req)
	res.DurationMs = elapsedMillis(p.now(), start)
	if plan != nil {
		res.GameDir = plan.layout.GameRoot
		res.Steps = plan.steps
		res.Files = plan.files
		res.SHASummary = plan.shaSummary
		res.VerifiedCount = len(plan.files)
	}
	if err != nil {
		if hookErr := p.runAfterHooks(ctx, StageVerify, &req, &res); hookErr != nil {
			return res, errors.Join(err, hookErr)
		}
		return res, err
	}

	res.Success = true
	if hookErr := p.runAfterHooks(ctx, StageVerify, &req, &res); hookErr != nil {
		res.Success = false
		return res, hookErr
	}
	return res, nil
}

// Apply runs Verify, creates isolated backups + rollback metadata, executes atomic binary patches
// and _sha.txt synchronization, and triggers automatic reverse-order rollback on mid-flight failure.
func (p *CorePipeline) Apply(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := p.runBeforeHooks(ctx, StageApply, &req); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageApply, req)

	plan, err := p.buildVerifiedPlan(ctx, req)
	if plan != nil {
		res.GameDir = plan.layout.GameRoot
		res.Steps = plan.steps
		res.Files = plan.files
		res.SHASummary = plan.shaSummary
	}
	if err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		if hookErr := p.runAfterHooks(ctx, StageApply, &req, &res); hookErr != nil {
			return res, errors.Join(err, hookErr)
		}
		return res, err
	}

	if req.DryRun {
		res.Success = true
		res.VerifiedCount = len(plan.files)
		res.DurationMs = elapsedMillis(p.now(), start)
		if hookErr := p.runAfterHooks(ctx, StageApply, &req, &res); hookErr != nil {
			res.Success = false
			return res, hookErr
		}
		return res, nil
	}

	resolver := p.resolverFor(req)
	rollbackDir, err := resolver.RollbackRoot(plan.layout.GameRoot, req.Manifest.ID)
	if err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}
	metaPath := filepath.Join(rollbackDir, rollbackMetaFilename)
	existingMeta, hasExistingMeta, err := loadRollbackMetadataIfExists(metaPath)
	if err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	noSHA := isOptionTrue(req.Options, "noSha")
	sidecarSuffix := strings.TrimSpace(req.Manifest.Rollback.BackupSuffix)
	if sidecarSuffix == "" {
		sidecarSuffix = ".orig"
	}

	var existingPtr *rollbackMetadata
	if hasExistingMeta {
		existingPtr = &existingMeta
	}
	tx := newApplyTx(plan.layout.GameRoot, rollbackDir, req.Manifest, existingPtr, p.now())
	res.Steps = make([]StepResult, 0, len(plan.actions))
	res.Files = make([]contract.FileChangeDetail, 0, len(plan.actions)+1)
	type shaSyncTarget struct {
		baseName   string
		targetPath string
	}
	pendingSHASync := make([]shaSyncTarget, 0, len(plan.actions))
	shaUpdatedTargets := make([]string, 0, len(plan.actions))

	failWithRollback := func(cause error) (Result, error) {
		if len(tx.mutatedTargets) > 0 || len(tx.newEntries) > 0 || len(tx.createdDirs) > 0 {
			if rbErr := tx.rollbackNewChanges(ctx, p.verifier); rbErr != nil {
				res.DurationMs = elapsedMillis(p.now(), start)
				return res, errors.Join(cause, fmt.Errorf("automatic rollback failed: %w", rbErr))
			}
			res.AutoRolledBack = true
		}
		res.DurationMs = elapsedMillis(p.now(), start)
		if hookErr := p.runAfterHooks(ctx, StageApply, &req, &res); hookErr != nil {
			return res, errors.Join(cause, hookErr)
		}
		return res, cause
	}

	for _, item := range plan.actions {
		if err := ctx.Err(); err != nil {
			return failWithRollback(err)
		}
		act := item.action

		switch act.Type {
		case ActionTypeILBinaryPatch:
			if item.forceSkipSHA {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "skipped_patch",
					Detail:   "force-skip-sha active; kept binary unchanged",
				})
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "unchanged",
					OriginalSHA256: item.currentSHA,
					NewSHA256:      item.currentSHA,
				})
				if act.SyncSHAManifest && !noSHA {
					pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
				}
				continue
			}

			if item.alreadyPatched {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "already_patched",
					Detail:   fmt.Sprintf("already patched at 0x%X", item.unsafeScan.TargetOffset),
				})
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "unchanged",
					OriginalSHA256: item.currentSHA,
					NewSHA256:      item.currentSHA,
				})
				if act.SyncSHAManifest && !noSHA {
					pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
				}
				continue
			}

			// Re-verify dynamically before mutating in case a previous action targeted the same file
			// or file contents changed since Verify.
			liveScan, scanErr := ScanUnsafeAssemFile(ctx, item.targetPath, act.Params["sceneString"])
			if scanErr != nil {
				return failWithRollback(scanErr)
			}
			if liveScan.IsAlreadyPatched {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "already_patched",
					Detail:   fmt.Sprintf("already patched at 0x%X", liveScan.TargetOffset),
				})
				continue
			}

			useSidecar := ""
			if act.RequiresBackup {
				useSidecar = sidecarSuffix
			}
			entry, sidecarTarget, prepErr := tx.prepareFileMutation(ctx, p.verifier, act.ID, item.targetPath, useSidecar)
			if prepErr != nil {
				return failWithRollback(prepErr)
			}

			outcome, patchErr := storage.PatchRegionsAtomic(
				item.targetPath,
				[]storage.PatchRegion{{
					Offset:      liveScan.TargetOffset,
					Expected:    liveScan.ExpectedOrig,
					Replacement: liveScan.PatchBytes,
				}},
				sidecarTarget,
			)
			if patchErr != nil {
				return failWithRollback(wrapPatchError(patchErr))
			}

			tx.recordMutated(item.targetPath, entry, outcome.PatchedSHA256, outcome.CreatedBackup)
			res.ChangedCount++
			res.Steps = append(res.Steps, StepResult{
				ActionID: act.ID,
				Target:   act.Target,
				Status:   "patched",
				Detail:   fmt.Sprintf("patched 25 bytes at 0x%X (token 0x%08X)", liveScan.TargetOffset, liveScan.MatchedToken),
			})
			res.Files = append(res.Files, contract.FileChangeDetail{
				ActionID:       act.ID,
				Path:           item.relPath,
				Status:         "modified",
				OriginalSHA256: outcome.OriginalSHA256,
				NewSHA256:      outcome.PatchedSHA256,
				BackupPath:     entry.BackupRelPath,
			})
			if act.SyncSHAManifest && !noSHA {
				pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
			}

		case ActionTypeILMethodStub:
			if item.forceSkipSHA {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "skipped_patch",
					Detail:   "force-skip-sha active; kept assembly unchanged",
				})
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "unchanged",
					OriginalSHA256: item.currentSHA,
					NewSHA256:      item.currentSHA,
				})
				if act.SyncSHAManifest && !noSHA {
					pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
				}
				continue
			}

			if item.alreadyPatched {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "already_patched",
					Detail:   fmt.Sprintf("all %d method(s) already patched", len(item.unmosaicScan.Plans)),
				})
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "unchanged",
					OriginalSHA256: item.currentSHA,
					NewSHA256:      item.currentSHA,
				})
				if act.SyncSHAManifest && !noSHA {
					pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
				}
				continue
			}

			liveScan, scanErr := ScanUnmosaicFile(ctx, item.targetPath, unmosaicOptsForAction(act, req.Options))
			if scanErr != nil {
				return failWithRollback(scanErr)
			}
			if liveScan.PendingCount == 0 {
				res.Steps = append(res.Steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "already_patched",
					Detail:   fmt.Sprintf("all %d method(s) already patched", len(liveScan.Plans)),
				})
				continue
			}

			useSidecar := ""
			if act.RequiresBackup {
				useSidecar = sidecarSuffix
			}
			entry, sidecarTarget, prepErr := tx.prepareFileMutation(ctx, p.verifier, act.ID, item.targetPath, useSidecar)
			if prepErr != nil {
				return failWithRollback(prepErr)
			}

			outcome, patchErr := storage.PatchRegionsAtomic(item.targetPath, liveScan.PendingRegions(), sidecarTarget)
			if patchErr != nil {
				return failWithRollback(wrapPatchError(patchErr))
			}

			tx.recordMutated(item.targetPath, entry, outcome.PatchedSHA256, outcome.CreatedBackup)
			res.ChangedCount++
			res.Steps = append(res.Steps, StepResult{
				ActionID: act.ID,
				Target:   act.Target,
				Status:   "patched",
				Detail:   fmt.Sprintf("patched %d method(s) in-place", liveScan.PendingCount),
			})
			res.Files = append(res.Files, contract.FileChangeDetail{
				ActionID:       act.ID,
				Path:           item.relPath,
				Status:         "modified",
				OriginalSHA256: outcome.OriginalSHA256,
				NewSHA256:      outcome.PatchedSHA256,
				BackupPath:     entry.BackupRelPath,
			})
			if act.SyncSHAManifest && !noSHA {
				pendingSHASync = append(pendingSHASync, shaSyncTarget{baseName: filepath.Base(item.targetPath), targetPath: item.targetPath})
			}

		case ActionTypeSHASync:
			prevSuffix := ""
			if act.RequiresBackup {
				prevSuffix = ".prev"
			}
			entry, prevSidecar, prepErr := tx.prepareFileMutation(ctx, p.verifier, act.ID, item.targetPath, prevSuffix)
			if prepErr != nil {
				return failWithRollback(prepErr)
			}
			// Create .prev sidecar atomically before updating _sha.txt if requested and absent.
			sidecarCreated := false
			if prevSidecar != "" {
				if _, statErr := os.Stat(prevSidecar); errors.Is(statErr, os.ErrNotExist) {
					if _, _, copyErr := storage.CopyFileAtomic(item.targetPath, prevSidecar, 0); copyErr != nil {
						return failWithRollback(copyErr)
					}
					sidecarCreated = true
				}
			}

			dataRoot := plan.layout.DataDir
			if dataRoot == "" {
				dataRoot = filepath.Dir(filepath.Dir(item.targetPath))
			}
			syncRes, syncErr := compat.RefreshAllSHA(ctx, dataRoot, item.targetPath, false)
			if syncErr != nil {
				if sidecarCreated {
					if rmErr := os.Remove(prevSidecar); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
						return failWithRollback(errors.Join(syncErr, rmErr))
					}
				}
				return failWithRollback(syncErr)
			}

			if syncRes.Updated {
				newSHA, hashErr := p.verifier.ComputeFile(ctx, item.targetPath)
				if hashErr != nil {
					return failWithRollback(hashErr)
				}
				tx.recordMutated(item.targetPath, entry, newSHA, sidecarCreated)
				res.ChangedCount++
				shaUpdatedTargets = append(shaUpdatedTargets, syncRes.UpdatedEntries...)
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "modified",
					OriginalSHA256: entry.OriginalSHA256,
					NewSHA256:      newSHA,
					BackupPath:     entry.BackupRelPath,
				})
			} else {
				if sidecarCreated {
					if rmErr := os.Remove(prevSidecar); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
						return failWithRollback(rmErr)
					}
				}
				res.Files = append(res.Files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           item.relPath,
					Status:         "unchanged",
					OriginalSHA256: item.currentSHA,
					NewSHA256:      item.currentSHA,
				})
			}

			res.SHASummary = &contract.SHASummary{
				ManifestPath:   syncRes.ManifestPath,
				Synced:         syncRes.Updated,
				TotalEntries:   syncRes.TotalEntries,
				UpdatedEntries: syncRes.UpdatedEntries,
				SkippedMissing: syncRes.SkippedMissing,
			}
			res.Steps = append(res.Steps, StepResult{
				ActionID: act.ID,
				Target:   act.Target,
				Status:   statusForSync(syncRes.Updated),
				Detail:   fmt.Sprintf("refreshed %d entries (%d updated)", syncRes.TotalEntries, len(syncRes.UpdatedEntries)),
			})

		default:
			return failWithRollback(fmt.Errorf("unsupported patch action type %q", act.Type))
		}
	}

	// Synchronize StreamingAssets/_sha.txt for patched DLL actions when present.
	if len(pendingSHASync) > 0 && plan.layout.HasSHAManifest {
		shaPath := plan.layout.SHAManifestPath
		entry, prevSidecar, prepErr := tx.prepareFileMutation(ctx, p.verifier, "sha-manifest-sync", shaPath, ".prev")
		if prepErr != nil {
			return failWithRollback(prepErr)
		}
		preSHA := entry.OriginalSHA256
		shaChanged := false
		sidecarCreated := false

		// Deduplicate targets to sync preserving order.
		seenTargets := make(map[string]struct{}, len(pendingSHASync))
		for _, target := range pendingSHASync {
			key := strings.ToLower(target.baseName)
			if _, ok := seenTargets[key]; ok {
				continue
			}
			seenTargets[key] = struct{}{}

			newDLLHash, hashErr := p.verifier.ComputeFile(ctx, target.targetPath)
			if hashErr != nil {
				return failWithRollback(hashErr)
			}

			if prevSidecar != "" && !sidecarCreated {
				if _, statErr := os.Stat(prevSidecar); errors.Is(statErr, os.ErrNotExist) {
					if _, _, copyErr := storage.CopyFileAtomic(shaPath, prevSidecar, 0); copyErr != nil {
						return failWithRollback(copyErr)
					}
					sidecarCreated = true
				}
			}

			syncRes, syncErr := compat.SyncTargetSHA(ctx, shaPath, target.baseName, newDLLHash, false)
			if syncErr != nil {
				if sidecarCreated {
					if rmErr := os.Remove(prevSidecar); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
						return failWithRollback(errors.Join(syncErr, rmErr))
					}
				}
				return failWithRollback(syncErr)
			}
			if syncRes.Updated {
				shaChanged = true
				shaUpdatedTargets = append(shaUpdatedTargets, syncRes.UpdatedEntries...)
			}
		}

		if shaChanged {
			postSHA, hashErr := p.verifier.ComputeFile(ctx, shaPath)
			if hashErr != nil {
				return failWithRollback(hashErr)
			}
			tx.recordMutated(shaPath, entry, postSHA, sidecarCreated)
			res.ChangedCount++
			shaRel, relErr := relativeToRoot(plan.layout.GameRoot, shaPath)
			if relErr != nil {
				return failWithRollback(relErr)
			}
			res.Files = append(res.Files, contract.FileChangeDetail{
				ActionID:       "sha-manifest-sync",
				Path:           shaRel,
				Status:         "modified",
				OriginalSHA256: preSHA,
				NewSHA256:      postSHA,
				BackupPath:     entry.BackupRelPath,
			})
		} else if sidecarCreated {
			if rmErr := os.Remove(prevSidecar); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return failWithRollback(rmErr)
			}
		}

		res.SHASummary = &contract.SHASummary{
			ManifestPath:   shaPath,
			Synced:         shaChanged,
			TotalEntries:   len(shaUpdatedTargets),
			UpdatedEntries: shaUpdatedTargets,
			SkippedMissing: []string{},
		}
	}

	// Persist rollback metadata only when new rollback entries were recorded or didn't exist yet.
	if len(tx.newEntries) > 0 {
		mergedMeta := tx.buildMergedMetadata(hasExistingMeta)
		if err := writeRollbackMetadataAtomic(metaPath, mergedMeta); err != nil {
			return failWithRollback(err)
		}
		res.BackupDir = rollbackDir
	} else if hasExistingMeta {
		res.BackupDir = rollbackDir
	}

	res.Success = true
	res.DurationMs = elapsedMillis(p.now(), start)
	if hookErr := p.runAfterHooks(ctx, StageApply, &req, &res); hookErr != nil {
		res.Success = false
		return res, hookErr
	}
	return res, nil
}

// Rollback restores modified files from isolated rollback metadata in reverse order,
// verifies original SHA-256 integrity, and cleans up created backups and state files.
func (p *CorePipeline) Rollback(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := p.runBeforeHooks(ctx, StageRollback, &req); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageRollback, req)
	finish := func(r Result, err error) (Result, error) {
		r.DurationMs = elapsedMillis(p.now(), start)
		if err != nil {
			r.Success = false
			if hookErr := p.runAfterHooks(ctx, StageRollback, &req, &r); hookErr != nil {
				return r, errors.Join(err, hookErr)
			}
			return r, err
		}
		r.Success = true
		if hookErr := p.runAfterHooks(ctx, StageRollback, &req, &r); hookErr != nil {
			r.Success = false
			return r, hookErr
		}
		return r, nil
	}

	if strings.TrimSpace(req.GameDir) == "" {
		return finish(res, fmt.Errorf("%w: game directory is required", ErrMissingGameAsset))
	}

	resolver := p.resolverFor(req)
	layout, err := resolver.ResolveGameLayout(req.GameDir, p.stubName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return finish(res, fmt.Errorf("%w: %v", ErrMissingGameAsset, err))
		}
		return finish(res, err)
	}
	res.GameDir = layout.GameRoot

	patchID := strings.TrimSpace(req.Manifest.ID)
	if patchID == "" && req.Options != nil {
		patchID = strings.TrimSpace(req.Options["patchId"])
	}

	meta, metaDir, foundMeta, err := p.findRollbackMetadata(resolver, layout.GameRoot, patchID)
	if err != nil {
		return finish(res, err)
	}

	if !foundMeta {
		// Fallback to legacy .orig backups only when an explicit manifest with restore_orig_backup
		// has at least one .orig file present on disk.
		legacyRes, ok, legacyErr := p.tryLegacyOrigRollback(ctx, req, layout, &res, start)
		if ok || legacyErr != nil {
			return finish(legacyRes, legacyErr)
		}
		return finish(res, fmt.Errorf("%w: no rollback metadata or .orig backup found in %q", ErrBackupNotFound, layout.GameRoot))
	}

	res.PatchID = meta.PatchID
	res.PatchVersion = meta.PatchVersion
	res.Files = make([]contract.FileChangeDetail, 0, len(meta.Entries))
	res.Steps = make([]StepResult, 0, len(meta.Entries))

	if req.DryRun {
		for i := len(meta.Entries) - 1; i >= 0; i-- {
			entry := meta.Entries[i]
			res.Steps = append(res.Steps, StepResult{
				ActionID: entry.ActionID,
				Target:   entry.RelativePath,
				Status:   "planned_restore",
				Detail:   "dry-run: would restore from " + entry.BackupRelPath,
			})
			res.Files = append(res.Files, contract.FileChangeDetail{
				ActionID:       entry.ActionID,
				Path:           entry.RelativePath,
				Status:         "planned_restore",
				OriginalSHA256: entry.OriginalSHA256,
				BackupPath:     entry.BackupRelPath,
			})
		}
		return finish(res, nil)
	}

	// Restore in strict reverse order.
	for i := len(meta.Entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return finish(res, err)
		}
		entry := meta.Entries[i]
		safeRel, valErr := storage.ValidateRelativePath(entry.RelativePath)
		if valErr != nil {
			return finish(res, fmt.Errorf("invalid rollback relative path %q: %w", entry.RelativePath, valErr))
		}
		targetPath, _, resErr := resolver.ResolveTargetPath(layout.GameRoot, safeRel)
		if resErr != nil {
			return finish(res, resErr)
		}

		if entry.IsNewFile || !entry.ExistedBefore {
			if rmErr := os.Remove(targetPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return finish(res, fmt.Errorf("remove added file %q: %w", targetPath, rmErr))
			}
			res.RestoredCount++
			res.Steps = append(res.Steps, StepResult{
				ActionID: entry.ActionID,
				Target:   safeRel,
				Status:   "removed",
				Detail:   "removed newly created file",
			})
			res.Files = append(res.Files, contract.FileChangeDetail{
				ActionID: entry.ActionID,
				Path:     safeRel,
				Status:   "removed",
			})
			continue
		}

		safeBakRel, valBakErr := storage.ValidateRelativePath(entry.BackupRelPath)
		if valBakErr != nil {
			return finish(res, fmt.Errorf("invalid backup relative path %q: %w", entry.BackupRelPath, valBakErr))
		}
		bakFile := filepath.Join(metaDir, filepath.FromSlash(safeBakRel))
		if _, statErr := os.Stat(bakFile); err != nil && errors.Is(statErr, os.ErrNotExist) {
			return finish(res, fmt.Errorf("%w: backup file missing at %q", ErrBackupNotFound, bakFile))
		}

		_, restoredSHA, copyErr := storage.CopyFileAtomic(bakFile, targetPath, 0)
		if copyErr != nil {
			return finish(res, fmt.Errorf("restore %q from backup: %w", targetPath, copyErr))
		}
		if entry.OriginalSHA256 != "" && !strings.EqualFold(restoredSHA, entry.OriginalSHA256) {
			return finish(res, fmt.Errorf("%w: restored SHA-256 mismatch for %q: expected %s, got %s", ErrSecurityVerification, safeRel, entry.OriginalSHA256, restoredSHA))
		}

		if entry.SidecarCreated && entry.SidecarRelPath != "" {
			if safeSidecar, sErr := storage.ValidateRelativePath(entry.SidecarRelPath); sErr == nil {
				sidecarAbs := filepath.Join(layout.GameRoot, filepath.FromSlash(safeSidecar))
				if rmErr := os.Remove(sidecarAbs); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
					return finish(res, fmt.Errorf("remove sidecar backup %q: %w", sidecarAbs, rmErr))
				}
			}
		}

		res.RestoredCount++
		res.Steps = append(res.Steps, StepResult{
			ActionID: entry.ActionID,
			Target:   safeRel,
			Status:   "restored",
			Detail:   "restored and verified original SHA-256",
		})
		res.Files = append(res.Files, contract.FileChangeDetail{
			ActionID:       entry.ActionID,
			Path:           safeRel,
			Status:         "restored",
			OriginalSHA256: entry.OriginalSHA256,
			NewSHA256:      restoredSHA,
			BackupPath:     entry.BackupRelPath,
		})
	}

	// Clean up isolated rollback metadata directory & empty parent dirs created by AICP.
	if err := cleanupRollbackDir(layout.GameRoot, metaDir, meta.CreatedDirs); err != nil {
		return finish(res, err)
	}
	return finish(res, nil)
}

func (p *CorePipeline) buildVerifiedPlan(ctx context.Context, req Request) (*verifiedPlan, error) {
	errs, _ := manifest.ValidateManifest(&req.Manifest, manifest.DefaultValidationOptions())
	if len(errs) > 0 {
		return nil, fmt.Errorf("manifest validation failed: %s", strings.Join(errs, "; "))
	}

	if pkgPath := strings.TrimSpace(optionVal(req.Options, "packagePath")); pkgPath != "" {
		if err := p.verifier.VerifyFile(ctx, pkgPath, req.Manifest.SHA256); err != nil {
			return nil, fmt.Errorf("%w: package integrity check failed: %v", ErrSecurityVerification, err)
		}
	}

	if gv := strings.TrimSpace(optionVal(req.Options, "gameVersion")); gv != "" {
		matched, err := compat.MatchGameVersion(gv, req.Manifest.CompatibleGameVersions)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCompatMismatch, err)
		}
		if !matched {
			return nil, fmt.Errorf("%w: game version %q is incompatible with %v", ErrCompatMismatch, gv, req.Manifest.CompatibleGameVersions)
		}
	}

	resolver := p.resolverFor(req)
	layout, err := resolver.ResolveGameLayout(req.GameDir, p.stubName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %v", ErrMissingGameAsset, err)
		}
		return nil, err
	}
	if isOptionTrue(req.Options, "requireStub") && !layout.HasStub {
		return nil, fmt.Errorf("%w: configured stub executable not found in %q", ErrMissingGameAsset, layout.GameRoot)
	}

	plan := &verifiedPlan{
		layout:  layout,
		actions: make([]verifiedAction, 0, len(req.Manifest.Actions)),
		steps:   make([]StepResult, 0, len(req.Manifest.Actions)),
		files:   make([]contract.FileChangeDetail, 0, len(req.Manifest.Actions)),
	}

	globalForceSkip := isOptionTrue(req.Options, "forceSkipSha")
	for _, act := range req.Manifest.Actions {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		targetPath, relPath, resolveErr := resolveActionTarget(resolver, layout, act.Target)
		if resolveErr != nil {
			return plan, resolveErr
		}
		curSHA, hashErr := p.verifier.ComputeFile(ctx, targetPath)
		if hashErr != nil {
			return plan, hashErr
		}

		forceSkip := globalForceSkip || strings.EqualFold(strings.TrimSpace(act.Params["forceSkipSha"]), "true")
		item := verifiedAction{
			action:       act,
			targetPath:   targetPath,
			relPath:      relPath,
			currentSHA:   curSHA,
			forceSkipSHA: forceSkip,
		}

		switch act.Type {
		case ActionTypeILBinaryPatch:
			if forceSkip {
				plan.steps = append(plan.steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "verified",
					Detail:   "force-skip-sha active; target assembly readable",
				})
				plan.files = append(plan.files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           relPath,
					Status:         "verified",
					OriginalSHA256: curSHA,
				})
			} else {
				scan, scanErr := ScanUnsafeAssemFile(ctx, targetPath, act.Params["sceneString"])
				if scanErr != nil {
					return plan, scanErr
				}
				item.unsafeScan = scan
				item.alreadyPatched = scan.IsAlreadyPatched
				status := "verified"
				detail := fmt.Sprintf("located XX.IN::Awake block at 0x%X (token 0x%08X)", scan.TargetOffset, scan.MatchedToken)
				if scan.IsAlreadyPatched {
					status = "already_patched"
					detail = fmt.Sprintf("already patched at 0x%X", scan.TargetOffset)
				}
				plan.steps = append(plan.steps, StepResult{ActionID: act.ID, Target: act.Target, Status: status, Detail: detail})
				plan.files = append(plan.files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           relPath,
					Status:         status,
					OriginalSHA256: curSHA,
					Detail:         detail,
				})
			}

		case ActionTypeILMethodStub:
			if forceSkip {
				plan.steps = append(plan.steps, StepResult{
					ActionID: act.ID,
					Target:   act.Target,
					Status:   "verified",
					Detail:   "force-skip-sha active; target assembly readable",
				})
				plan.files = append(plan.files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           relPath,
					Status:         "verified",
					OriginalSHA256: curSHA,
				})
			} else {
				scan, scanErr := ScanUnmosaicFile(ctx, targetPath, unmosaicOptsForAction(act, req.Options))
				if scanErr != nil {
					return plan, scanErr
				}
				item.unmosaicScan = scan
				item.alreadyPatched = scan.PendingCount == 0
				status := "verified"
				detail := fmt.Sprintf("located %d target method(s) (%d pending)", len(scan.Plans), scan.PendingCount)
				if item.alreadyPatched {
					status = "already_patched"
					detail = fmt.Sprintf("all %d target method(s) already patched", len(scan.Plans))
				}
				plan.steps = append(plan.steps, StepResult{ActionID: act.ID, Target: act.Target, Status: status, Detail: detail})
				plan.files = append(plan.files, contract.FileChangeDetail{
					ActionID:       act.ID,
					Path:           relPath,
					Status:         status,
					OriginalSHA256: curSHA,
					Detail:         detail,
				})
			}

		case ActionTypeSHASync:
			dataRoot := layout.DataDir
			if dataRoot == "" {
				dataRoot = filepath.Dir(filepath.Dir(targetPath))
			}
			shaRes, valErr := compat.ValidateSHAManifest(ctx, dataRoot, targetPath)
			if valErr != nil {
				return plan, valErr
			}
			item.shaManifestInfo = shaRes
			detail := fmt.Sprintf("validated %d _sha.txt entries (%d missing on disk)", shaRes.TotalEntries, len(shaRes.SkippedMissing))
			plan.steps = append(plan.steps, StepResult{ActionID: act.ID, Target: act.Target, Status: "verified", Detail: detail})
			plan.files = append(plan.files, contract.FileChangeDetail{
				ActionID:       act.ID,
				Path:           relPath,
				Status:         "verified",
				OriginalSHA256: curSHA,
				Detail:         detail,
			})
			plan.shaSummary = &contract.SHASummary{
				ManifestPath:   shaRes.ManifestPath,
				Synced:         false,
				TotalEntries:   shaRes.TotalEntries,
				UpdatedEntries: []string{},
				SkippedMissing: shaRes.SkippedMissing,
			}

		default:
			return plan, fmt.Errorf("unsupported patch action type %q", act.Type)
		}

		plan.actions = append(plan.actions, item)
	}

	if plan.shaSummary == nil && layout.HasSHAManifest {
		shaRes, valErr := compat.ValidateSHAManifest(ctx, layout.DataDir, layout.SHAManifestPath)
		if valErr != nil {
			return plan, valErr
		}
		plan.shaSummary = &contract.SHASummary{
			ManifestPath:   shaRes.ManifestPath,
			Synced:         false,
			TotalEntries:   shaRes.TotalEntries,
			UpdatedEntries: []string{},
			SkippedMissing: shaRes.SkippedMissing,
		}
	}

	return plan, nil
}

func (p *CorePipeline) newBaseResult(stage Stage, req Request) Result {
	return Result{
		PatcherID:    p.id,
		Stage:        stage,
		Success:      false,
		GameDir:      req.GameDir,
		PatchID:      req.Manifest.ID,
		PatchVersion: req.Manifest.Version,
		DryRun:       req.DryRun,
		Files:        []contract.FileChangeDetail{},
		Steps:        []StepResult{},
	}
}

func (p *CorePipeline) resolverFor(req Request) *storage.PathResolver {
	if p.resolver != nil {
		return p.resolver
	}
	return storage.NewPathResolver(storage.ResolverConfig{})
}

func (p *CorePipeline) runBeforeHooks(ctx context.Context, stage Stage, req *Request) error {
	for _, h := range p.hooks {
		if h == nil {
			continue
		}
		if err := h.BeforeStage(ctx, stage, req); err != nil {
			return fmt.Errorf("stage hook %q before %s: %w", h.HookID(), stage, err)
		}
	}
	return nil
}

func (p *CorePipeline) runAfterHooks(ctx context.Context, stage Stage, req *Request, res *Result) error {
	for _, h := range p.hooks {
		if h == nil {
			continue
		}
		if err := h.AfterStage(ctx, stage, req, res); err != nil {
			return fmt.Errorf("stage hook %q after %s: %w", h.HookID(), stage, err)
		}
	}
	return nil
}

func (p *CorePipeline) findRollbackMetadata(resolver *storage.PathResolver, gameRoot, patchID string) (rollbackMetadata, string, bool, error) {
	if patchID != "" {
		dir, err := resolver.RollbackRoot(gameRoot, patchID)
		if err != nil {
			return rollbackMetadata{}, "", false, err
		}
		meta, exists, err := loadRollbackMetadataIfExists(filepath.Join(dir, rollbackMetaFilename))
		return meta, dir, exists, err
	}

	rootDir, err := resolver.RollbackRoot(gameRoot, "")
	if err != nil {
		return rollbackMetadata{}, "", false, err
	}
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rollbackMetadata{}, "", false, nil
		}
		return rollbackMetadata{}, "", false, fmt.Errorf("read rollback directory %q: %w", rootDir, err)
	}

	type candidate struct {
		meta rollbackMetadata
		dir  string
	}
	var found []candidate
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		subDir := filepath.Join(rootDir, ent.Name())
		m, ok, loadErr := loadRollbackMetadataIfExists(filepath.Join(subDir, rollbackMetaFilename))
		if loadErr != nil {
			return rollbackMetadata{}, "", false, loadErr
		}
		if ok {
			found = append(found, candidate{meta: m, dir: subDir})
		}
	}
	if len(found) == 0 {
		return rollbackMetadata{}, "", false, nil
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].meta.AppliedAt > found[j].meta.AppliedAt
	})
	return found[0].meta, found[0].dir, true, nil
}

func (p *CorePipeline) tryLegacyOrigRollback(
	ctx context.Context,
	req Request,
	layout storage.GameLayout,
	res *Result,
	start time.Time,
) (Result, bool, error) {
	if strings.TrimSpace(req.Manifest.ID) == "" || len(req.Manifest.Actions) == 0 {
		return *res, false, nil
	}
	suffix := strings.TrimSpace(req.Manifest.Rollback.BackupSuffix)
	if suffix == "" {
		suffix = ".orig"
	}

	resolver := p.resolverFor(req)
	type legacyTarget struct {
		actionID   string
		relPath    string
		targetPath string
		bakPath    string
	}
	var targets []legacyTarget
	for _, act := range req.Manifest.Actions {
		targetPath, relPath, err := resolveActionTarget(resolver, layout, act.Target)
		if err != nil {
			continue
		}
		bakPath := targetPath + suffix
		if info, statErr := os.Stat(bakPath); statErr == nil && info.Mode().IsRegular() {
			targets = append(targets, legacyTarget{
				actionID:   act.ID,
				relPath:    relPath,
				targetPath: targetPath,
				bakPath:    bakPath,
			})
		}
	}
	if len(targets) == 0 {
		return *res, false, nil
	}

	if req.DryRun {
		for i := len(targets) - 1; i >= 0; i-- {
			t := targets[i]
			res.Steps = append(res.Steps, StepResult{
				ActionID: t.actionID,
				Target:   t.relPath,
				Status:   "planned_restore",
				Detail:   "dry-run: would restore from " + filepath.Base(t.bakPath),
			})
		}
		res.Success = true
		res.DurationMs = elapsedMillis(p.now(), start)
		return *res, true, nil
	}

	noSHA := isOptionTrue(req.Options, "noSha")
	for i := len(targets) - 1; i >= 0; i-- {
		t := targets[i]
		_, restoredSHA, err := storage.CopyFileAtomic(t.bakPath, t.targetPath, 0)
		if err != nil {
			res.DurationMs = elapsedMillis(p.now(), start)
			return *res, true, err
		}
		res.RestoredCount++
		res.Steps = append(res.Steps, StepResult{
			ActionID: t.actionID,
			Target:   t.relPath,
			Status:   "restored",
			Detail:   "restored from legacy backup " + filepath.Base(t.bakPath),
		})
		res.Files = append(res.Files, contract.FileChangeDetail{
			ActionID:   t.actionID,
			Path:       t.relPath,
			Status:     "restored",
			NewSHA256:  restoredSHA,
			BackupPath: filepath.Base(t.bakPath),
		})
		if req.Manifest.Rollback.ResyncSHA && !noSHA && layout.HasSHAManifest {
			if _, syncErr := compat.SyncTargetSHA(ctx, layout.SHAManifestPath, filepath.Base(t.targetPath), restoredSHA, false); syncErr != nil {
				res.DurationMs = elapsedMillis(p.now(), start)
				return *res, true, syncErr
			}
		}
	}

	res.Success = true
	res.DurationMs = elapsedMillis(p.now(), start)
	return *res, true, nil
}

type applyTx struct {
	gameRoot       string
	rollbackDir    string
	manifest       contract.PatchManifest
	existingMeta   *rollbackMetadata
	now            time.Time
	newEntries     []rollbackEntry
	mutatedTargets map[string]bool
	createdDirs    []string
	createdDirSet  map[string]struct{}
}

func newApplyTx(gameRoot, rollbackDir string, m contract.PatchManifest, existing *rollbackMetadata, now time.Time) *applyTx {
	return &applyTx{
		gameRoot:       gameRoot,
		rollbackDir:    rollbackDir,
		manifest:       m,
		existingMeta:   existing,
		now:            now,
		mutatedTargets: make(map[string]bool),
		createdDirSet:  make(map[string]struct{}),
	}
}

func (tx *applyTx) ensureDirTracked(dir string) error {
	cleanDir := filepath.Clean(dir)
	cleanRoot := filepath.Clean(tx.gameRoot)
	var toCreate []string
	cur := cleanDir
	for cur != cleanRoot && cur != filepath.Dir(cur) {
		if _, err := os.Stat(cur); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat directory %q: %w", cur, err)
		}
		toCreate = append(toCreate, cur)
		cur = filepath.Dir(cur)
	}
	for i := len(toCreate) - 1; i >= 0; i-- {
		d := toCreate[i]
		if err := os.Mkdir(d, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create directory %q: %w", d, err)
		}
		if _, seen := tx.createdDirSet[d]; !seen {
			tx.createdDirSet[d] = struct{}{}
			tx.createdDirs = append(tx.createdDirs, d)
		}
	}
	return nil
}

func (tx *applyTx) hasExistingEntry(relPath string) (rollbackEntry, bool) {
	if tx.existingMeta != nil {
		for _, e := range tx.existingMeta.Entries {
			if e.RelativePath == relPath {
				return e, true
			}
		}
	}
	for _, e := range tx.newEntries {
		if e.RelativePath == relPath {
			return e, true
		}
	}
	return rollbackEntry{}, false
}

func (tx *applyTx) prepareFileMutation(
	ctx context.Context,
	verifier compat.Verifier,
	actionID, targetPath, sidecarSuffix string,
) (entry rollbackEntry, sidecarPath string, err error) {
	relPath, err := relativeToRoot(tx.gameRoot, targetPath)
	if err != nil {
		return rollbackEntry{}, "", err
	}
	if sidecarSuffix != "" {
		sidecarPath = targetPath + sidecarSuffix
	}
	if existing, ok := tx.hasExistingEntry(relPath); ok {
		return existing, sidecarPath, nil
	}

	origSHA, err := verifier.ComputeFile(ctx, targetPath)
	if err != nil {
		return rollbackEntry{}, "", err
	}

	backupRel := filepath.ToSlash(filepath.Join("files", filepath.FromSlash(relPath)+".bak"))
	backupAbs := filepath.Join(tx.rollbackDir, filepath.FromSlash(backupRel))
	if err := tx.ensureDirTracked(filepath.Dir(backupAbs)); err != nil {
		return rollbackEntry{}, "", err
	}
	if _, _, err := storage.CopyFileAtomic(targetPath, backupAbs, 0); err != nil {
		return rollbackEntry{}, "", fmt.Errorf("backup %q: %w", relPath, err)
	}

	sidecarRel := ""
	if sidecarPath != "" {
		if sr, sErr := relativeToRoot(tx.gameRoot, sidecarPath); sErr == nil {
			sidecarRel = sr
		}
	}

	entry = rollbackEntry{
		ActionID:       actionID,
		RelativePath:   relPath,
		BackupRelPath:  backupRel,
		SidecarRelPath: sidecarRel,
		OriginalSHA256: origSHA,
		ExistedBefore:  true,
	}
	return entry, sidecarPath, nil
}

func (tx *applyTx) recordMutated(targetPath string, entry rollbackEntry, newSHA string, sidecarCreated bool) {
	entry.PatchedSHA256 = newSHA
	if sidecarCreated {
		entry.SidecarCreated = true
	}
	tx.mutatedTargets[targetPath] = true

	for i := range tx.newEntries {
		if tx.newEntries[i].RelativePath == entry.RelativePath {
			tx.newEntries[i].PatchedSHA256 = newSHA
			if sidecarCreated {
				tx.newEntries[i].SidecarCreated = true
			}
			return
		}
	}
	if tx.existingMeta != nil {
		for _, e := range tx.existingMeta.Entries {
			if e.RelativePath == entry.RelativePath {
				return
			}
		}
	}
	tx.newEntries = append(tx.newEntries, entry)
}

func (tx *applyTx) rollbackNewChanges(ctx context.Context, verifier compat.Verifier) error {
	for i := len(tx.newEntries) - 1; i >= 0; i-- {
		entry := tx.newEntries[i]
		targetPath := filepath.Join(tx.gameRoot, filepath.FromSlash(entry.RelativePath))
		if tx.mutatedTargets[targetPath] {
			backupAbs := filepath.Join(tx.rollbackDir, filepath.FromSlash(entry.BackupRelPath))
			_, restoredSHA, copyErr := storage.CopyFileAtomic(backupAbs, targetPath, 0)
			if copyErr != nil {
				return fmt.Errorf("auto-restore %q: %w", targetPath, copyErr)
			}
			if entry.OriginalSHA256 != "" && !strings.EqualFold(restoredSHA, entry.OriginalSHA256) {
				return fmt.Errorf("auto-restore checksum mismatch for %q", entry.RelativePath)
			}
		}
		if entry.SidecarCreated && entry.SidecarRelPath != "" {
			sidecarAbs := filepath.Join(tx.gameRoot, filepath.FromSlash(entry.SidecarRelPath))
			if rmErr := os.Remove(sidecarAbs); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return fmt.Errorf("remove sidecar %q during auto-rollback: %w", sidecarAbs, rmErr)
			}
		}
	}

	if tx.existingMeta == nil {
		if rmErr := os.RemoveAll(tx.rollbackDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("remove rollback dir %q: %w", tx.rollbackDir, rmErr)
		}
		for i := len(tx.createdDirs) - 1; i >= 0; i-- {
			if err := removeDirIfEmpty(tx.createdDirs[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *applyTx) buildMergedMetadata(hasExisting bool) rollbackMetadata {
	meta := rollbackMetadata{
		SchemaVersion: contract.CurrentSchemaVersion,
		PatchID:       tx.manifest.ID,
		PatchVersion:  tx.manifest.Version,
		GameRoot:      tx.gameRoot,
		AppliedAt:     tx.now.UTC().Format(time.RFC3339),
	}
	if hasExisting && tx.existingMeta != nil {
		meta.Entries = append(meta.Entries, tx.existingMeta.Entries...)
		meta.CreatedDirs = append(meta.CreatedDirs, tx.existingMeta.CreatedDirs...)
	}
	meta.Entries = append(meta.Entries, tx.newEntries...)
	for _, d := range tx.createdDirs {
		if rel, err := relativeToRoot(tx.gameRoot, d); err == nil {
			meta.CreatedDirs = append(meta.CreatedDirs, rel)
		}
	}
	return meta
}

func loadRollbackMetadataIfExists(path string) (meta rollbackMetadata, exists bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rollbackMetadata{}, false, nil
		}
		return rollbackMetadata{}, false, fmt.Errorf("open rollback metadata %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close rollback metadata %q: %w", path, closeErr)
		}
	}()

	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	if err := dec.Decode(&meta); err != nil {
		return rollbackMetadata{}, false, fmt.Errorf("decode rollback metadata %q: %w", path, err)
	}
	return meta, true, nil
}

func writeRollbackMetadataAtomic(path string, meta rollbackMetadata) error {
	payload, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal rollback metadata: %w", err)
	}
	_, _, err = storage.WriteFileAtomicStream(path, 0o644, func(w io.Writer) error {
		if _, wErr := w.Write(payload); wErr != nil {
			return wErr
		}
		_, wErr := io.WriteString(w, "\n")
		return wErr
	})
	return err
}

func cleanupRollbackDir(gameRoot, metaDir string, createdRelDirs []string) error {
	if err := os.RemoveAll(metaDir); err != nil {
		return fmt.Errorf("remove rollback metadata directory %q: %w", metaDir, err)
	}
	for i := len(createdRelDirs) - 1; i >= 0; i-- {
		safeRel, err := storage.ValidateRelativePath(createdRelDirs[i])
		if err != nil {
			continue
		}
		absDir := filepath.Join(gameRoot, filepath.FromSlash(safeRel))
		if rmErr := removeDirIfEmpty(absDir); rmErr != nil {
			return rmErr
		}
	}
	aicpRollback := filepath.Join(gameRoot, ".aicp", "rollback")
	if err := removeDirIfEmpty(aicpRollback); err != nil {
		return err
	}
	return removeDirIfEmpty(filepath.Join(gameRoot, ".aicp"))
}

func removeDirIfEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect directory %q: %w", dir, err)
	}
	if len(entries) > 0 {
		return nil
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty directory %q: %w", dir, err)
	}
	return nil
}

func resolveActionTarget(resolver *storage.PathResolver, layout storage.GameLayout, actionTarget string) (resolvedPath, relPath string, err error) {
	safeRel, err := storage.ValidateRelativePath(actionTarget)
	if err != nil {
		return "", "", fmt.Errorf("invalid action target %q: %w", actionTarget, err)
	}
	if layout.DirectTarget != "" && storage.MatchManifestEntry(safeRel, filepath.Base(layout.DirectTarget)) {
		rel, relErr := relativeToRoot(layout.GameRoot, layout.DirectTarget)
		if relErr != nil {
			rel = filepath.Base(layout.DirectTarget)
		}
		return layout.DirectTarget, rel, nil
	}

	resolved, err := storage.ResolveExistingRelative(layout.GameRoot, safeRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("%w: target %q under %q", ErrMissingGameAsset, safeRel, layout.GameRoot)
		}
		return "", "", err
	}
	rel, err := relativeToRoot(layout.GameRoot, resolved)
	if err != nil {
		return "", "", err
	}
	return resolved, rel, nil
}

func relativeToRoot(root, target string) (string, error) {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return "", fmt.Errorf("compute relative path from %q to %q: %w", root, target, err)
	}
	slashRel := filepath.ToSlash(rel)
	if slashRel == ".." || strings.HasPrefix(slashRel, "../") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q escapes root %q", target, root)
	}
	return slashRel, nil
}

func unmosaicOptsForAction(act contract.ManifestAction, opts map[string]string) UnmosaicOptions {
	method := strings.TrimSpace(act.Method)
	if method == "" {
		method = DefaultUnmosaicMethod
	}
	typeFilter := strings.TrimSpace(act.Params["typeFilter"])
	if typeFilter == "" {
		typeFilter = strings.TrimSpace(optionVal(opts, "typeFilter"))
	}
	mode := strings.TrimSpace(act.Params["mode"])
	if mode == "" {
		mode = strings.TrimSpace(optionVal(opts, "unmosaicMode"))
	}
	return UnmosaicOptions{
		MethodName: method,
		TypeFilter: typeFilter,
		ForceMode:  mode,
	}
}

func wrapPatchError(err error) error {
	if errors.Is(err, storage.ErrCircuitBreaker) {
		return fmt.Errorf("%w: %v", ErrSecurityVerification, err)
	}
	return err
}

func statusForSync(updated bool) string {
	if updated {
		return "synced"
	}
	return "unchanged"
}

func optionVal(opts map[string]string, key string) string {
	if opts == nil {
		return ""
	}
	return opts[key]
}

func isOptionTrue(opts map[string]string, key string) bool {
	return strings.EqualFold(strings.TrimSpace(optionVal(opts, key)), "true")
}

func elapsedMillis(end, start time.Time) int64 {
	ms := end.Sub(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}
