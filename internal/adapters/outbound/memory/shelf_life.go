package memory

import (
	"context"
	"maps"
	"sync"

	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// ShelfLifeRules is the in-memory shelf-life copy (ports.ShelfLifeDirectory
// and ports.ShelfLifeStore), with the version rule of the Postgres adapter.
type ShelfLifeRules struct {
	mu    sync.Mutex
	rules map[shared.SKU]receipt.ShelfLifeRule
}

// NewShelfLifeRules constructs an empty copy.
func NewShelfLifeRules() *ShelfLifeRules {
	return &ShelfLifeRules{rules: make(map[shared.SKU]receipt.ShelfLifeRule)}
}

// Rules implements ports.ShelfLifeDirectory.
func (s *ShelfLifeRules) Rules(_ context.Context, skus []shared.SKU) (map[shared.SKU]receipt.ShelfLifeRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[shared.SKU]receipt.ShelfLifeRule, len(skus))
	for _, sku := range skus {
		if rule, ok := s.rules[sku]; ok {
			out[sku] = rule
		}
	}
	return out, nil
}

// Apply implements ports.ShelfLifeStore.
func (s *ShelfLifeRules) Apply(_ context.Context, rule receipt.ShelfLifeRule) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.rules[rule.SKU]; ok && old.Version >= rule.Version {
		return false, nil
	}
	s.rules[rule.SKU] = rule
	return true, nil
}

// Snapshot implements Snapshotter.
func (s *ShelfLifeRules) Snapshot() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := maps.Clone(s.rules)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.rules = saved
	}
}
