// Package perf provides zero-overhead buffer pooling and throttled stderr progress
// reporting tailored for Box64 + Wine I/O optimization and AICL UI progress integration.
package perf

import (
	"sync"
	"sync/atomic"
)

const (
	// DefaultBufferSize is the default 64 KiB streaming chunk size.
	DefaultBufferSize = 64 * 1024
	// MinBufferSize bounds configurable buffer pools to prevent excessive syscalls.
	MinBufferSize = 4 * 1024
	// MaxBufferSize bounds configurable buffer pools to keep memory spikes controlled on Android/Wine.
	MaxBufferSize = 4 * 1024 * 1024
)

// BufferPool reuses fixed-size byte slices via sync.Pool without interface boxing overhead.
type BufferPool struct {
	size int
	pool sync.Pool
}

// NewBufferPool creates a BufferPool producing slices of normalized size.
func NewBufferPool(size int) *BufferPool {
	sz := ClampBufferSize(size)
	bp := &BufferPool{size: sz}
	bp.pool.New = func() any {
		b := make([]byte, sz)
		return &b
	}
	return bp
}

// ClampBufferSize clamps size into [MinBufferSize, MaxBufferSize], defaulting to DefaultBufferSize.
func ClampBufferSize(size int) int {
	if size <= 0 {
		return DefaultBufferSize
	}
	if size < MinBufferSize {
		return MinBufferSize
	}
	if size > MaxBufferSize {
		return MaxBufferSize
	}
	return size
}

// Size returns the configured byte slice capacity managed by this pool.
func (p *BufferPool) Size() int {
	if p == nil {
		return DefaultBufferSize
	}
	return p.size
}

// Acquire checks out a pooled buffer pointer; callers must return it via Release.
func (p *BufferPool) Acquire() *[]byte {
	if p == nil {
		b := make([]byte, DefaultBufferSize)
		return &b
	}
	bp := p.pool.Get().(*[]byte)
	if cap(*bp) < p.size {
		b := make([]byte, p.size)
		return &b
	}
	*bp = (*bp)[:p.size]
	return bp
}

// Release returns a buffer pointer to the pool if its capacity matches the pool size.
func (p *BufferPool) Release(bp *[]byte) {
	if p == nil || bp == nil {
		return
	}
	if cap(*bp) < p.size {
		return
	}
	*bp = (*bp)[:p.size]
	p.pool.Put(bp)
}

var defaultPool atomic.Pointer[BufferPool]

func getOrCreateDefaultPool() *BufferPool {
	if p := defaultPool.Load(); p != nil {
		return p
	}
	fresh := NewBufferPool(DefaultBufferSize)
	if defaultPool.CompareAndSwap(nil, fresh) {
		return fresh
	}
	return defaultPool.Load()
}

// DefaultPool returns the lazily initialized global BufferPool (avoiding init() startup cost).
func DefaultPool() *BufferPool {
	return getOrCreateDefaultPool()
}

// ConfigureDefaultBufferSize replaces the global BufferPool chunk size if changed.
func ConfigureDefaultBufferSize(size int) *BufferPool {
	clamped := ClampBufferSize(size)
	if cur := defaultPool.Load(); cur != nil && cur.Size() == clamped {
		return cur
	}
	next := NewBufferPool(clamped)
	defaultPool.Store(next)
	return next
}
