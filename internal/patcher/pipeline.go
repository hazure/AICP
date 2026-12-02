package patcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/manifest"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/registry"
	"github.com/hazure/aicp/internal/storage"
)

const rollbackMetaFilename = "metadata.json"

// CorePipelineOptions configures dependencies, concurrency, and progress streaming
// for the decoupled R4 PatchPipeline.
type CorePipelineOptions struct {
	PatcherID   string
	Registry    *registry.Registry
	Resolver    *storage.PathResolver
	Sandbox     *storage.Sandbox
	Verifier    compat.Verifier
	StubName    string
	Hooks       []StageHook
	LogWriter   io.Writer
	Concurrency int
	Progress    *perf.ProgressReporter
	Now         func() time.Time
}

// CorePipeline orchestrates manifest verification, layered concurrent execution,
// sandbox defense, lifecycle hooks, registry-resolved action handlers, and atomic rollback.
type CorePipeline struct {
	id          string
	reg         *registry.Registry
	resolver    *storage.PathResolver
	sandbox     *storage.Sandbox
	verifier    compat.Verifier
	stubName    string
	hooks       []StageHook
	logWriter   io.Writer
	concurrency int
	progress    *perf.ProgressReporter
	now         func() time.Time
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
	sb := opts.Sandbox
	if sb == nil {
		sb = storage.NewSandbox(res, storage.DefaultSandboxPolicy())
	}
	ver := opts.Verifier
	if ver == nil {
		ver = compat.SHA256Verifier{}
	}
	conc := opts.Concurrency
	if conc <= 0 {
		conc = runtime.NumCPU()
		if conc < 1 {
			conc = 1
		}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &CorePipeline{
		id:          id,
		reg:         opts.Registry,
		resolver:    res,
		sandbox:     sb,
		verifier:    ver,
		stubName:    strings.TrimSpace(opts.StubName),
		hooks:       append([]StageHook(nil), opts.Hooks...),
		logWriter:   opts.LogWriter,
		concurrency: conc,
		progress:    opts.Progress,
		now:         nowFn,
	}
}

var _ Pipeline = (*CorePipeline)(nil)

type verifiedAction struct {
	layerIdx int
	action   contract.ManifestAction
	handler  ActionHandler
	actCtx   ActionContext
	outcome  ActionOutcome
}

type verifiedPlan struct {
	layout     storage.GameLayout
	execPlan   manifest.ExecutionPlan
	actions    []verifiedAction
	steps      []StepResult
	files      []contract.FileChangeDetail
	shaSummary *contract.SHASummary
}

type rollbackMetadata struct {
	SchemaVersion int             `json:"schemaVersion"`
	PatchID       string          `json:"patchId"`
	PatchVersion  string          `json:"patchVersion"`
	GameRoot      string          `json:"gameRoot"`
	AppliedAt     string          `json:"appliedAt"`
	Entries       []RollbackEntry `json:"entries"`
	CreatedDirs   []string        `json:"createdDirs,omitempty"`
}

// Verify runs lifecycle hooks, validates manifest & dependencies, enforces sandbox rules,
// and invokes registered ActionHandlers concurrently within each topological layer without mutating disk.
func (p *CorePipeline) Verify(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageVerify, req)
	prog := p.progressFor(req)

	hookEntries, hookErr := collectOrderedHooks(ctx, p.reg, p.hooks)
	if hookErr != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, hookErr
	}
	if err := p.runBeforeHooks(ctx, StageVerify, &req, &res, hookEntries); err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	if err := reportProgress(prog, 0, "verify start"); err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	plan, err := p.buildVerifiedPlan(ctx, req, prog, 0, 100)
	res.DurationMs = elapsedMillis(p.now(), start)
	if plan != nil {
		res.GameDir = plan.layout.GameRoot
		res.Steps = plan.steps
		res.Files = plan.files
		res.SHASummary = plan.shaSummary
		res.ExecutionLayers = plan.execPlan.Layers
		res.VerifiedCount = len(plan.files)
	}
	if err != nil {
		if afterErr := p.runAfterHooks(ctx, StageVerify, &req, &res, hookEntries); afterErr != nil {
			return res, errors.Join(err, afterErr)
		}
		return res, err
	}

	if err := reportProgress(prog, 100, "verify complete"); err != nil {
		return res, err
	}

	res.Success = true
	if afterErr := p.runAfterHooks(ctx, StageVerify, &req, &res, hookEntries); afterErr != nil {
		res.Success = false
		return res, afterErr
	}
	return res, nil
}

