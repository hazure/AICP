package patcher

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hazure/aicp/internal/storage"
)

const DefaultUnmosaicMethod = "FnDrawMosaic"

// UnmosaicOptions controls MethodDef matching and IL stub emission.
type UnmosaicOptions struct {
	MethodName string
	TypeFilter string
	ForceMode  string
}

// UnmosaicScan holds all located MethodDef patch plans for an assembly.
type UnmosaicScan struct {
	Plans        []MethodPatchPlan
	PendingCount int
}

// PendingRegions returns the sorted non-overlapping PatchRegions for pending methods.
func (s UnmosaicScan) PendingRegions() []storage.PatchRegion {
	regions := make([]storage.PatchRegion, 0, s.PendingCount)
	for _, p := range s.Plans {
		if p.IsAlreadyPatched {
			continue
		}
		regions = append(regions, storage.PatchRegion{
			Offset:      p.Method.FileOffset,
			Expected:    p.ExpectedOrig,
			Replacement: p.PatchBytes,
		})
	}
	return regions
}

// ScanUnmosaicFile parses an assembly from disk and generates zero-shift method patch plans.
func ScanUnmosaicFile(ctx context.Context, path string, opts UnmosaicOptions) (scan UnmosaicScan, err error) {
	if err := ctx.Err(); err != nil {
		return UnmosaicScan{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return UnmosaicScan{}, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %q: %w", path, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return UnmosaicScan{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return UnmosaicScan{}, fmt.Errorf("target %q is not a regular file", path)
	}
	return ScanUnmosaicReader(ctx, f, info.Size(), opts)
}

// ScanUnmosaicReader parses PE/CLI metadata from r and generates Tiny/Fat CIL stub patch plans.
func ScanUnmosaicReader(ctx context.Context, r io.ReaderAt, size int64, opts UnmosaicOptions) (UnmosaicScan, error) {
	if err := ctx.Err(); err != nil {
		return UnmosaicScan{}, err
	}
	methodName, typeFilter := normalizeMethodSpec(opts.MethodName, opts.TypeFilter)
	forceMode := strings.TrimSpace(opts.ForceMode)
	if forceMode == "" {
		forceMode = "auto"
	}

	meta, err := ParseCLIMetadata(r, size)
	if err != nil {
		return UnmosaicScan{}, err
	}
	methods, blobHeap, err := LocateMethodDefs(r, size, meta, methodName, typeFilter)
	if err != nil {
		return UnmosaicScan{}, err
	}

	plans := make([]MethodPatchPlan, 0, len(methods))
	pendingCount := 0
	for _, m := range methods {
		if err := ctx.Err(); err != nil {
			return UnmosaicScan{}, err
		}
		stub, reqStack, retLabel, err := DecodeReturnTypeStub(blobHeap, m.SigIdx, forceMode)
		if err != nil {
			return UnmosaicScan{}, err
		}
		plan, err := BuildMethodPatchPlan(r, size, m, stub, reqStack, retLabel)
		if err != nil {
			return UnmosaicScan{}, err
		}
		if !plan.IsAlreadyPatched {
			pendingCount++
		}
		plans = append(plans, plan)
	}
	return UnmosaicScan{Plans: plans, PendingCount: pendingCount}, nil
}

func normalizeMethodSpec(rawMethod, rawTypeFilter string) (methodName, typeFilter string) {
	methodName = strings.TrimSpace(rawMethod)
	typeFilter = strings.TrimSpace(rawTypeFilter)
	if methodName == "" {
		methodName = DefaultUnmosaicMethod
	}
	if strings.Contains(methodName, "::") {
		parts := strings.SplitN(methodName, "::", 2)
		if typeFilter == "" {
			typeFilter = strings.TrimSpace(parts[0])
		}
		if m := strings.TrimSpace(parts[1]); m != "" {
			methodName = m
		}
	}
	return methodName, typeFilter
}
