//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/postgres"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

func TestShelfLifeRulesApplyByVersion(t *testing.T) {
	ctx := context.Background()
	rules := postgres.NewShelfLifeRules(startPostgresPool(t))
	first := receipt.ShelfLifeRule{SKU: "SKU-SL", Basis: receipt.BasisExpiry, TotalShelfLifeDays: 365, MinDaysAtReceipt: 90, MinDaysAtShip: 30, Version: 3}
	older := receipt.ShelfLifeRule{SKU: "SKU-SL", Basis: receipt.BasisNone, Version: 2}
	newer := receipt.ShelfLifeRule{SKU: "SKU-SL", Basis: receipt.BasisNone, Version: 4}
	for _, step := range []struct {
		rule, want receipt.ShelfLifeRule
		applied    bool
	}{{first, first, true}, {older, first, false}, {first, first, false}, {newer, newer, true}} {
		applied, err := rules.Apply(ctx, step.rule)
		if err != nil || applied != step.applied {
			t.Fatalf("Apply(v%d) = %v, %v", step.rule.Version, applied, err)
		}
		got, err := rules.Rules(ctx, []shared.SKU{"SKU-SL", "SKU-NONE"})
		if err != nil || !reflect.DeepEqual(got, map[shared.SKU]receipt.ShelfLifeRule{"SKU-SL": step.want}) {
			t.Fatalf("Rules = %+v, %v", got, err)
		}
	}
}

func TestReceiptRepoKeepsTheDatesOfALine(t *testing.T) {
	ctx := context.Background()
	pool := startPostgresPool(t)
	asns, repo := postgres.NewAsnRepo(pool), postgres.NewReceiptRepo(pool)
	a := newAsn(t, "ASN-SL")
	if err := asns.Save(ctx, a, 0); err != nil {
		t.Fatal(err)
	}
	r := openReceipt(t, rcptID(1), a, "", "")
	if err := repo.Save(ctx, r, 0); err != nil {
		t.Fatal(err)
	}
	dates := receipt.GoodsDates{Lot: "L1", Expiry: "2027-03-31"}
	life := receipt.ShelfLife{Today: t0, Rules: map[shared.SKU]receipt.ShelfLifeRule{"SKU-1": {SKU: "SKU-1", Basis: receipt.BasisExpiry, Version: 1}}}
	if _, err := r.ReceiveLineDated(1, 4, receipt.ConditionGood, receipt.LineIntake{Dates: dates, ShelfLife: life}, t0); err != nil {
		t.Fatal(err)
	}
	if err := repo.Save(ctx, r, 1); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, r.ID())
	if err != nil {
		t.Fatal(err)
	}
	if want := []receipt.DatedQuantity{{Dates: dates, Good: 4}}; !reflect.DeepEqual(got.Lines()[0].Dated(), want) {
		t.Fatalf("dated = %+v", got.Lines()[0].Dated())
	}
	// The three date findings pass the table's check constraint.
	for _, d := range []receipt.GoodsDates{{}, {Expiry: "2000-01-01"}} {
		_, err := got.ReceiveLineDated(1, 1, receipt.ConditionGood, receipt.LineIntake{Dates: d, ShelfLife: life}, t0)
		var refusal *receipt.ShelfLifeError
		if !errors.As(err, &refusal) {
			t.Fatal(err)
		}
		loaded := got.Version()
		if _, err := got.RejectShelfLife(refusal, gs1.SSCC{}, t0); err != nil {
			t.Fatal(err)
		}
		if err := repo.Save(ctx, got, loaded); err != nil {
			t.Fatalf("save %s finding: %v", refusal.Kind, err)
		}
	}
}