// Apply verifies the manifest + sandbox + dependency order, prepares isolated backups,
// executes independent same-layer actions concurrently via bounded worker pools (serializing
// per target path), synchronizes _sha.txt, and triggers automatic reverse-order rollback on failure.
func (p *CorePipeline) Apply(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageApply, req)
	prog := p.progressFor(req)

	hookEntries, hookErr := collectOrderedHooks(ctx, p.reg, p.hooks)
	if hookErr != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, hookErr
	}
	if err := p.runBeforeHooks(ctx, StageApply, &req, &res, hookEntries); err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	if err := reportProgress(prog, 0, "apply verify"); err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	verifyEndPct := 40
	if req.DryRun {
		verifyEndPct = 100
	}
	plan, err := p.buildVerifiedPlan(ctx, req, prog, 0, verifyEndPct)
	if plan != nil {
		res.GameDir = plan.layout.GameRoot
		res.Steps = plan.steps
		res.Files = plan.files
		res.SHASummary = plan.shaSummary
		res.ExecutionLayers = plan.execPlan.Layers
	}
	if err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		if afterErr := p.runAfterHooks(ctx, StageApply, &req, &res, hookEntries); afterErr != nil {
			return res, errors.Join(err, afterErr)
		}
		return res, err
	}

	if req.DryRun {
		if err := reportProgress(prog, 100, "apply dry-run complete"); err != nil {
			res.DurationMs = elapsedMillis(p.now(), start)
			return res, err
		}
		res.Success = true
		res.VerifiedCount = len(plan.files)
		res.DurationMs = elapsedMillis(p.now(), start)
		if afterErr := p.runAfterHooks(ctx, StageApply, &req, &res, hookEntries); afterErr != nil {
			res.Success = false
			return res, afterErr
		}
		return res, nil
	}

	resolver := p.resolverFor()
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
	noSHA := isOptionTrue(req.Options, "noSha")
	workers := p.concurrencyFor(req)

	failWithRollback := func(cause error) (Result, error) {
		if tx.hasAnyState() {
			if rbErr := tx.rollbackNewChanges(ctx, p.verifier); rbErr != nil {
				res.DurationMs = elapsedMillis(p.now(), start)
				return res, errors.Join(cause, fmt.Errorf("automatic rollback failed: %w", rbErr))
			}
			res.AutoRolledBack = true
		}
		res.DurationMs = elapsedMillis(p.now(), start)
		if afterErr := p.runAfterHooks(ctx, StageApply, &req, &res, hookEntries); afterErr != nil {
			return res, errors.Join(cause, afterErr)
		}
		return res, cause
	}

	// Index verified actions by layer for bounded concurrent execution per layer.
	layerGroups := make([][]verifiedAction, len(plan.execPlan.Layers))
	for _, va := range plan.actions {
		layerGroups[va.layerIdx] = append(layerGroups[va.layerIdx], va)
	}

	totalActions := len(plan.actions)
	var appliedCount atomic.Int64

	type applySlotResult struct {
		step       StepResult
		file       contract.FileChangeDetail
		outcome    ActionOutcome
		targetPath string
		backup     *BackupTicket
		action     contract.ManifestAction
		handlerID  string
		err        error
	}

	for _, layerItems := range layerGroups {
		if len(layerItems) == 0 {
			continue
		}
		slotResults := make([]applySlotResult, len(layerItems))

		// Partition same-layer actions by TargetPath so distinct target files run concurrently
		// while multiple actions targeting the exact same file execute sequentially in order.
		type fileBucket struct {
			indices []int
		}
		var buckets []fileBucket
		bucketByTarget := make(map[string]int, len(layerItems))
		for idx, item := range layerItems {
			key := strings.ToLower(filepath.Clean(item.actCtx.TargetPath))
			if bIdx, ok := bucketByTarget[key]; ok {
				buckets[bIdx].indices = append(buckets[bIdx].indices, idx)
			} else {
				bucketByTarget[key] = len(buckets)
				buckets = append(buckets, fileBucket{indices: []int{idx}})
			}
		}

		layerCtx, cancelLayer := context.WithCancel(ctx)
		wCount := workers
		if wCount > len(buckets) {
			wCount = len(buckets)
		}
		bucketCh := make(chan fileBucket, len(buckets))
		for _, b := range buckets {
			bucketCh <- b
		}
		close(bucketCh)

		var wg sync.WaitGroup
		for w := 0; w < wCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for b := range bucketCh {
					for _, slotIdx := range b.indices {
						if err := layerCtx.Err(); err != nil {
							slotResults[slotIdx].err = err
							continue
						}
						item := layerItems[slotIdx]
						actCtx := item.actCtx
						actCtx.DryRun = false
						actCtx.Concurrency = workers
						var preparedBackup *BackupTicket
						actCtx.PrepareBackup = func(actionID, targetPath, sidecarSuffix string) (BackupTicket, error) {
							entry, sidecarTarget, prepErr := tx.prepareFileMutation(layerCtx, p.verifier, actionID, item.handler.ID(), targetPath, sidecarSuffix)
							if prepErr != nil {
								return BackupTicket{}, prepErr
							}
							ticket := BackupTicket{
								RelativePath:   entry.RelativePath,
								BackupRelPath:  entry.BackupRelPath,
								SidecarAbsPath: sidecarTarget,
								SidecarRelPath: entry.SidecarRelPath,
								OriginalSHA256: entry.OriginalSHA256,
							}
							preparedBackup = &ticket
							return ticket, nil
						}

						outcome, applyErr := item.handler.ApplyAction(layerCtx, actCtx)
						if applyErr != nil {
							slotResults[slotIdx] = applySlotResult{
								action:     item.action,
								handlerID:  item.handler.ID(),
								targetPath: actCtx.TargetPath,
								backup:     preparedBackup,
								err:        wrapPatchError(applyErr),
							}
							cancelLayer()
							return
						}

						slotResults[slotIdx] = applySlotResult{
							action:     item.action,
							handlerID:  item.handler.ID(),
							targetPath: actCtx.TargetPath,
							backup:     preparedBackup,
							outcome:    outcome,
							step: StepResult{
								ActionID: item.action.ID,
								Target:   item.action.Target,
								Status:   outcome.StepStatus,
								Detail:   outcome.StepDetail,
							},
							file: contract.FileChangeDetail{
								ActionID:       item.action.ID,
								Path:           actCtx.RelativePath,
								Status:         outcome.FileStatus,
								OriginalSHA256: outcome.OriginalSHA256,
								NewSHA256:      outcome.NewSHA256,
								BackupPath:     outcome.BackupRelPath,
								Detail:         outcome.StepDetail,
							},
						}

						done := int(appliedCount.Add(1))
						if prog != nil && totalActions > 0 {
							pct := 40 + (done*50)/totalActions
							if pErr := prog.Report(pct, fmt.Sprintf("apply %d/%d", done, totalActions)); pErr != nil {
								slotResults[slotIdx].err = pErr
								cancelLayer()
								return
							}
						}
					}
				}
			}()
		}
		wg.Wait()
		cancelLayer()

		// Record any created backups even on failure so failWithRollback cleans up everything,
		// and preserve deterministic slot ordering.
		var layerErr error
		for _, sr := range slotResults {
			if sr.err != nil {
				if layerErr == nil || (errors.Is(layerErr, context.Canceled) && !errors.Is(sr.err, context.Canceled)) {
					layerErr = sr.err
				}
				continue
			}
			if sr.outcome.Changed && sr.backup != nil {
				tx.recordMutated(sr.targetPath, RollbackEntry{
					ActionID:       sr.action.ID,
					HandlerID:      sr.handlerID,
					RelativePath:   sr.backup.RelativePath,
					BackupRelPath:  sr.backup.BackupRelPath,
					SidecarRelPath: sr.backup.SidecarRelPath,
					SidecarCreated: sr.outcome.SidecarCreated,
					OriginalSHA256: sr.outcome.OriginalSHA256,
					PatchedSHA256:  sr.outcome.NewSHA256,
					ExistedBefore:  true,
				})
				res.ChangedCount++
			}
			res.Steps = append(res.Steps, sr.step)
			res.Files = append(res.Files, sr.file)

			if sr.outcome.SHASyncResult != nil {
				shaUpdatedTargets = append(shaUpdatedTargets, sr.outcome.SHASyncResult.UpdatedEntries...)
				res.SHASummary = &contract.SHASummary{
					ManifestPath:   sr.outcome.SHASyncResult.ManifestPath,
					Synced:         sr.outcome.SHASyncResult.Updated,
					TotalEntries:   sr.outcome.SHASyncResult.TotalEntries,
					UpdatedEntries: sr.outcome.SHASyncResult.UpdatedEntries,
					SkippedMissing: sr.outcome.SHASyncResult.SkippedMissing,
				}
			}
			if sr.outcome.QueueSHASync && sr.action.SyncSHAManifest && !noSHA {
				pendingSHASync = append(pendingSHASync, shaSyncTarget{
					baseName:   filepath.Base(sr.targetPath),
					targetPath: sr.targetPath,
				})
			}
		}
		if layerErr != nil {
			return failWithRollback(layerErr)
		}
	}

	if len(pendingSHASync) > 0 && plan.layout.HasSHAManifest {
		if err := reportProgress(prog, 92, "sync _sha.txt"); err != nil {
			return failWithRollback(err)
		}
		shaPath := plan.layout.SHAManifestPath
		entry, prevSidecar, prepErr := tx.prepareFileMutation(ctx, p.verifier, "sha-manifest-sync", "", shaPath, ".prev")
		if prepErr != nil {
			return failWithRollback(prepErr)
		}
		preSHA := entry.OriginalSHA256
		shaChanged := false
		sidecarCreated := false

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
			entry.PatchedSHA256 = postSHA
			entry.SidecarCreated = sidecarCreated
			tx.recordMutated(shaPath, entry)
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

	if tx.hasNewEntries() {
		mergedMeta := tx.buildMergedMetadata(hasExistingMeta)
		if err := writeRollbackMetadataAtomic(metaPath, mergedMeta); err != nil {
			return failWithRollback(err)
		}
		res.BackupDir = rollbackDir
	} else if hasExistingMeta {
		res.BackupDir = rollbackDir
	}

	if err := reportProgress(prog, 100, "apply complete"); err != nil {
		return failWithRollback(err)
	}

	res.Success = true
	res.DurationMs = elapsedMillis(p.now(), start)
	if afterErr := p.runAfterHooks(ctx, StageApply, &req, &res, hookEntries); afterErr != nil {
		return failWithRollback(afterErr)
	}
	return res, nil
}

