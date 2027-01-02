package usecases

import (
	"context"
	"fmt"
	"time"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// maxShelfLifeDays is product-master's bound on every day count of a rule.
const maxShelfLifeDays = 36500

// shelfLife is what a command on r judges dates against (ADR 0031): the rules
// of the receipt's SKUs and the site's local date. A Writer without a
// directory judges nothing.
func (w Writer) shelfLife(ctx context.Context, r *receipt.Receipt, override receipt.ShelfLifeReason) (receipt.ShelfLife, error) {
	if w.ShelfLife == nil {
		return receipt.ShelfLife{}, nil
	}
	lines := r.Lines()
	skus := make([]shared.SKU, 0, len(lines))
	for _, l := range lines {
		skus = append(skus, l.SKU())
	}
	rules, err := w.ShelfLife.Rules(ctx, skus)
	if err != nil {
		return receipt.ShelfLife{}, fmt.Errorf("shelf-life rules: %w", err)
	}
	loc := w.SiteLocation
	if loc == nil {
		loc = time.UTC
	}
	return receipt.ShelfLife{Rules: rules, Today: w.now().In(loc), Override: override}, nil
}

// ShelfLifeDeclared is product-master's ProductShelfLifeDeclared payload.
// TotalShelfLifeDays is 0 when the payload had none.
type ShelfLifeDeclared struct {
	SKU                string
	DateBasis          string
	TotalShelfLifeDays int
	MinDaysAtReceipt   int
	MinDaysAtShip      int
	Version            int64
}

// ApplyShelfLifeDeclared feeds the local shelf-life copy. The CloudEvents id
// claim and the upsert run in ONE unit of work.
type ApplyShelfLifeDeclared struct {
	UoW             ports.UnitOfWork
	ProcessedEvents ports.ProcessedEvents
	Rules           ports.ShelfLifeStore
}

// Handle runs the use case. A payload this context would reject is wrapped in
// ErrInvalidEvent before anything is claimed; an event that is not newer than
// the stored rule is Ignored.
func (uc *ApplyShelfLifeDeclared) Handle(ctx context.Context, eventID string, d ShelfLifeDeclared) (Outcome, error) {
	rule, err := toShelfLifeRule(d)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	outcome := Applied
	err = uc.UoW.Do(ctx, func(ctx context.Context) error {
		claimed, err := uc.ProcessedEvents.Claim(ctx, PackagingViewConsumer, eventID)
		if err != nil {
			return fmt.Errorf("claim processed event: %w", err)
		}
		if !claimed {
			outcome = Duplicate
			return nil
		}
		applied, err := uc.Rules.Apply(ctx, rule)
		if err != nil {
			return err
		}
		if !applied {
			outcome = Ignored
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

func toShelfLifeRule(d ShelfLifeDeclared) (receipt.ShelfLifeRule, error) {
	sku, err := shared.NewSKU(d.SKU)
	if err != nil {
		return receipt.ShelfLifeRule{}, err
	}
	basis := receipt.DateBasis(d.DateBasis)
	if basis != receipt.BasisExpiry && basis != receipt.BasisBestBefore && basis != receipt.BasisNone {
		return receipt.ShelfLifeRule{}, fmt.Errorf("unknown date_basis")
	}
	for _, days := range []int{d.TotalShelfLifeDays, d.MinDaysAtReceipt, d.MinDaysAtShip} {
		if days < 0 || days > maxShelfLifeDays {
			return receipt.ShelfLifeRule{}, fmt.Errorf("day counts must be between 0 and %d", maxShelfLifeDays)
		}
	}
	if d.Version < 1 {
		return receipt.ShelfLifeRule{}, fmt.Errorf("version is required")
	}
	return receipt.ShelfLifeRule{
		SKU: sku, Basis: basis, TotalShelfLifeDays: d.TotalShelfLifeDays,
		MinDaysAtReceipt: d.MinDaysAtReceipt, MinDaysAtShip: d.MinDaysAtShip, Version: d.Version,
	}, nil
}
