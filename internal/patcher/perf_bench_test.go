package patcher_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hazure/aicp/internal/compat"
	"github.com/hazure/aicp/internal/contract"
	"github.com/hazure/aicp/internal/modules/builtin"
	"github.com/hazure/aicp/internal/modules/unmosaic"
	"github.com/hazure/aicp/internal/modules/unsafeassem"
	"github.com/hazure/aicp/internal/patcher"
	"github.com/hazure/aicp/internal/pecli"
	"github.com/hazure/aicp/internal/perf"
	"github.com/hazure/aicp/internal/registry"
)

func BenchmarkStreamHashUnpooled(b *testing.B) {
	payload := bytes.Repeat([]byte("AICP_BENCH_BLOCK_0123456789ABCDEF"), (4<<20)/33)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := bytes.NewReader(payload)
		h := sha256.New()
		buf := make([]byte, perf.DefaultBufferSize)
		if _, err := io.CopyBuffer(h, r, buf); err != nil {
			b.Fatal(err)
		}
		_ = h.Sum(nil)
	}
}

func BenchmarkStreamHashPooled(b *testing.B) {
	payload := bytes.Repeat([]byte("AICP_BENCH_BLOCK_0123456789ABCDEF"), (4<<20)/33)
	pool := perf.NewBufferPool(perf.DefaultBufferSize)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := bytes.NewReader(payload)
		h := sha256.New()
		bp := pool.Acquire()
		if _, err := io.CopyBuffer(h, r, *bp); err != nil {
			pool.Release(bp)
			b.Fatal(err)
		}
		pool.Release(bp)
		_ = h.Sum(nil)
	}
}

func BenchmarkPE32PlusParseAndUnmosaicScan(b *testing.B) {
	ctx := context.Background()
	dll := buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "FnDrawMosaic", MethodName: "FnDrawMosaic", HeaderKind: "None", ImplFlags: 0x0003},
		{Namespace: "nel", TypeName: "MosaicShower", MethodName: "FnDrawMosaic", RetElem: 0x02, HeaderKind: "Fat", ILBody: []byte{0x17, 0, 0, 0, 0, 0, 0, 0x2A}, FatFlags: 0x001B, FatMaxStack: 0},
	})
	b.SetBytes(int64(len(dll)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := bytes.NewReader(dll)
		if _, err := pecli.ParseCLIMetadata(r, int64(len(dll))); err != nil {
			b.Fatal(err)
		}
		if _, err := unmosaic.ScanReader(ctx, r, int64(len(dll)), unmosaic.Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSHARefreshSerialVsParallel(b *testing.B) {
	ctx := context.Background()
	dataDir := filepath.Join(b.TempDir(), "AliceInCradle_Data")
	managed := filepath.Join(dataDir, "Managed")
	saDir := filepath.Join(dataDir, "StreamingAssets")
	if err := os.MkdirAll(managed, 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(saDir, 0o755); err != nil {
		b.Fatal(err)
	}

	blob := bytes.Repeat([]byte{0xAB}, 512*1024) // 512 KiB per file x 24 files = 12 MiB
	const fileCount = 24
	var shaLines strings.Builder
	for i := 0; i < fileCount; i++ {
		name := fmt.Sprintf("lib_%02d.dll", i)
		if err := os.WriteFile(filepath.Join(managed, name), blob, 0o644); err != nil {
			b.Fatal(err)
		}
		shaLines.WriteString(fmt.Sprintf("Managed/%s\n%s\n", name, strings.Repeat("0", 64)))
	}
	shaPath := filepath.Join(saDir, "_sha.txt")

	for _, conc := range []int{1, runtime.NumCPU()} {
		b.Run(fmt.Sprintf("concurrency=%d", conc), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := os.WriteFile(shaPath, []byte(shaLines.String()), 0o644); err != nil {
					b.Fatal(err)
				}
				if _, err := compat.RefreshAllSHAWithOptions(ctx, dataDir, shaPath, false, compat.SHAOptions{Concurrency: conc}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCorePipelineConcurrentApplyAndRollback(b *testing.B) {
	ctx := context.Background()
	unsafeTemplate := buildSyntheticDotNetDLL(false, []synthMethodSpec{
		{Namespace: "XX", TypeName: "IN", MethodName: "Awake", RetElem: 0x01, HeaderKind: "Tiny", ILBody: buildUnsafeAssemBlock(0x70000001)},
	}, unsafeassem.DefaultSceneErrorString)
	mosaicTemplate := buildSyntheticDotNetDLL(true, []synthMethodSpec{
		{Namespace: "nel", TypeName: "MosaicShower", MethodName: "FnDrawMosaic", RetElem: 0x02, HeaderKind: "Fat", ILBody: []byte{0x17, 0, 0, 0, 0, 0, 0, 0x2A}, FatFlags: 0x001B, FatMaxStack: 0},
	})

	for _, conc := range []int{1, runtime.NumCPU()} {
		b.Run(fmt.Sprintf("concurrency=%d", conc), func(b *testing.B) {
			gameDir := filepath.Join(b.TempDir(), "Games", "0.30i-AliceInCradle")
			managed := filepath.Join(gameDir, "AliceInCradle_Data", "Managed")
			if err := os.MkdirAll(managed, 0o755); err != nil {
				b.Fatal(err)
			}
			const nTargets = 16
			actions := make([]contract.ManifestAction, 0, nTargets)
			for i := 0; i < nTargets; i++ {
				name := fmt.Sprintf("asm_%02d.dll", i)
				data := unsafeTemplate
				typ := unsafeassem.ActionType
				meth := "XX.IN::Awake"
				if i%2 == 1 {
					data = mosaicTemplate
					typ = "il_method_stub"
					meth = "FnDrawMosaic"
				}
				if err := os.WriteFile(filepath.Join(managed, name), data, 0o644); err != nil {
					b.Fatal(err)
				}
				actions = append(actions, contract.ManifestAction{
					ID:     fmt.Sprintf("act-%02d", i),
					Type:   typ,
					Target: "AliceInCradle_Data/Managed/" + name,
					Method: meth,
				})
			}

			reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
			if err != nil {
				b.Fatal(err)
			}
			if err := builtin.RegisterAll(ctx, reg, nil, nil, nil); err != nil {
				b.Fatal(err)
			}
			pipe := patcher.NewCorePipeline(patcher.CorePipelineOptions{
				Registry:    reg,
				Concurrency: conc,
			})
			m := sampleManifest("bench-apply")
			m.Actions = actions
			req := patcher.Request{GameDir: gameDir, Manifest: m}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := pipe.Apply(ctx, req); err != nil {
					b.Fatal(err)
				}
				if _, err := pipe.Rollback(ctx, req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