// Rollback restores modified files strictly in reverse topological execution order,
// delegating to registered ActionHandlers when available with safe atomic fallback.
func (p *CorePipeline) Rollback(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	start := p.now()
	res := p.newBaseResult(StageRollback, req)
	prog := p.progressFor(req)

	hookEntries, hookErr := collectOrderedHooks(ctx, p.reg, p.hooks)
	if hookErr != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, hookErr
	}
	if err := p.runBeforeHooks(ctx, StageRollback, &req, &res, hookEntries); err != nil {
		res.DurationMs = elapsedMillis(p.now(), start)
		return res, err
	}

	finish := func(r Result, err error) (Result, error) {
		r.DurationMs = elapsedMillis(p.now(), start)
		if err != nil {
			r.Success = false
			if afterErr := p.runAfterHooks(ctx, StageRollback, &req, &r, hookEntries); afterErr != nil {
				return r, errors.Join(err, afterErr)
			}
			return r, err
		}
		r.Success = true
		if afterErr := p.runAfterHooks(ctx, StageRollback, &req, &r, hookEntries); afterErr != nil {
			r.Success = false
			return r, afterErr
		}
		return r, nil
	}

	if err := reportProgress(prog, 0, "rollback start"); err != nil {
		return finish(res, err)
	}

	if strings.TrimSpace(req.GameDir) == "" {
		return finish(res, fmt.Errorf("%w: game directory is required", ErrMissingGameAsset))
	}

	resolver := p.resolverFor()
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
		legacyRes, ok, legacyErr := p.tryLegacyOrigRollback(ctx, req, layout, &res, start)
		if ok || legacyErr != nil {
			if legacyErr == nil {
				if pErr := reportProgress(prog, 100, "rollback complete"); pErr != nil {
					return finish(legacyRes, pErr)
				}
			}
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
		if err := reportProgress(prog, 100, "rollback dry-run complete"); err != nil {
			return finish(res, err)
		}
		return finish(res, nil)
	}

	totalEntries := len(meta.Entries)
	restoredIdx := 0
	for i := len(meta.Entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return finish(res, err)
		}
		entry := meta.Entries[i]

		targetPath, safeRel, sbErr := p.sandbox.ValidateTargetPath(layout.GameRoot, entry.RelativePath)
		if sbErr != nil {
			return finish(res, wrapSandboxError(sbErr))
		}

		var bakFile string
		if entry.BackupRelPath != "" {
			safeBakRel, valBakErr := storage.ValidateRelativePath(entry.BackupRelPath)
			if valBakErr != nil {
				return finish(res, fmt.Errorf("invalid backup relative path %q: %w", entry.BackupRelPath, valBakErr))
			}
			bakFile = filepath.Join(metaDir, filepath.FromSlash(safeBakRel))
		}

		var sidecarAbs string
		if entry.SidecarCreated && entry.SidecarRelPath != "" {
			resolvedSidecar, _, scErr := p.sandbox.ValidateTargetPath(layout.GameRoot, entry.SidecarRelPath)
			if scErr != nil {
				return finish(res, wrapSandboxError(scErr))
			}
			sidecarAbs = resolvedSidecar
		}

		rbCtx := RollbackContext{
			Layout:      layout,
			Resolver:    resolver,
			Verifier:    p.verifier,
			Entry:       entry,
			TargetPath:  targetPath,
			BackupPath:  bakFile,
			SidecarPath: sidecarAbs,
			DryRun:      req.DryRun,
		}

		var outcome ActionOutcome
		var rbErr error
		if handler := p.lookupHandlerByID(ctx, entry.HandlerID); handler != nil {
			outcome, rbErr = handler.RollbackAction(ctx, rbCtx)
		} else {
			outcome, rbErr = DefaultRollbackAction(ctx, rbCtx)
		}
		if rbErr != nil {
			return finish(res, rbErr)
		}

		res.RestoredCount++
		res.Steps = append(res.Steps, StepResult{
			ActionID: entry.ActionID,
			Target:   safeRel,
			Status:   outcome.StepStatus,
			Detail:   outcome.StepDetail,
		})
		res.Files = append(res.Files, contract.FileChangeDetail{
			ActionID:       entry.ActionID,
			Path:           safeRel,
			Status:         outcome.FileStatus,
			OriginalSHA256: entry.OriginalSHA256,
			NewSHA256:      outcome.NewSHA256,
			BackupPath:     entry.BackupRelPath,
			Detail:         outcome.StepDetail,
		})

		restoredIdx++
		if prog != nil && totalEntries > 0 {
			pct := (restoredIdx * 95) / totalEntries
			if pErr := prog.Report(pct, fmt.Sprintf("rollback %d/%d", restoredIdx, totalEntries)); pErr != nil {
				return finish(res, pErr)
			}
		}
	}

	if err := cleanupRollbackDir(layout.GameRoot, metaDir, meta.CreatedDirs); err != nil {
		return finish(res, err)
	}
	if err := reportProgress(prog, 100, "rollback complete"); err != nil {
		return finish(res, err)
	}
	return finish(res, nil)
}

