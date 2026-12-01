package manifest

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/hazure/aicp/internal/contract"
)

var (
	// ErrDuplicateActionID indicates two actions in a manifest share the same ID.
	ErrDuplicateActionID = errors.New("duplicate manifest action id")
	// ErrMissingDependency indicates dependsOn/before/after references an unknown action ID.
	ErrMissingDependency = errors.New("missing manifest action dependency")
	// ErrCyclicDependency indicates a dependency cycle across manifest actions.
	ErrCyclicDependency = errors.New("cyclic manifest action dependency")
)

// ActionLayer groups dependency-free peer actions that belong to the same topological depth.
type ActionLayer struct {
	Level   int                       `json:"level"`
	Actions []contract.ManifestAction `json:"actions"`
}

// ExecutionPlan holds the deterministic topological execution order and concurrent-safe layers.
type ExecutionPlan struct {
	Ordered []contract.ManifestAction `json:"ordered"`
	Layers  []ActionLayer             `json:"layers"`
}

// ResolveExecutionOrder computes a deterministic layered topological order (Kahn's algorithm)
// from action `dependsOn`, `after`, and `before` declarations, detecting duplicates,
// missing references, and cycles.
func ResolveExecutionOrder(actions []contract.ManifestAction) (ExecutionPlan, error) {
	n := len(actions)
	if n == 0 {
		return ExecutionPlan{
			Ordered: []contract.ManifestAction{},
			Layers:  []ActionLayer{},
		}, nil
	}

	idToIdx := make(map[string]int, n)
	for i, act := range actions {
		id := strings.TrimSpace(act.ID)
		if id == "" {
			continue
		}
		if _, dup := idToIdx[id]; dup {
			return ExecutionPlan{}, fmt.Errorf("%w: %q", ErrDuplicateActionID, id)
		}
		idToIdx[id] = i
	}

	adj := make([]map[int]struct{}, n)
	inDeg := make([]int, n)
	for i := 0; i < n; i++ {
		adj[i] = make(map[int]struct{})
	}

	addEdge := func(from, to int, refDesc string) error {
		if from == to {
			return fmt.Errorf("%w: action %q cannot depend on itself (%s)", ErrCyclicDependency, actions[from].ID, refDesc)
		}
		if _, exists := adj[from][to]; !exists {
			adj[from][to] = struct{}{}
			inDeg[to]++
		}
		return nil
	}

	for i, act := range actions {
		for _, rawDep := range act.DependsOn {
			dep := strings.TrimSpace(rawDep)
			if dep == "" {
				continue
			}
			depIdx, ok := idToIdx[dep]
			if !ok {
				return ExecutionPlan{}, fmt.Errorf("%w: action %q dependsOn unknown %q", ErrMissingDependency, act.ID, dep)
			}
			if err := addEdge(depIdx, i, "dependsOn"); err != nil {
				return ExecutionPlan{}, err
			}
		}
		for _, rawAfter := range act.After {
			dep := strings.TrimSpace(rawAfter)
			if dep == "" {
				continue
			}
			depIdx, ok := idToIdx[dep]
			if !ok {
				return ExecutionPlan{}, fmt.Errorf("%w: action %q after references unknown %q", ErrMissingDependency, act.ID, dep)
			}
			if err := addEdge(depIdx, i, "after"); err != nil {
				return ExecutionPlan{}, err
			}
		}
		for _, rawBefore := range act.Before {
			target := strings.TrimSpace(rawBefore)
			if target == "" {
				continue
			}
			targetIdx, ok := idToIdx[target]
			if !ok {
				return ExecutionPlan{}, fmt.Errorf("%w: action %q before references unknown %q", ErrMissingDependency, act.ID, target)
			}
			if err := addEdge(i, targetIdx, "before"); err != nil {
				return ExecutionPlan{}, err
			}
		}
	}

	var current []int
	for i := 0; i < n; i++ {
		if inDeg[i] == 0 {
			current = append(current, i)
		}
	}

	ordered := make([]contract.ManifestAction, 0, n)
	var layers []ActionLayer
	level := 0

	for len(current) > 0 {
		sort.Ints(current)
		layerActs := make([]contract.ManifestAction, 0, len(current))
		nextSet := make(map[int]struct{})

		for _, u := range current {
			ordered = append(ordered, actions[u])
			layerActs = append(layerActs, actions[u])
			for v := range adj[u] {
				inDeg[v]--
				if inDeg[v] == 0 {
					nextSet[v] = struct{}{}
				}
			}
		}

		layers = append(layers, ActionLayer{
			Level:   level,
			Actions: layerActs,
		})
		level++

		current = make([]int, 0, len(nextSet))
		for v := range nextSet {
			current = append(current, v)
		}
	}

	if len(ordered) != n {
		var cycleIDs []string
		for i := 0; i < n; i++ {
			if inDeg[i] > 0 {
				cycleIDs = append(cycleIDs, actions[i].ID)
			}
		}
		return ExecutionPlan{}, fmt.Errorf("%w: cycle involving actions %v", ErrCyclicDependency, cycleIDs)
	}

	return ExecutionPlan{
		Ordered: ordered,
		Layers:  layers,
	}, nil
}
