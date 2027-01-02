package receipt

import (
	"errors"
	"strings"
	"testing"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

func TestGoodsDatesBounds(t *testing.T) {
	t.Parallel()
	for length, ok := range map[int]bool{MaxLotLength - 1: true, MaxLotLength: true, MaxLotLength + 1: false} {
		d := GoodsDates{Lot: strings.Repeat("a", length)}
		if err := d.Validate(); (err == nil) != ok {
			t.Errorf("lot of %d: %v", length, err)
		}
		if kept := d.normalised().Lot != ""; kept != ok {
			t.Errorf("lot of %d kept = %v", length, kept)
		}
	}
	for _, d := range []GoodsDates{{Expiry: "x"}, {BestBefore: "2027-13-01"}, {ProductionDate: "2027-02-30"}} {
		if err := d.Validate(); !errors.Is(err, ErrInvalidGoodsDates) {
			t.Errorf("%+v: %v", d, err)
		}
	}
}

func TestValidDated(t *testing.T) {
	t.Parallel()
	const top = shared.MaxQuantity
	cases := []struct {
		name     string
		goods    []int64
		received int64
		want     bool
	}{
		{"none", nil, 0, true},
		{"zero units", []int64{0}, 5, false},
		{"one unit", []int64{1}, 1, true},
		{"the bound", []int64{top}, top, true},
		{"over the bound", []int64{top + 1}, top + 1, false},
		{"sum equals received", []int64{2, 3}, 5, true},
		{"sum above received", []int64{2, 4}, 5, false},
	}
	for _, tc := range cases {
		sets := make([]DatedQuantity, 0, len(tc.goods))
		for _, g := range tc.goods {
			sets = append(sets, DatedQuantity{Good: g})
		}
		if got := validDated(sets, tc.received); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestTotalShelfLifeOfOneDayDatesProduction(t *testing.T) {
	t.Parallel()
	rule := ShelfLifeRule{Basis: BasisExpiry, TotalShelfLifeDays: 1}
	day, ok := rule.expiresOn(GoodsDates{ProductionDate: "2027-01-01"})
	if !ok || day.Format("2006-01-02") != "2027-01-02" {
		t.Fatalf("expiresOn = %v %v", day, ok)
	}
	for _, reason := range []ShelfLifeReason{"", ShelfLifeSupplierAgreed, ShelfLifeQualityApproved, ShelfLifeUrgentDemand} {
		if got, err := ParseShelfLifeReason(string(reason)); err != nil || got != reason {
			t.Errorf("%q: %q %v", reason, got, err)
		}
	}
}