// DefaultRollbackAction performs atomic backup restoration, SHA-256 verification, and
// sidecar/new-file cleanup for rollback entries.
func DefaultRollbackAction(_ context.Context, rbCtx RollbackContext) (ActionOutcome, error) {
	entry := rbCtx.Entry
	if entry.IsNewFile || !entry.ExistedBefore {
		if rmErr := os.Remove(rbCtx.TargetPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return ActionOutcome{}, fmt.Errorf("remove added file %q: %w", rbCtx.TargetPath, rmErr)
		}
		return ActionOutcome{
			StepStatus: "removed",
			StepDetail: "removed newly created file",
			FileStatus: "removed",
			Restored:   true,
		}, nil
	}

	if rbCtx.BackupPath == "" {
		return ActionOutcome{}, fmt.Errorf("%w: backup path missing for %q", ErrBackupNotFound, entry.RelativePath)
	}
	if _, statErr := os.Stat(rbCtx.BackupPath); statErr != nil && errors.Is(statErr, os.ErrNotExist) {
		return ActionOutcome{}, fmt.Errorf("%w: backup file missing at %q", ErrBackupNotFound, rbCtx.BackupPath)
	}

	_, restoredSHA, copyErr := storage.CopyFileAtomic(rbCtx.BackupPath, rbCtx.TargetPath, 0)
	if copyErr != nil {
		return ActionOutcome{}, fmt.Errorf("restore %q from backup: %w", rbCtx.TargetPath, copyErr)
	}
	if entry.OriginalSHA256 != "" && !strings.EqualFold(restoredSHA, entry.OriginalSHA256) {
		return ActionOutcome{}, fmt.Errorf("%w: restored SHA-256 mismatch for %q: expected %s, got %s", ErrSecurityVerification, entry.RelativePath, entry.OriginalSHA256, restoredSHA)
	}
	if entry.SidecarCreated && rbCtx.SidecarPath != "" {
		if rmErr := os.Remove(rbCtx.SidecarPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return ActionOutcome{}, fmt.Errorf("remove sidecar backup %q: %w", rbCtx.SidecarPath, rmErr)
		}
	}
	return ActionOutcome{
		StepStatus: "restored",
		StepDetail: "restored and verified original SHA-256",
		FileStatus: "restored",
		NewSHA256:  restoredSHA,
		Restored:   true,
	}, nil
}

