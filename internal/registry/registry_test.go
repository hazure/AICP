package registry_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/hazure/aicp/internal/registry"
)

type testModule struct {
	id         string
	capType    string
	priority   int
	available  bool
	availErr   error
	regCount   int
	unregCount int
	metadata   map[string]string
}

func (m *testModule) ID() string                                { return m.id }
func (m *testModule) Name() string                              { return m.id }
func (m *testModule) Description() string                       { return "test capability" }
func (m *testModule) CapabilityType() string                    { return m.capType }
func (m *testModule) Priority() int                             { return m.priority }
func (m *testModule) IsAvailable(context.Context) (bool, error) { return m.available, m.availErr }
func (m *testModule) OnRegister(context.Context) error          { m.regCount++; return nil }
func (m *testModule) OnUnregister(context.Context) error        { m.unregCount++; return nil }
func (m *testModule) Metadata() map[string]string               { return m.metadata }

func TestDynamicJoinLeaveAndDegradation(t *testing.T) {
	ctx := context.Background()
	reg, err := registry.NewRegistry(registry.NewMemoryDisabledStore())
	if err != nil {
		t.Fatalf("NewRegistry failed: %v", err)
	}

	low := &testModule{id: "mod.low", capType: "patcher", priority: 10, available: true}
	high := &testModule{id: "mod.high", capType: "patcher", priority: 50, available: true}

	if err := reg.Register(ctx, low); err != nil {
		t.Fatalf("register low failed: %v", err)
	}
	if err := reg.Register(ctx, high); err != nil {
		t.Fatalf("register high failed: %v", err)
	}

	best, err := reg.Resolve(ctx, "patcher")
	if err != nil || best == nil || best.ID() != "mod.high" {
		t.Fatalf("expected mod.high, got %v (err=%v)", best, err)
	}

	// Disabling high degrades gracefully to low.
	if err := reg.SetEnabled("mod.high", false); err != nil {
		t.Fatalf("SetEnabled(false) failed: %v", err)
	}
	best, err = reg.Resolve(ctx, "patcher")
	if err != nil || best == nil || best.ID() != "mod.low" {
		t.Fatalf("expected degradation to mod.low, got %v (err=%v)", best, err)
	}

	// Re-enable high, then unregister it cleanly.
	if err := reg.SetEnabled("mod.high", true); err != nil {
		t.Fatalf("SetEnabled(true) failed: %v", err)
	}
	if err := reg.Unregister(ctx, "mod.high"); err != nil {
		t.Fatalf("Unregister failed: %v", err)
	}
	if high.unregCount != 1 {
		t.Fatalf("expected OnUnregister called once, got %d", high.unregCount)
	}

	best, err = reg.Resolve(ctx, "patcher")
	if err != nil || best == nil || best.ID() != "mod.low" {
		t.Fatalf("expected fallback to mod.low after unregister, got %v (err=%v)", best, err)
	}

	if err := reg.Unregister(ctx, "mod.missing"); !errors.Is(err, registry.ErrModuleNotFound) {
		t.Fatalf("expected ErrModuleNotFound, got %v", err)
	}
}

func TestFileDisabledStorePersistenceAndConcurrentStatuses(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "config", "disabled_modules.txt")
	store, err := registry.NewFileDisabledStore(storePath)
	if err != nil {
		t.Fatalf("NewFileDisabledStore failed: %v", err)
	}

	reg, err := registry.NewRegistry(store)
	if err != nil {
		t.Fatalf("NewRegistry failed: %v", err)
	}

	mod := &testModule{
		id:        "mod.probe",
		capType:   "verifier",
		priority:  20,
		available: true,
		metadata:  map[string]string{"stage": "R1"},
	}
	if err := reg.Register(ctx, mod); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if err := reg.SetEnabled("mod.probe", false); err != nil {
		t.Fatalf("SetEnabled failed: %v", err)
	}

	// Reload from disk to verify persistence.
	reloaded, err := registry.NewRegistry(store)
	if err != nil {
		t.Fatalf("reload NewRegistry failed: %v", err)
	}
	if reloaded.IsEnabled("mod.probe") {
		t.Fatalf("expected mod.probe to remain disabled after reload")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses := reg.Statuses(ctx, "")
			if len(statuses) != 1 || statuses[0].Enabled {
				t.Errorf("unexpected concurrent statuses: %+v", statuses)
			}
		}()
	}
	wg.Wait()
}
