package receipt

import (
	"errors"
	"time"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// HoldReason says why Good units are declared held (ADR 0029). It is the
// receiving-side subset of inventory-storage's held-stock reasons: DAMAGED is
// not one, because Damaged units are rejected at the count and booked as held
// from ReceiptLineReceived already.
type HoldReason string

const (
	// HoldQCPending holds units until a quality check passes.
	HoldQCPending HoldReason = "QC_PENDING"
	// HoldSuspect holds units under suspicion (a documentation query, a
	// suspected counterfeit or mislabel).
	HoldSuspect HoldReason = "SUSPECT"
)

// ErrInvalidHoldReason is returned for a hold reason other than QC_PENDING or
// SUSPECT.
var ErrInvalidHoldReason = errors.New("hold reason must be QC_PENDING or SUSPECT")

func (r HoldReason) valid() bool {
	return r == HoldQCPending || r == HoldSuspect
}

// ReceiptLineHeld is raised when Good units of a line are declared held (ADR
// 0029). The Good units were already handed over by ReceiptLineReceived; this
// fact tells inventory-storage to take Quantity of them out of usable stock.
// OwnerRef is the receipt's owner reference ("" for fleet-owned stock); the
// hold time is the header's At.
type ReceiptLineHeld struct {
	Header
	LineNo   int
	SKU      shared.SKU
	Quantity int64
	Reason   HoldReason
	OwnerRef shared.OwnerRef
	// Dates are the lot and dates of the held units when they are known (ADR 0031).
	Dates GoodsDates
}

// EventName returns "ReceiptLineHeld".
func (ReceiptLineHeld) EventName() string { return "ReceiptLineHeld" }

// HoldLine declares qty Good units of the line held for reason (ADR 0023, ADR
// 0029): the receiving-side declaration that they are not accepted yet. It is
// a command, never automatic. It raises ReceiptLineHeld, which retracts the
// held units from the handover; the hold also appears on the receiving advice.
func (r *Receipt) HoldLine(lineNo int, qty int64, reason HoldReason, at time.Time) ([]Event, error) {
	if r.state != StateOpen {
		return nil, ErrReceiptClosed
	}
	if lineNo < 1 || lineNo > len(r.lines) {
		return nil, ErrLineNotOnAsn
	}
	if err := shared.ValidateQuantity(qty); err != nil {
		return nil, err
	}
	if !reason.valid() {
		return nil, ErrInvalidHoldReason
	}
	line := &r.lines[lineNo-1]
	if line.held+qty > line.receivedGood {
		return nil, ErrHoldExceedsGood
	}
	line.held += qty
	r.version++
	held := ReceiptLineHeld{
		Header:   r.header(at),
		LineNo:   line.lineNo,
		SKU:      line.sku,
		Quantity: qty,
		Reason:   reason,
		OwnerRef: r.ownerRef,
		Dates:    line.heldDates(),
	}
	return []Event{held}, nil
}