func (p *CorePipeline) buildVerifiedPlan(
	ctx context.Context,
	req Request,
	prog *perf.ProgressReporter,
	progStart, progEnd int,
) (*verifiedPlan, error) {
	errs, _ := manifest.ValidateManifest(&req.Manifest, manifest.DefaultValidationOptions())
	if len(errs) > 0 {
		return nil, fmt.Errorf("manifest validation failed: %s", strings.Join(errs, "; "))
	}

	execPlan, err := manifest.ResolveExecutionOrder(req.Manifest.Actions)
	if err != nil {
		return nil, err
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

	resolver := p.resolverFor()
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
		layout:   layout,
		execPlan: execPlan,
		actions:  make([]verifiedAction, 0, len(execPlan.Ordered)),
		steps:    make([]StepResult, 0, len(execPlan.Ordered)),
		files:    make([]contract.FileChangeDetail, 0, len(execPlan.Ordered)),
	}

	globalForceSkip := isOptionTrue(req.Options, "forceSkipSha")
	noSHA := isOptionTrue(req.Options, "noSha")
	sidecarSuffix := strings.TrimSpace(req.Manifest.Rollback.BackupSuffix)
	if sidecarSuffix == "" {
		sidecarSuffix = ".orig"
	}
	workers := p.concurrencyFor(req)

	type verifySlot struct {
		va   verifiedAction
		step StepResult
		file contract.FileChangeDetail
		sha  *contract.SHASummary
		err  error
	}

	total := len(execPlan.Ordered)
	var doneCount atomic.Int64

	for layerIdx, layer := range execPlan.Layers {
		if len(layer.Actions) == 0 {
			continue
		}
		slots := make([]verifySlot, len(layer.Actions))
		layerCtx, cancelLayer := context.WithCancel(ctx)
		wCount := workers
		if wCount > len(layer.Actions) {
			wCount = len(layer.Actions)
		}
		jobCh := make(chan int, len(layer.Actions))
		for i := range layer.Actions {
			jobCh <- i
		}
		close(jobCh)

		var wg sync.WaitGroup
		for w := 0; w < wCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					if err := layerCtx.Err(); err != nil {
						slots[idx].err = err
						continue
					}
					act := layer.Actions[idx]
					handler, hErr := p.resolveActionHandler(layerCtx, act.Type)
					if hErr != nil {
						slots[idx].err = hErr
						cancelLayer()
						return
					}

					targetPath, relPath, resolveErr := p.resolveSandboxedTarget(layout, act.Target)
					if resolveErr != nil {
						slots[idx].err = resolveErr
						cancelLayer()
						return
					}
					curSHA, hashErr := p.verifier.ComputeFile(layerCtx, targetPath)
					if hashErr != nil {
						slots[idx].err = hashErr
						cancelLayer()
						return
					}

					forceSkip := globalForceSkip || strings.EqualFold(strings.TrimSpace(act.Params["forceSkipSha"]), "true")
					actCtx := ActionContext{
						Layout:        layout,
						Resolver:      resolver,
						Sandbox:       p.sandbox,
						Verifier:      p.verifier,
						Action:        act,
						TargetPath:    targetPath,
						RelativePath:  relPath,
						CurrentSHA256: curSHA,
						ForceSkipSHA:  forceSkip,
						NoSHA:         noSHA,
						SidecarSuffix: sidecarSuffix,
						Concurrency:   workers,
						Progress:      prog,
						Options:       req.Options,
						DryRun:        true,
					}

					outcome, verifyErr := handler.VerifyAction(layerCtx, actCtx)
					if verifyErr != nil {
						slots[idx].err = verifyErr
						cancelLayer()
						return
					}

					var shaSum *contract.SHASummary
					if outcome.SHASyncResult != nil {
						shaSum = &contract.SHASummary{
							ManifestPath:   outcome.SHASyncResult.ManifestPath,
							Synced:         false,
							TotalEntries:   outcome.SHASyncResult.TotalEntries,
							UpdatedEntries: []string{},
							SkippedMissing: outcome.SHASyncResult.SkippedMissing,
						}
					}

					slots[idx] = verifySlot{
						va: verifiedAction{
							layerIdx: layerIdx,
							action:   act,
							handler:  handler,
							actCtx:   actCtx,
							outcome:  outcome,
						},
						step: StepResult{
							ActionID: act.ID,
							Target:   act.Target,
							Status:   outcome.StepStatus,
							Detail:   outcome.StepDetail,
						},
						file: contract.FileChangeDetail{
							ActionID:       act.ID,
							Path:           relPath,
							Status:         outcome.FileStatus,
							OriginalSHA256: outcome.OriginalSHA256,
							Detail:         outcome.StepDetail,
						},
						sha: shaSum,
					}

					done := int(doneCount.Add(1))
					if prog != nil && total > 0 && progEnd > progStart {
						pct := progStart + (done*(progEnd-progStart))/total
						if pErr := prog.Report(pct, fmt.Sprintf("verify %d/%d", done, total)); pErr != nil {
							slots[idx].err = pErr
							cancelLayer()
							return
						}
					}
				}
			}()
		}
		wg.Wait()
		cancelLayer()

		var layerErr error
		for _, s := range slots {
			if s.err != nil {
				if layerErr == nil || (errors.Is(layerErr, context.Canceled) && !errors.Is(s.err, context.Canceled)) {
					layerErr = s.err
				}
				continue
			}
			plan.actions = append(plan.actions, s.va)
			plan.steps = append(plan.steps, s.step)
			plan.files = append(plan.files, s.file)
			if s.sha != nil {
				plan.shaSummary = s.sha
			}
		}
		if layerErr != nil {
			return plan, layerErr
		}
	}

	if plan.shaSummary == nil && layout.HasSHAManifest {
		shaRes, valErr := compat.ValidateSHAManifestWithOptions(ctx, layout.DataDir, layout.SHAManifestPath, compat.SHAOptions{
			Concurrency: workers,
		})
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

func (p *CorePipeline) concurrencyFor(req Request) int {
	if raw := strings.TrimSpace(optionVal(req.Options, "concurrency")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			return v
		}
	}
	if p.concurrency > 0 {
		return p.concurrency
	}
	return 1
}

