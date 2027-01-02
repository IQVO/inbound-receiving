package kafka

import (
	"context"
	"log/slog"

	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// shelfLifeDeclaredData is product-master's ProductShelfLifeDeclared payload
// (restated here, never imported). total_shelf_life_days is optional.
type shelfLifeDeclaredData struct {
	SKU                string `json:"sku"`
	DateBasis          string `json:"date_basis"`
	TotalShelfLifeDays int    `json:"total_shelf_life_days"`
	MinDaysAtReceipt   int    `json:"min_days_at_receipt"`
	MinDaysAtShip      int    `json:"min_days_at_ship"`
	Version            int64  `json:"version"`
}

// ShelfLifeDeclaredApplier is usecases.ApplyShelfLifeDeclared.
type ShelfLifeDeclaredApplier interface {
	Handle(ctx context.Context, eventID string, d usecases.ShelfLifeDeclared) (usecases.Outcome, error)
}

var shelfLifeSpec = eventSpec[shelfLifeDeclaredData]{
	kind: "ProductShelfLifeDeclared", processed: "shelf life declared processed",
	attrs: func(d shelfLifeDeclaredData) []any { return []any{"sku", d.SKU, "date_basis", d.DateBasis} },
}

func (c *PackagingConsumer) shelfLife(ctx context.Context, logger *slog.Logger, id string, decode func(*shelfLifeDeclaredData) error) error {
	if c.ShelfLife == nil {
		return nil
	}
	return applyEvent(ctx, logger, id, shelfLifeSpec, decode, func(ctx context.Context, id string, d shelfLifeDeclaredData) (usecases.Outcome, error) {
		return c.ShelfLife.Handle(ctx, id, usecases.ShelfLifeDeclared{
			SKU: d.SKU, DateBasis: d.DateBasis, TotalShelfLifeDays: d.TotalShelfLifeDays,
			MinDaysAtReceipt: d.MinDaysAtReceipt, MinDaysAtShip: d.MinDaysAtShip, Version: d.Version,
		})
	})
}
