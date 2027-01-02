package ports

import (
	"context"

	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// ShelfLifeDirectory reads the local copy of product-master's shelf-life rules
// (ADR 0031): never a call to product-master.
type ShelfLifeDirectory interface {
	// Rules returns the rules of those SKUs that have one.
	Rules(ctx context.Context, skus []shared.SKU) (map[shared.SKU]receipt.ShelfLifeRule, error)
}

// ShelfLifeStore writes the local copy; only the product consumer uses it.
type ShelfLifeStore interface {
	// Apply stores the rule when its version is greater than the stored one and
	// reports whether it did.
	Apply(ctx context.Context, rule receipt.ShelfLifeRule) (applied bool, err error)
}