func (p *CorePipeline) progressFor(req Request) *perf.ProgressReporter {
	if p.progress != nil {
		return p.progress
	}
	if isOptionTrue(req.Options, "progress") && p.logWriter != nil {
		return perf.NewProgressReporter(p.logWriter, 0)
	}
	return nil
}

func reportProgress(prog *perf.ProgressReporter, pct int, detail string) error {
	if prog == nil {
		return nil
	}
	return prog.Report(pct, detail)
}

func (p *CorePipeline) resolveSandboxedTarget(layout storage.GameLayout, actionTarget string) (resolvedPath, relPath string, err error) {
	if _, err := storage.ValidateRelativePath(actionTarget); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSandboxViolation, err)
	}
	if layout.DirectTarget != "" && storage.MatchManifestEntry(actionTarget, filepath.Base(layout.DirectTarget)) {
		directRel, relErr := relativeToRoot(layout.GameRoot, layout.DirectTarget)
		if relErr != nil {
			return "", "", fmt.Errorf("%w: %v", ErrSandboxViolation, relErr)
		}
		resolved, rel, sbErr := p.sandbox.ValidateTargetPath(layout.GameRoot, directRel)
		if sbErr != nil {
			return "", "", wrapSandboxError(sbErr)
		}
		return resolved, rel, nil
	}

	resolved, rel, sbErr := p.sandbox.ValidateTargetPath(layout.GameRoot, actionTarget)
	if sbErr != nil {
		return "", "", wrapSandboxError(sbErr)
	}
	if _, statErr := os.Stat(resolved); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return "", "", fmt.Errorf("%w: target %q under %q", ErrMissingGameAsset, rel, layout.GameRoot)
		}
		return "", "", fmt.Errorf("stat target %q: %w", resolved, statErr)
	}
	return resolved, rel, nil
}

