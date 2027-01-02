package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// ShelfLifeRules is the pgx-backed product_shelf_life local copy
// (ports.ShelfLifeDirectory and ports.ShelfLifeStore).
type ShelfLifeRules struct {
	pool *pgxpool.Pool
}

// NewShelfLifeRules constructs a ShelfLifeRules over pool.
func NewShelfLifeRules(pool *pgxpool.Pool) *ShelfLifeRules { return &ShelfLifeRules{pool: pool} }

var (
	_ ports.ShelfLifeDirectory = (*ShelfLifeRules)(nil)
	_ ports.ShelfLifeStore     = (*ShelfLifeRules)(nil)
)

// Rules implements ports.ShelfLifeDirectory.
func (s *ShelfLifeRules) Rules(ctx context.Context, skus []shared.SKU) (map[shared.SKU]receipt.ShelfLifeRule, error) {
	keys := make([]string, 0, len(skus))
	for _, sku := range skus {
		keys = append(keys, string(sku))
	}
	rows, err := queryFor(ctx, s.pool).Query(ctx, `SELECT sku, date_basis, total_shelf_life_days, min_days_at_receipt, min_days_at_ship, version
		FROM product_shelf_life WHERE sku = ANY($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("load shelf-life rules: %w", err)
	}
	defer rows.Close()
	out := make(map[shared.SKU]receipt.ShelfLifeRule, len(skus))
	for rows.Next() {
		var sku, basis string
		var r receipt.ShelfLifeRule
		if err := rows.Scan(&sku, &basis, &r.TotalShelfLifeDays, &r.MinDaysAtReceipt, &r.MinDaysAtShip, &r.Version); err != nil {
			return nil, fmt.Errorf("scan shelf-life rule: %w", err)
		}
		r.SKU, r.Basis = shared.SKU(sku), receipt.DateBasis(basis)
		out[r.SKU] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load shelf-life rules: %w", err)
	}
	return out, nil
}

// Apply implements ports.ShelfLifeStore.
func (s *ShelfLifeRules) Apply(ctx context.Context, r receipt.ShelfLifeRule) (bool, error) {
	tag, err := queryFor(ctx, s.pool).Exec(ctx, `
		INSERT INTO product_shelf_life (sku, date_basis, total_shelf_life_days, min_days_at_receipt, min_days_at_ship, version)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (sku) DO UPDATE SET date_basis = EXCLUDED.date_basis, total_shelf_life_days = EXCLUDED.total_shelf_life_days,
		    min_days_at_receipt = EXCLUDED.min_days_at_receipt, min_days_at_ship = EXCLUDED.min_days_at_ship,
		    version = EXCLUDED.version, updated_at = now()
		WHERE product_shelf_life.version < EXCLUDED.version`,
		string(r.SKU), string(r.Basis), r.TotalShelfLifeDays, r.MinDaysAtReceipt, r.MinDaysAtShip, r.Version)
	if err != nil {
		return false, fmt.Errorf("apply shelf-life rule %s: %w", r.SKU, err)
	}
	return tag.RowsAffected() > 0, nil
}
