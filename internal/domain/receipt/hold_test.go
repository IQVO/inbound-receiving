package receipt

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// A hold raises ReceiptLineHeld (ADR 0029): the line, its SKU, the units held,
// the reason, the receipt's owner and the hold time, so inventory-storage can
// take the Good units it already booked out of usable stock.
func TestHoldLineRaisesReceiptLineHeld(t *testing.T) {
	r := opened(t)
	receive(t, r, 2, 5, ConditionGood)
	brt := time.FixedZone("BRT", -3*3600)
	events, err := r.HoldLine(2, 3, HoldSuspect, at(9).In(brt))
	if err != nil {
		t.Fatal(err)
	}
	ev := onlyEvent(t, events)
	assertHeader(t, ev, "ReceiptLineHeld", at(9))
	want := ReceiptLineHeld{Header: r.header(at(9)), LineNo: 2, SKU: "SKU-2", Quantity: 3, Reason: HoldSuspect}
	if !reflect.DeepEqual(ev, want) {
		t.Fatalf("event = %+v, want %+v", ev, want)
	}
}

func TestReceiptLineHeldCarriesTheOwner(t *testing.T) {
	r := openedCartons(t) // the ASN has owner_ref
	receive(t, r, 1, 4, ConditionGood)
	events, err := r.HoldLine(1, 4, HoldQCPending, at(2))
	if err != nil {
		t.Fatal(err)
	}
	held, ok := onlyEvent(t, events).(ReceiptLineHeld)
	if !ok || held.OwnerRef != owner || held.Reason != HoldQCPending || held.Quantity != 4 || held.LineNo != 1 {
		t.Fatalf("event = %+v, want line 1, 4 units, QC_PENDING, owner %q", held, owner)
	}
}

// Only the two receiving-side reasons are accepted. DAMAGED is not one:
// Damaged units are rejected at the count and booked as held downstream from
// ReceiptLineReceived, so a hold for them would count them twice.
func TestHoldLineRefusesAReasonOutsideTheSet(t *testing.T) {
	r := opened(t)
	receive(t, r, 1, 10, ConditionGood)
	for _, reason := range []HoldReason{"", "DAMAGED", "OTHER", "qc_pending", "SUSPECT "} {
		v := r.Version()
		events, err := r.HoldLine(1, 1, reason, at(1))
		if !errors.Is(err, ErrInvalidHoldReason) || events != nil {
			t.Errorf("reason %q: events = %v err = %v, want ErrInvalidHoldReason and no event", reason, events, err)
		}
		if r.Version() != v || r.Lines()[0].Held() != 0 {
			t.Errorf("reason %q: a refused hold must change nothing", reason)
		}
	}
	for _, reason := range []HoldReason{HoldQCPending, HoldSuspect} {
		if _, err := r.HoldLine(1, 1, reason, at(1)); err != nil {
			t.Errorf("reason %q refused: %v", reason, err)
		}
	}
	if got := r.Lines()[0].Held(); got != 2 {
		t.Fatalf("held = %d, want 2", got)
	}
}

// A refused hold raises no event, whatever refused it.
func TestARefusedHoldRaisesNoEvent(t *testing.T) {
	r := opened(t)
	receive(t, r, 1, 2, ConditionGood)
	for name, hold := range map[string]func() ([]Event, error){
		"line not on the ASN": func() ([]Event, error) { return r.HoldLine(9, 1, HoldQCPending, t0) },
		"zero units":          func() ([]Event, error) { return r.HoldLine(1, 0, HoldQCPending, t0) },
		"more than the good":  func() ([]Event, error) { return r.HoldLine(1, 3, HoldQCPending, t0) },
		"invalid reason":      func() ([]Event, error) { return r.HoldLine(1, 1, "LATE", t0) },
	} {
		if events, err := hold(); err == nil || events != nil {
			t.Errorf("%s: events = %v err = %v, want a refusal and no event", name, events, err)
		}
	}
	if _, err := r.Close(t0); err != nil {
		t.Fatal(err)
	}
	if events, err := r.HoldLine(1, 1, HoldQCPending, t0); !errors.Is(err, ErrReceiptClosed) || events != nil {
		t.Fatalf("closed: events = %v err = %v", events, err)
	}
}

// Each hold is its own fact (ADR 0029): a second hold on the same line carries
// the units of that hold, never the running total the line holds.
func TestASecondHoldCarriesOnlyItsOwnUnits(t *testing.T) {
	r := opened(t)
	receive(t, r, 1, 10, ConditionGood)
	if _, err := r.HoldLine(1, 3, HoldQCPending, at(1)); err != nil {
		t.Fatal(err)
	}
	events, err := r.HoldLine(1, 2, HoldSuspect, at(2))
	if err != nil {
		t.Fatal(err)
	}
	held, ok := onlyEvent(t, events).(ReceiptLineHeld)
	if !ok || held.Quantity != 2 || held.Reason != HoldSuspect {
		t.Fatalf("second hold event = %+v, want quantity 2 (this hold) for SUSPECT", held)
	}
	if got := r.Lines()[0].Held(); got != 5 {
		t.Fatalf("line held = %d, want 5 (the sum of both holds)", got)
	}
}
