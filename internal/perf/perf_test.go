package perf_test

import (
	"bytes"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hazure/aicp/internal/perf"
)

func TestBufferPoolReuseAndClamp(t *testing.T) {
	if got := perf.ClampBufferSize(0); got != perf.DefaultBufferSize {
		t.Fatalf("expected default %d, got %d", perf.DefaultBufferSize, got)
	}
	if got := perf.ClampBufferSize(128); got != perf.MinBufferSize {
		t.Fatalf("expected min %d, got %d", perf.MinBufferSize, got)
	}
	if got := perf.ClampBufferSize(64 << 20); got != perf.MaxBufferSize {
		t.Fatalf("expected max %d, got %d", perf.MaxBufferSize, got)
	}

	pool := perf.NewBufferPool(8192)
	bp := pool.Acquire()
	if len(*bp) != 8192 {
		t.Fatalf("expected 8192 bytes, got %d", len(*bp))
	}
	(*bp)[0] = 0xAA
	pool.Release(bp)

	bp2 := pool.Acquire()
	if len(*bp2) != 8192 {
		t.Fatalf("expected 8192 bytes after release, got %d", len(*bp2))
	}
	pool.Release(bp2)
}

func TestProgressReporterMonotonicConcurrent(t *testing.T) {
	var stderr bytes.Buffer
	rep := perf.NewProgressReporter(&stderr, 0)

	var wg sync.WaitGroup
	for i := 0; i <= 10; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			if err := rep.Report(v*10, "worker"); err != nil {
				t.Errorf("Report error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if err := rep.Report(100, "done"); err != nil {
		t.Fatalf("final Report error: %v", err)
	}

	lines := bytes.Split(bytes.TrimSpace(stderr.Bytes()), []byte("\n"))
	if len(lines) == 0 {
		t.Fatalf("expected progress output lines")
	}
	re := regexp.MustCompile(`^\[PROGRESS\]\s+(\d{1,3})%(?:\s+\([^)]+\))?$`)
	prev := -1
	for _, line := range lines {
		m := re.FindSubmatch(line)
		if m == nil {
			t.Fatalf("invalid progress line format: %q", string(line))
		}
		pct, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatalf("parse pct: %v", err)
		}
		if pct < prev || pct > 100 {
			t.Fatalf("non-monotonic percentage %d after %d", pct, prev)
		}
		prev = pct
	}
	if prev != 100 {
		t.Fatalf("expected final progress 100%%, got %d", prev)
	}

	// Ensure throttling still emits 0% and 100%.
	var throttled bytes.Buffer
	tRep := perf.NewProgressReporter(&throttled, time.Hour)
	for _, item := range []struct {
		pct int
		msg string
	}{
		{0, "start"},
		{2, "tiny"},
		{100, "end"},
	} {
		if err := tRep.Report(item.pct, item.msg); err != nil {
			t.Fatalf("throttled Report error: %v", err)
		}
	}
	if !bytes.Contains(throttled.Bytes(), []byte("[PROGRESS] 0%")) || !bytes.Contains(throttled.Bytes(), []byte("[PROGRESS] 100%")) {
		t.Fatalf("expected 0%% and 100%% emitted under throttling, got %q", throttled.String())
	}
}
