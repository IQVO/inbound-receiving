package receipt

import (
	"errors"
	"reflect"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// Line commands, close and the read-only observations of the Receipt model test.

func rmDrawCond(t *rapid.T) Condition {
	return rapid.SampledFrom([]Condition{ConditionGood, ConditionGood, ConditionGood, ConditionGood, ConditionDamaged, "Weird"}).Draw(t, "condition")
}

func (h *receiptHarness) drawLineNo(t *rapid.T) int {
	return rapid.IntRange(0, len(h.lines)+1).Draw(t, "lineNo")
}

func rmCondValid(c Condition) bool { return c == ConditionGood || c == ConditionDamaged }

// predictBook is the receiving rule shared by every command that books units: a unit count of
// 1..MaxQuantity whose new line total stays within MaxQuantity.
func rmPredictBook(l rmLine, qty int64) error {
	if qty < 1 || qty > shared.MaxQuantity || l.received()+qty > shared.MaxQuantity {
		return shared.ErrInvalidQuantity
	}
	return nil
}

func rmAdd(l *rmLine, qty int64, c Condition) {
	if c == ConditionGood {
		l.good += qty
	} else {
		l.damaged += qty
	}
}

func (h *receiptHarness) predictReceive(lineNo int, qty int64, c Condition) error {
	switch {
	case h.closed:
		return ErrReceiptClosed
	case lineNo < 1 || lineNo > len(h.lines):
		return ErrLineNotOnAsn
	case qty < 1 || qty > shared.MaxQuantity:
		return shared.ErrInvalidQuantity
	case !rmCondValid(c):
		return ErrInvalidCondition
	}
	return rmPredictBook(h.lines[lineNo-1], qty)
}

func (h *receiptHarness) receive(t *rapid.T) {
	lineNo := h.drawLineNo(t)
	rest := int64(1)
	if lineNo >= 1 && lineNo <= len(h.lines) {
		rest = max(h.lines[lineNo-1].expected-h.lines[lineNo-1].received(), 1)
	}
	// Boundary quantities: up to the expected total, one short of it, one over it.
	qty := rapid.OneOf(rapid.Int64Range(1, 4), rapid.SampledFrom([]int64{rest, rest, rest - 1, rest + 1}), rapid.SampledFrom([]int64{-1, 0, shared.MaxQuantity})).Draw(t, "qty")
	c := rmDrawCond(t)
	h.tick()
	want := h.predictReceive(lineNo, qty, c)
	evs, err := h.r.ReceiveLine(lineNo, qty, c, h.at())
	if !h.outcome(t, "receive", err, want) {
		sameEvents(t, "refused receive", evs, nil)
		return
	}
	l := &h.lines[lineNo-1]
	sameEvents(t, "receive", evs, []Event{ReceiptLineReceived{Header: h.hdr(), LineNo: lineNo, SKU: l.sku, Quantity: qty, Condition: c, OwnerRef: h.owner}})
	rmAdd(l, qty, c)
	h.lastAt, h.version = h.now, h.version+1
}

func (h *receiptHarness) predictHold(lineNo int, qty int64, reason HoldReason) error {
	switch {
	case h.closed:
		return ErrReceiptClosed
	case lineNo < 1 || lineNo > len(h.lines):
		return ErrLineNotOnAsn
	case qty < 1 || qty > shared.MaxQuantity:
		return shared.ErrInvalidQuantity
	case reason != HoldQCPending && reason != HoldSuspect:
		return ErrInvalidHoldReason
	case h.lines[lineNo-1].hld+qty > h.lines[lineNo-1].good:
		return ErrHoldExceedsGood
	}
	return nil
}

func (h *receiptHarness) hold(t *rapid.T) {
	lineNo := h.drawLineNo(t)
	free := int64(0)
	if lineNo >= 1 && lineNo <= len(h.lines) {
		free = h.lines[lineNo-1].good - h.lines[lineNo-1].hld
	}
	qty := rapid.SampledFrom([]int64{1, 1, free, free, free + 1, 0, -1}).Draw(t, "holdQty")
	reason := rapid.SampledFrom([]HoldReason{HoldQCPending, HoldSuspect, HoldSuspect, "DAMAGED"}).Draw(t, "holdReason")
	h.tick()
	want := h.predictHold(lineNo, qty, reason)
	evs, err := h.r.HoldLine(lineNo, qty, reason, h.at())
	if !h.outcome(t, "hold", err, want) {
		sameEvents(t, "refused hold", evs, nil)
		return
	}
	l := &h.lines[lineNo-1]
	sameEvents(t, "hold", evs, []Event{ReceiptLineHeld{Header: h.hdr(), LineNo: lineNo, SKU: l.sku, Quantity: qty, Reason: reason, OwnerRef: h.owner}})
	l.hld += qty
	h.version++
}

// rmSides are the bands one side can be judged under: unset, every unit needs a reason, and
// three bands whose boundaries are exact ratios of the small expected quantities drawn.
var rmSides = [][2]float64{{0, 0}, {0, 0.5}, {0.125, 0.25}, {0.25, 0.5}, {0.5, 1}, {0, 1}, {0, 1}}

func rmDrawPolicy(t *rapid.T) AppliedPolicy {
	over := rmSides[rapid.IntRange(0, len(rmSides)-1).Draw(t, "overSide")]
	under := rmSides[rapid.IntRange(0, len(rmSides)-1).Draw(t, "underSide")]
	reason := rapid.SampledFrom([]OverrideReason{"", "", "", ReasonSupplierAgreed, ReasonRecountConfirmed}).Draw(t, "overrideReason")
	return AppliedPolicy{Band: Band{Over: over[0], OverStop: over[1], Under: under[0], UnderStop: under[1]}, Reason: reason}
}

func (h *receiptHarness) disc(i int, kind Kind) Discrepancy {
	l := h.lines[i]
	return Discrepancy{LineNo: i + 1, SKU: l.sku, Kind: kind, ExpectedQty: l.expected, ReceivedQty: l.received(), DamagedQty: l.damaged}
}

// judge is ADR 0026 for one side of one line: an undeclared side keeps Short/Over, a declared
// one accepts a variance at or below the tolerance, needs a reason below the hard stop and is
// refused at or beyond it.
func (h *receiptHarness) judge(i int, over bool, p AppliedPolicy) (*Discrepancy, error) {
	l := h.lines[i]
	diff, tol, stop, kind, plain := l.expected-l.received(), p.Band.Under, p.Band.UnderStop, KindUnderTolerance, KindShort
	if over {
		diff, tol, stop, kind, plain = l.received()-l.expected, p.Band.Over, p.Band.OverStop, KindOverTolerance, KindOver
	}
	if diff < 1 {
		return nil, nil
	}
	if stop <= 0 {
		d := h.disc(i, plain)
		return &d, nil
	}
	v := float64(diff) / float64(l.expected)
	refusal := &ToleranceError{LineNo: i + 1, SKU: l.sku, Expected: l.expected, Received: l.received(), Over: over, Variance: v, Tolerance: tol, HardStop: stop}
	switch {
	case v <= tol:
		return nil, nil
	case v >= stop:
		refusal.Blocked = true
		return nil, refusal
	case p.Reason == "":
		refusal.NeedsReason = true
		return nil, refusal
	}
	d := h.disc(i, kind)
	d.Reason = p.Reason
	return &d, nil
}

// discrepancies under p, per line: under side, over side, then Damaged.
func (h *receiptHarness) discrepancies(p AppliedPolicy) ([]Discrepancy, error) {
	out := make([]Discrepancy, 0)
	for i, l := range h.lines {
		for _, over := range []bool{false, true} {
			d, err := h.judge(i, over, p)
			if err != nil {
				return nil, err
			}
			if d != nil {
				out = append(out, *d)
			}
		}
		if l.damaged > 0 {
			out = append(out, h.disc(i, KindDamaged))
		}
	}
	return out, nil
}

func (h *receiptHarness) plainDiscrepancies() []Discrepancy {
	ds, _ := h.discrepancies(AppliedPolicy{})
	return ds
}

func (h *receiptHarness) closeAct(t *rapid.T) {
	if !h.closed && rapid.IntRange(0, 3).Draw(t, "closeNow") != 0 {
		return // closing is absorbing: keep most runs open long enough to reach the deep states
	}
	p := AppliedPolicy{}
	if rapid.IntRange(0, 2).Draw(t, "underPolicy") != 0 {
		p = rmDrawPolicy(t)
	}
	plain := !p.Band.Declared() && p.Reason == "" && rapid.Bool().Draw(t, "plainClose")
	h.tick()
	var evs []Event
	var err error
	if plain {
		evs, err = h.r.Close(h.at())
	} else {
		evs, err = h.r.CloseUnderPolicy(h.at(), p)
	}
	if h.closed {
		h.outcome(t, "close", err, ErrReceiptClosed)
		sameEvents(t, "refused close", evs, nil)
		return
	}
	ds, refusal := h.discrepancies(p)
	if refusal != nil {
		h.refusedClose(t, err, refusal)
		sameEvents(t, "refused close", evs, nil)
		return
	}
	h.finishClose(t, evs, err, ds, p)
}

func (h *receiptHarness) refusedClose(t *rapid.T, err error, want error) {
	var got *ToleranceError
	if !errors.As(err, &got) || !reflect.DeepEqual(got, want) {
		t.Fatalf("close refusal = %#v, model predicts %#v", err, want)
	}
	if got.Blocked {
		if !errors.Is(err, ErrToleranceBlocked) || got.Error() == "" {
			t.Fatalf("blocked close does not unwrap to ErrToleranceBlocked: %v", err)
		}
		h.cov.ran("err:close:blocked")
		return
	}
	if !errors.Is(err, ErrToleranceOverrideRequired) || got.Error() == "" {
		t.Fatalf("override close does not unwrap to ErrToleranceOverrideRequired: %v", err)
	}
	h.cov.ran("err:close:override")
}

func (h *receiptHarness) finishClose(t *rapid.T, evs []Event, err error, ds []Discrepancy, p AppliedPolicy) {
	if err != nil {
		t.Fatalf("close: %v, model predicts success", err)
	}
	var missing []CartonDiscrepancy
	for _, c := range h.cartons {
		if !c.accepted {
			missing = append(missing, CartonDiscrepancy{Kind: KindMissingCarton, Expected: c.sscc.String()})
		}
	}
	closed := ReceiptClosed{Header: h.hdr(), Discrepancies: ds}
	name := "ok:close"
	if p.Band.Declared() {
		closed.Tolerance, name = &p, "ok:close:policy"
	}
	sameEvents(t, "close", evs, append(h.raised(missing), closed))
	h.cov.ran(name)
	for _, f := range missing {
		h.cov.ran("finding:" + string(f.Kind))
	}
	h.commitFindings(missing)
	h.closed, h.policy, h.closedAt, h.version = true, p.Band.Declared(), h.now, h.version+1
}

// advice: the receiving advice exists only for a Closed receipt.
func (h *receiptHarness) advice(t *rapid.T) {
	sla := time.Duration(rapid.IntRange(0, 40).Draw(t, "adviceSLA")) * time.Minute
	h.tick()
	ev, err := h.r.IssueAdvice(rmSupplier, sla, h.at(), AppliedPolicy{})
	if !h.closed {
		h.outcome(t, "advice", err, ErrReceiptNotClosed)
		if !reflect.DeepEqual(ev, ReceivingAdviceIssued{}) {
			t.Fatalf("refused advice returned %+v", ev)
		}
		return
	}
	h.outcome(t, "advice", err, nil)
	got := [9]any{ev.Header, ev.DespatchAdviceRef, ev.SupplierRef, ev.OwnerRef, ev.LastCartonAt, ev.SLA, ev.WithinSLA, ev.LinesTotal, ev.CartonFindingsTotal}
	want := [9]any{h.hdr(), asnNum, rmSupplier, h.owner, h.clock(), sla, !h.now.After(h.clock().Add(sla)), len(h.lines), len(h.findings)}
	if got != want {
		t.Fatalf("advice = %v, model %v", got, want)
	}
}

// overdue: an Open receipt is overdue strictly after its clock plus the SLA.
func (h *receiptHarness) overdue(t *rapid.T) {
	h.tick()
	exact := h.now.Sub(h.clock())
	sla := rapid.SampledFrom([]time.Duration{exact, exact, exact - time.Minute, 0, time.Hour}).Draw(t, "overdueSLA")
	ev, due := h.r.AdviceOverdue(sla, h.at())
	want := ReceivingAdviceOverdue{}
	wantDue := !h.closed && h.now.After(h.clock().Add(sla))
	if wantDue {
		want = ReceivingAdviceOverdue{Header: h.hdr(), LastCartonAt: h.clock(), DueAt: h.clock().Add(sla), SLA: sla}
		h.cov.ran("ok:overdue:due")
	}
	if due != wantDue || !reflect.DeepEqual(ev, want) {
		t.Fatalf("AdviceOverdue(%v) = %+v %v, model %+v %v", sla, ev, due, want, wantDue)
	}
}

// stow: the dock-to-stock fact is complete only for a Closed receipt opened from an
// appointment, with a known arrival and a stow time for every Good carton.
func (h *receiptHarness) stow(t *rapid.T) {
	h.tick()
	arrived := rapid.SampledFrom([]time.Time{{}, t0.In(rmZone), t0.In(rmZone)}).Draw(t, "arrivedAt")
	stows := map[string]time.Time{"LPN-OTHER": t0.Add(99 * time.Hour)}
	var good []string
	for _, c := range h.cartons {
		if c.view().Good {
			good = append(good, c.lpn)
		}
	}
	gap := rapid.IntRange(0, 9).Draw(t, "stowGap")
	var last time.Time
	for i, lpn := range good {
		at := t0.Add(time.Duration(rapid.IntRange(-10, 300).Draw(t, "stowMinute")) * time.Minute)
		switch {
		case gap == 0 && i == 0:
			continue
		case gap == 1 && i == 0:
			at = time.Time{}
		}
		stows[lpn] = at.In(rmZone)
		if at.After(last) {
			last = at
		}
	}
	got, ok := h.r.CompleteStow(arrived, stows)
	gotEv, okEv := h.r.StowCompleted(arrived, stows, h.at())
	want, wantEv := h.wantStow(arrived, good, gap, last)
	if ok != (want != StowCompletion{}) || got != want || okEv != ok || !reflect.DeepEqual(gotEv, wantEv) {
		t.Fatalf("CompleteStow = %+v %v / %+v, model %+v / %+v", got, ok, gotEv, want, wantEv)
	}
	if ok {
		h.cov.ran("ok:stow:complete")
	}
}

func (h *receiptHarness) wantStow(arrived time.Time, good []string, gap int, last time.Time) (StowCompletion, ReceiptStowCompleted) {
	if !h.closed || h.appt == "" || arrived.IsZero() || len(good) == 0 || gap <= 1 {
		return StowCompletion{}, ReceiptStowCompleted{}
	}
	secs := int64(last.Sub(arrived) / time.Second)
	if secs < 0 {
		secs = 0
	}
	c := StowCompletion{ArrivedAt: t0, ClosedAt: h.closedAt, StowedAt: last, DockToStockSeconds: secs, CartonCount: len(good)}
	ev := ReceiptStowCompleted{
		Header: h.hdr(), AppointmentID: apptID, ArrivedAt: t0, ClosedAt: h.closedAt, StowedAt: last,
		DockToStockSeconds: secs, CartonCount: len(good),
	}
	return c, ev
}