func (p *CorePipeline) resolveActionHandler(ctx context.Context, actionType string) (ActionHandler, error) {
	if p.reg == nil {
		return nil, fmt.Errorf("%w: registry is not configured for action %q", ErrModuleUnavailable, actionType)
	}
	caps, err := p.reg.ResolveAll(ctx, CapabilityTypeActionHandler)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrModuleUnavailable, err)
	}
	for _, c := range caps {
		handler, ok := c.(ActionHandler)
		if !ok {
			continue
		}
		for _, supported := range handler.ActionTypes() {
			if strings.EqualFold(strings.TrimSpace(supported), strings.TrimSpace(actionType)) {
				return handler, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: no enabled module registered for action type %q", ErrModuleUnavailable, actionType)
}

func (p *CorePipeline) lookupHandlerByID(ctx context.Context, handlerID string) ActionHandler {
	if p.reg == nil || strings.TrimSpace(handlerID) == "" {
		return nil
	}
	if !p.reg.IsEnabled(handlerID) {
		return nil
	}
	capMod, ok := p.reg.Get(handlerID)
	if !ok || capMod == nil {
		return nil
	}
	avail, err := capMod.IsAvailable(ctx)
	if err != nil || !avail {
		return nil
	}
	handler, ok := capMod.(ActionHandler)
	if !ok {
		return nil
	}
	return handler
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
		Warnings:     []string{},
	}
}

func (p *CorePipeline) resolverFor() *storage.PathResolver {
	if p.resolver != nil {
		return p.resolver
	}
	return storage.NewPathResolver(storage.ResolverConfig{})
}

func (p *CorePipeline) runBeforeHooks(ctx context.Context, stage Stage, req *Request, res *Result, entries []resolvedHookEntry) error {
	for _, entry := range entries {
		err := entry.hook.BeforeStage(ctx, stage, req)
		if err != nil {
			if entry.blocking {
				return fmt.Errorf("%w: hook %q before %s: %v", ErrHookBlocked, entry.hook.HookID(), stage, err)
			}
			p.recordHookWarning(res, entry.hook.HookID(), "before", stage, err)
		}
	}
	return nil
}

func (p *CorePipeline) runAfterHooks(ctx context.Context, stage Stage, req *Request, res *Result, entries []resolvedHookEntry) error {
	for _, entry := range entries {
		err := entry.hook.AfterStage(ctx, stage, req, res)
		if err != nil {
			if entry.blocking {
				return fmt.Errorf("%w: hook %q after %s: %v", ErrHookBlocked, entry.hook.HookID(), stage, err)
			}
			p.recordHookWarning(res, entry.hook.HookID(), "after", stage, err)
		}
	}
	return nil
}

func (p *CorePipeline) recordHookWarning(res *Result, hookID, phase string, stage Stage, err error) {
	msg := fmt.Sprintf("non-blocking hook %q (%s %s) warning: %v", hookID, phase, stage, err)
	if res != nil {
		res.Warnings = append(res.Warnings, msg)
	}
	if p.logWriter != nil {
		if _, wErr := fmt.Fprintf(p.logWriter, "[WARN] %s\n", msg); wErr != nil {
			return
		}
	}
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

	execPlan, err := manifest.ResolveExecutionOrder(req.Manifest.Actions)
	ordered := req.Manifest.Actions
	if err == nil && len(execPlan.Ordered) > 0 {
		ordered = execPlan.Ordered
	}

	type legacyTarget struct {
		actionID   string
		relPath    string
		targetPath string
		bakPath    string
	}
	if err := validateBackupSuffix(suffix); err != nil {
		return *res, false, err
	}
	var targets []legacyTarget
	for _, act := range ordered {
		targetPath, relPath, err := p.resolveSandboxedTarget(layout, act.Target)
		if err != nil {
			continue
		}
		bakPath, _, bakErr := p.sandbox.ValidateTargetPath(layout.GameRoot, relPath+suffix)
		if bakErr != nil {
			return *res, false, fmt.Errorf("%w: invalid rollback backup path for %q: %v", ErrSandboxViolation, act.Target, bakErr)
		}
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
	mu             sync.Mutex
	gameRoot       string
	rollbackDir    string
	manifest       contract.PatchManifest
	existingMeta   *rollbackMetadata
	now            time.Time
	newEntries     []RollbackEntry
	prepared       []RollbackEntry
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

func (tx *applyTx) hasAnyState() bool {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return len(tx.mutatedTargets) > 0 || len(tx.newEntries) > 0 || len(tx.prepared) > 0 || len(tx.createdDirs) > 0
}

func (tx *applyTx) hasNewEntries() bool {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return len(tx.newEntries) > 0
}

func (tx *applyTx) ensureDirTrackedLocked(dir string) error {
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

func (tx *applyTx) hasExistingEntryLocked(relPath string) (RollbackEntry, bool) {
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
	for _, e := range tx.prepared {
		if e.RelativePath == relPath {
			return e, true
		}
	}
	return RollbackEntry{}, false
}

func (tx *applyTx) prepareFileMutation(
	ctx context.Context,
	verifier compat.Verifier,
	actionID, handlerID, targetPath, sidecarSuffix string,
) (entry RollbackEntry, sidecarPath string, err error) {
	relPath, err := relativeToRoot(tx.gameRoot, targetPath)
	if err != nil {
		return RollbackEntry{}, "", err
	}
	if sidecarSuffix != "" {
		if err := validateBackupSuffix(sidecarSuffix); err != nil {
			return RollbackEntry{}, "", err
		}
		sidecarPath = targetPath + sidecarSuffix
		if _, relErr := relativeToRoot(tx.gameRoot, sidecarPath); relErr != nil {
			return RollbackEntry{}, "", fmt.Errorf("%w: sidecar backup path escapes game root: %v", ErrSandboxViolation, relErr)
		}
	}

	tx.mu.Lock()
	if existing, ok := tx.hasExistingEntryLocked(relPath); ok {
		tx.mu.Unlock()
		return existing, sidecarPath, nil
	}
	tx.mu.Unlock()

	origSHA, err := verifier.ComputeFile(ctx, targetPath)
	if err != nil {
		return RollbackEntry{}, "", err
	}

	backupRel := filepath.ToSlash(filepath.Join("files", filepath.FromSlash(relPath)+".bak"))
	backupAbs := filepath.Join(tx.rollbackDir, filepath.FromSlash(backupRel))

	tx.mu.Lock()
	defer tx.mu.Unlock()
	if existing, ok := tx.hasExistingEntryLocked(relPath); ok {
		return existing, sidecarPath, nil
	}
	if err := tx.ensureDirTrackedLocked(filepath.Dir(backupAbs)); err != nil {
		return RollbackEntry{}, "", err
	}
	if _, _, err := storage.CopyFileAtomic(targetPath, backupAbs, 0); err != nil {
		return RollbackEntry{}, "", fmt.Errorf("backup %q: %w", relPath, err)
	}

	sidecarRel := ""
	if sidecarPath != "" {
		if sr, sErr := relativeToRoot(tx.gameRoot, sidecarPath); sErr == nil {
			sidecarRel = sr
		}
	}

	entry = RollbackEntry{
		ActionID:       actionID,
		HandlerID:      handlerID,
		RelativePath:   relPath,
		BackupRelPath:  backupRel,
		SidecarRelPath: sidecarRel,
		OriginalSHA256: origSHA,
		ExistedBefore:  true,
	}
	tx.prepared = append(tx.prepared, entry)
	return entry, sidecarPath, nil
}

func (tx *applyTx) recordMutated(targetPath string, entry RollbackEntry) {
	tx.mu.Lock()
	defer tx.mu.Unlock()

	tx.mutatedTargets[targetPath] = true

	for i := range tx.newEntries {
		if tx.newEntries[i].RelativePath == entry.RelativePath {
			tx.newEntries[i].PatchedSHA256 = entry.PatchedSHA256
			if entry.SidecarCreated {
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

func (tx *applyTx) rollbackNewChanges(_ context.Context, _ compat.Verifier) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()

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
	} else {
		for _, p := range tx.prepared {
			if p.BackupRelPath == "" {
				continue
			}
			bakAbs := filepath.Join(tx.rollbackDir, filepath.FromSlash(p.BackupRelPath))
			if rmErr := os.Remove(bakAbs); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return fmt.Errorf("remove prepared backup %q during auto-rollback: %w", bakAbs, rmErr)
			}
		}
	}
	return nil
}

func (tx *applyTx) buildMergedMetadata(hasExisting bool) rollbackMetadata {
	tx.mu.Lock()
	defer tx.mu.Unlock()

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

func wrapPatchError(err error) error {
	if errors.Is(err, storage.ErrCircuitBreaker) {
		return fmt.Errorf("%w: %v", ErrSecurityVerification, err)
	}
	return err
}

func wrapSandboxError(err error) error {
	if errors.Is(err, storage.ErrSandboxTraversal) ||
		errors.Is(err, storage.ErrSandboxSymlinkEscape) ||
		errors.Is(err, storage.ErrSandboxProtectedPath) {
		return fmt.Errorf("%w: %v", ErrSandboxViolation, err)
	}
	return err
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

func validateBackupSuffix(suffix string) error {
	if suffix == "" {
		return nil
	}
	if strings.ContainsAny(suffix, "/\\\x00") || strings.Contains(suffix, "..") {
		return fmt.Errorf("%w: backup suffix %q must not contain path separators or '..'", ErrSandboxViolation, suffix)
	}
	return nil
}

func elapsedMillis(end, start time.Time) int64 {
	ms := end.Sub(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}
