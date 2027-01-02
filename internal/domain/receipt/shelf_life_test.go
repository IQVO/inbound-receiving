package receipt

import (
	"errors"
	"testing"
	"time"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// today of every shelf-life test: 2027-01-02.
var shelfToday = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)

func shelfRules(basis DateBasis, total, minReceipt int) ShelfLife {
	return ShelfLife{Today: shelfToday, Rules: map[shared.SKU]ShelfLifeRule{
		"SKU-1": {SKU: "SKU-1", Basis: basis, TotalShelfLifeDays: total, MinDaysAtReceipt: minReceipt, Version: 1},
	}}
}

func TestShelfLifeJudgement(t *testing.T) {
	t.Parallel()
	dated := shelfRules(BasisExpiry, 365, 30)
	best := shelfRules(BasisBestBefore, 0, 30)
	cases := []struct {
		name  string
		life  ShelfLife
		dates GoodsDates
		want  error
	}{
		{"missing date", dated, GoodsDates{Lot: "L1"}, ErrExpiryMissing},
		{"unreadable date is missing", dated, GoodsDates{Expiry: "soon"}, ErrExpiryMissing},
		{"expired yesterday", dated, GoodsDates{Expiry: "2027-01-01"}, ErrExpired},
		{"expiring today is short, not expired", dated, GoodsDates{Expiry: "2027-01-02"}, ErrShortShelfLife},
		{"one day short", dated, GoodsDates{Expiry: "2027-01-31"}, ErrShortShelfLife},
		{"exactly the minimum", dated, GoodsDates{Expiry: "2027-02-01"}, nil},
		{"day 00 is the end of the month", dated, GoodsDates{Expiry: "2027-02-00"}, nil},
		{"production date plus total", dated, GoodsDates{ProductionDate: "2027-01-01"}, nil},
		{"production date too old", dated, GoodsDates{ProductionDate: "2025-01-01"}, ErrExpired},
		{"best before does not answer an expiry rule", dated, GoodsDates{BestBefore: "2028-01-01"}, ErrExpiryMissing},
		{"best before rule", best, GoodsDates{BestBefore: "2027-03-01"}, nil},
		{"expiry does not answer a best before rule", best, GoodsDates{Expiry: "2028-01-01"}, ErrExpiryMissing},
		{"production without total is missing", best, GoodsDates{ProductionDate: "2027-01-01"}, ErrExpiryMissing},
		{"a past expiry is expired whatever the basis", best, GoodsDates{BestBefore: "2028-01-01", Expiry: "2026-12-31"}, ErrExpired},
		{"rule NONE is never checked", shelfRules(BasisNone, 0, 0), GoodsDates{Expiry: "2000-01-01"}, nil},
		{"no rule is never checked", ShelfLife{Today: shelfToday}, GoodsDates{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := opened(t)
			_, err := r.ReceiveLineDated(1, 1, ConditionGood, LineIntake{Dates: tc.dates, ShelfLife: tc.life}, shelfToday)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestShelfLifeOverride(t *testing.T) {
	t.Parallel()
	life := shelfRules(BasisExpiry, 0, 30)
	life.Override = ShelfLifeQualityApproved

	r := opened(t)
	events, err := r.ReceiveLineDated(1, 2, ConditionGood, LineIntake{Dates: GoodsDates{Expiry: "2027-01-10"}, ShelfLife: life}, shelfToday)
	if err != nil {
		t.Fatal(err)
	}
	got := events[0].(ReceiptLineReceived)
	if got.ShelfLifeOverride != ShelfLifeQualityApproved || got.Dates.Expiry != "2027-01-10" {
		t.Fatalf("event = %+v", got)
	}
	for _, d := range []GoodsDates{{Expiry: "2027-01-01"}, {}} {
		_, err := r.ReceiveLineDated(1, 1, ConditionGood, LineIntake{Dates: d, ShelfLife: life}, shelfToday)
		if !errors.Is(err, ErrExpired) && !errors.Is(err, ErrExpiryMissing) {
			t.Fatalf("an override must not pass %+v: %v", d, err)
		}
	}
	if _, err := ParseShelfLifeReason("because"); !errors.Is(err, ErrInvalidShelfLifeReason) {
		t.Fatalf("unknown reason accepted: %v", err)
	}
}

func TestDamagedAndUndatedGoodsReceipt(t *testing.T) {
	t.Parallel()
	dates := GoodsDates{Lot: "L1", Expiry: "2026-01-01"}
	r := opened(t)
	events, err := r.ReceiveLineDated(1, 1, ConditionDamaged, LineIntake{Dates: dates, ShelfLife: shelfRules(BasisExpiry, 0, 30)}, shelfToday)
	if err != nil || events[0].(ReceiptLineReceived).Dates != dates {
		t.Fatalf("damaged goods are recorded, not refused: %v %+v", err, events)
	}
	events, err = r.ReceiveLineDated(1, 1, ConditionGood, LineIntake{Dates: dates, ShelfLife: ShelfLife{Today: shelfToday}}, shelfToday)
	if err != nil || !events[0].(ReceiptLineReceived).Dates.IsZero() {
		t.Fatalf("a product with no rule publishes no date: %v %+v", err, events)
	}
}

func TestHoldLineCarriesTheReceivedDates(t *testing.T) {
	t.Parallel()
	life := shelfRules(BasisExpiry, 0, 0)
	a := GoodsDates{Lot: "A", Expiry: "2027-03-01"}
	r := opened(t)
	receive := func(d GoodsDates) {
		t.Helper()
		if _, err := r.ReceiveLineDated(1, 2, ConditionGood, LineIntake{Dates: d, ShelfLife: life}, shelfToday); err != nil {
			t.Fatal(err)
		}
	}
	held := func() GoodsDates {
		t.Helper()
		back, err := Rehydrate(r.Persisted())
		if err != nil {
			t.Fatal(err)
		}
		events, err := back.HoldLine(1, 1, HoldSuspect, shelfToday)
		if err != nil {
			t.Fatal(err)
		}
		return events[0].(ReceiptLineHeld).Dates
	}
	receive(a)
	if got := held(); got != a {
		t.Fatalf("single lot: %+v", got)
	}
	receive(GoodsDates{Lot: "B", Expiry: "2027-04-01"})
	if got := held(); !got.IsZero() {
		t.Fatalf("two lots: a hold must not guess, got %+v", got)
	}
}
