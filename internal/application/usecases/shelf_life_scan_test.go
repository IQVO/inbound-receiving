package usecases_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/memory"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
)

// datedScanWorld is newScanWorld with SKU-1 declared EXPIRY with 30 days at
// receipt; the clock is 2026-10-09.
func datedScanWorld(t *testing.T) *scanWorld {
	t.Helper()
	w := newScanWorld(t)
	rules := memory.NewShelfLifeRules()
	_, err := rules.Apply(context.Background(), receipt.ShelfLifeRule{SKU: "SKU-1", Basis: receipt.BasisExpiry, MinDaysAtReceipt: 30, Version: 1})
	wantNoErr(t, err)
	w.uc.ShelfLife = rules
	return w
}

func TestEveryScanShapeChecksTheDate(t *testing.T) {
	shapes := map[string]func(w *scanWorld) usecases.ReceiveScanCommand{
		"manifest sscc": func(w *scanWorld) usecases.ReceiveScanCommand {
			return usecases.ReceiveScanCommand{Kind: "SSCC", ID: w.ssccA.String()}
		},
		"case gtin": func(w *scanWorld) usecases.ReceiveScanCommand {
			return usecases.ReceiveScanCommand{Kind: "CASE_GTIN", ID: w.case1.String()}
		},
		"each gtin": func(w *scanWorld) usecases.ReceiveScanCommand {
			return usecases.ReceiveScanCommand{Kind: "EACH_GTIN", ID: w.each1.String()}
		},
	}
	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			w := datedScanWorld(t)
			for expiry, kind := range map[string]receipt.Kind{
				"": receipt.KindExpiryMissing, "2026-10-08": receipt.KindExpired, "2026-10-20": receipt.KindShortShelfLife,
			} {
				cmd := shape(w)
				cmd.Expiry = expiry
				out, err := w.scan(cmd)
				wantNoErr(t, err)
				if out.Result.Accepted || len(out.Result.Discrepancies) != 1 || out.Result.Discrepancies[0].Kind != kind {
					t.Fatalf("expiry %q: %+v, want %s and nothing booked", expiry, out.Result, kind)
				}
				if out.Receipt.Lines()[0].Received() != 0 {
					t.Fatalf("expiry %q booked goods", expiry)
				}
			}
			cmd := shape(w)
			cmd.Expiry, cmd.Lot, cmd.ShelfLifeOverrideReason = "2026-10-20", "L7", "supplier-agreed"
			out, err := w.scan(cmd)
			wantNoErr(t, err)
			line, ok := out.Result.Events[0].(receipt.ReceiptLineReceived)
			if !ok || line.Dates != (receipt.GoodsDates{Lot: "L7", Expiry: "2026-10-20"}) || line.ShelfLifeOverride != "supplier-agreed" {
				t.Fatalf("accepted event = %+v", out.Result.Events[0])
			}
		})
	}
}

func TestLineCountChecksTheDateInTheSiteZone(t *testing.T) {
	w := datedScanWorld(t)
	writer := w.writer
	writer.ShelfLife = w.uc.ShelfLife
	// 07:00 UTC on the 9th is still the 8th at UTC-12.
	writer.SiteLocation = time.FixedZone("west", -12*60*60)
	uc := &usecases.ReceiveLine{Writer: writer}
	cmd := usecases.ReceiveLineCommand{ReceiptID: w.receipt, LineNo: 1, Quantity: 1, Condition: "Good", Expiry: "2026-11-07"}
	_, err := uc.Handle(context.Background(), cmd)
	wantNoErr(t, err)
	cmd.Expiry = "2026-11-06"
	if _, err := uc.Handle(context.Background(), cmd); !errors.Is(err, receipt.ErrShortShelfLife) {
		t.Fatalf("29 days left: %v", err)
	}
	cmd.Expiry = "tomorrow"
	if _, err := uc.Handle(context.Background(), cmd); !errors.Is(err, receipt.ErrInvalidGoodsDates) {
		t.Fatalf("typed junk: %v", err)
	}
}
