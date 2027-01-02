package receipt

import (
	"errors"
	"testing"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

func TestShelfLifeRefusalSaysWhy(t *testing.T) {
	t.Parallel()
	for want, refusal := range map[string]*ShelfLifeError{
		"the product is date-controlled and no expiry date can be read: sku SKU-1 needs a date (basis EXPIRY)": {Kind: KindExpiryMissing, SKU: "SKU-1", Basis: BasisExpiry},
		"the goods are past their date: sku SKU-1 dated 2026-01-01":                                            {Kind: KindExpired, SKU: "SKU-1", ExpiresOn: "2026-01-01"},
		"the goods have less than the minimum shelf life at receipt: sku SKU-1 dated 2027-01-09 needs 30 days": {Kind: KindShortShelfLife, SKU: "SKU-1", ExpiresOn: "2027-01-09", MinDays: 30},
	} {
		if got := refusal.Error(); got != want {
			t.Errorf("%s: %q", refusal.Kind, got)
		}
	}
}

func TestRejectShelfLifeNeedsAnOpenReceipt(t *testing.T) {
	t.Parallel()
	refusal := &ShelfLifeError{Kind: KindExpired, SKU: "SKU-1", MinDays: 3, ExpiresOn: "2026-01-01"}
	r := opened(t)
	res, err := r.RejectShelfLife(refusal, gs1.SSCC{}, shelfToday)
	want := CartonDiscrepancy{Kind: KindExpired, Expected: "SKU-1:3", Actual: "SKU-1:2026-01-01"}
	if err != nil || len(res.Discrepancies) != 1 || res.Discrepancies[0] != want {
		t.Fatalf("%+v %v", res.Discrepancies, err)
	}
	if _, err := r.Close(shelfToday); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RejectShelfLife(refusal, gs1.SSCC{}, shelfToday); !errors.Is(err, ErrReceiptClosed) {
		t.Fatalf("closed receipt: %v", err)
	}
}

// A homogeneous carton believes the dock over the manifest; a mixed one keeps
// each content's manifest date.
func TestCartonDatePrecedence(t *testing.T) {
	t.Parallel()
	manifest := []CartonContent{{SKU: "SKU-1", Lot: "ANNOUNCED", Expiry: "2027-05-01"}}
	scan := CartonScan{
		Condition: ConditionGood, ShelfLife: shelfRules(BasisExpiry, 0, 0),
		Dates: GoodsDates{Lot: "SCANNED", BestBefore: "2027-04-01"},
	}
	for kind, lot := range map[asn.CartonKind]string{asn.CartonHomogeneousCase: "SCANNED", asn.CartonMixed: "ANNOUNCED"} {
		got, findings := judgeContents(kind, manifest, scan)
		want := GoodsDates{Lot: lot, Expiry: "2027-05-01", BestBefore: "2027-04-01"}
		if len(findings) != 0 || got[0].dates != want {
			t.Errorf("%s: %+v %+v", kind, got, findings)
		}
	}
}
