package asn

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// The Asn model test (fleet standard section 2). The model is the lifecycle state, the version
// and the registration facts written as literals from the draft; every command (Cancel,
// BeginReceiving, Complete) runs in every state, legal or not, and LateForArrival is the
// observe action. The invariant compares every getter, the snapshot and
// RehydrateDraft(Persisted()) with the model.

var amZone = time.FixedZone("am+05", 5*60*60)

const (
	amNumber   = "ASN-7001"
	amSupplier = "ACME"
	amOwner    = shared.OwnerRef("tenant-7f3a")
)

type amHarness struct {
	a        *Asn
	cov      *modelCoverage
	legacy   bool
	owner    shared.OwnerRef
	arrival  time.Time
	lines    []LineInput
	cartons  []CartonInput
	state    State
	version  int64
	now      time.Time
	terminal bool
}

func amSSCC(n int) string {
	s, err := gs1.NewSSCC(fmt.Sprintf("0034567890%07d", n))
	if err != nil {
		panic(err)
	}
	return s.String()
}

func amGTIN(n int) string {
	g, err := gs1.NewGTIN(fmt.Sprintf("100012345%04d", n))
	if err != nil {
		panic(err)
	}
	return g.String()
}

func newAmHarness(t *rapid.T, cov *modelCoverage) *amHarness {
	h := &amHarness{cov: cov, state: Registered, version: 1, now: t0}
	h.legacy = rapid.IntRange(0, 3).Draw(t, "legacy") == 0
	if rapid.Bool().Draw(t, "withArrival") {
		h.arrival = t0.Add(time.Duration(rapid.IntRange(0, 48).Draw(t, "arrivalHours")) * time.Hour)
	}
	for i := range rapid.IntRange(1, 3).Draw(t, "lines") {
		h.lines = append(h.lines, LineInput{LineNo: i + 1, SKU: fmt.Sprintf("SKU-%d", i+1), ExpectedQty: rapid.Int64Range(1, 9).Draw(t, "expected")})
	}
	if h.legacy {
		a, err := Rehydrate(amNumber, amSupplier, h.arrival.In(amZone), h.lines, Registered, 1)
		if err != nil {
			t.Fatalf("rehydrate legacy: %v", err)
		}
		h.a = a
		return h
	}
	if rapid.Bool().Draw(t, "withCartons") {
		h.owner = amOwner
		for i, l := range h.lines {
			c := CartonInput{SSCC: amSSCC(i + 1), Kind: string(CartonHomogeneousCase), Contents: []ContentInput{{LineNo: l.LineNo, SKU: l.SKU, GTIN: amGTIN(i), Qty: l.ExpectedQty, Lot: "L1", Expiry: "2027-01-31"}}}
			if rapid.Bool().Draw(t, "withDims") {
				c.GrossWeightG, c.Dims = 1200, &DimsInput{LengthMm: 400, WidthMm: 300, HeightMm: 200}
			}
			h.cartons = append(h.cartons, c)
		}
	}
	a, evs, err := RegisterDraft(Draft{Number: amNumber, SupplierRef: amSupplier, OwnerRef: string(h.owner), ExpectedArrival: h.arrival.In(amZone), Lines: h.lines, Cartons: h.cartons}, t0.In(amZone))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	h.a = a
	h.checkRegistered(t, evs)
	return h
}

func (h *amHarness) checkRegistered(t *rapid.T, evs []Event) {
	if len(evs) != 1 {
		t.Fatalf("register events = %v", evs)
	}
	ev, ok := evs[0].(ASNRegistered)
	if !ok {
		t.Fatalf("register event %T", evs[0])
	}
	got := [6]any{ev.Header, ev.SupplierRef, ev.OwnerRef, ev.ExpectedArrival, ev.RegisteredAt, len(ev.Lines)}
	want := [6]any{Header{Number: amNumber, At: t0}, amSupplier, h.owner, h.arrival, t0, len(h.lines)}
	if got != want || !reflect.DeepEqual(amLineInputs(ev.Lines), h.lines) || len(ev.Cartons) != len(h.cartons) {
		t.Fatalf("ASNRegistered = %+v, model %v", ev, want)
	}
}

func amLineInputs(ls []Line) []LineInput {
	out := make([]LineInput, 0, len(ls))
	for _, l := range ls {
		out = append(out, LineInput{LineNo: l.LineNo(), SKU: string(l.SKU()), ExpectedQty: l.ExpectedQty()})
	}
	return out
}

func (h *amHarness) registeredAt() time.Time {
	if h.legacy {
		return time.Time{}
	}
	return t0
}

func (h *amHarness) tick() { h.now = h.now.Add(time.Minute) }

func (h *amHarness) outcome(t *rapid.T, name string, err, want error) bool {
	switch {
	case want != nil && !errors.Is(err, want):
		t.Fatalf("%s in %s: err = %v, model predicts %v", name, h.state, err, want)
	case want == nil && err != nil:
		t.Fatalf("%s in %s: err = %v, model predicts success", name, h.state, err)
	case want != nil:
		h.cov.ran("err:" + name + ":" + string(h.state))
		return false
	}
	h.cov.ran("ok:" + name + ":" + string(h.state))
	return true
}

// cancel: only a Registered ASN can be cancelled, with an optional reason of at most 200
// characters and no control character.
func (h *amHarness) cancel(t *rapid.T) {
	reason := rapid.SampledFrom([]string{"", "supplier withdrew", strings.Repeat("r", shared.MaxReasonLength), strings.Repeat("r", shared.MaxReasonLength+1), "bad\nreason"}).Draw(t, "reason")
	h.tick()
	var want error
	switch {
	case h.state == Receiving:
		want = ErrAsnInProgress
	case h.state != Registered:
		want = ErrAsnTerminal
	case len([]rune(reason)) > shared.MaxReasonLength || strings.ContainsAny(reason, "\n\t\x00"):
		want = shared.ErrInvalidReason
	}
	evs, err := h.a.Cancel(reason, h.now.In(amZone))
	if !h.outcome(t, "cancel", err, want) {
		if len(evs) != 0 {
			t.Fatalf("refused cancel raised %v", evs)
		}
		return
	}
	if w := []Event{ASNCancelled{Header: Header{Number: amNumber, At: h.now}, Reason: reason}}; !reflect.DeepEqual(evs, w) {
		t.Fatalf("cancel events %+v, want %+v", evs, w)
	}
	h.state, h.version = Cancelled, h.version+1
}

// begin: Registered moves to Receiving; Receiving stays as is (no version change); a terminal
// ASN refuses.
func (h *amHarness) begin(t *rapid.T) {
	var want error
	if h.state == Closed || h.state == Cancelled {
		want = ErrAsnTerminal
	}
	if !h.outcome(t, "begin", h.a.BeginReceiving(), want) {
		return
	}
	if h.state == Registered {
		h.state, h.version = Receiving, h.version+1
	}
}

// complete: only a Receiving ASN closes.
func (h *amHarness) complete(t *rapid.T) {
	var want error
	if h.state != Receiving {
		want = ErrAsnNotReceiving
	}
	if h.outcome(t, "complete", h.a.Complete(), want) {
		h.state, h.version = Closed, h.version+1
	}
}

// late: the ASN is late exactly when it was registered strictly after a known arrival; a
// legacy ASN (no registration time) is never late.
func (h *amHarness) late(t *rapid.T) {
	var arrived time.Time
	if rapid.IntRange(0, 5).Draw(t, "arrivalSeen") != 0 {
		// Boundaries: the exact registration instant, a millisecond either side, one whole second.
		ms := rapid.OneOf(rapid.IntRange(-3000, 3000), rapid.SampledFrom([]int{0, -1, 1, -1000})).Draw(t, "arrivalOffsetMs")
		arrived = t0.Add(time.Duration(ms) * time.Millisecond)
	}
	h.tick()
	got := h.a.LateForArrival("appt-1", "visit-1", arrived.In(amZone), h.now.In(amZone))
	var want *AsnLateForArrival
	if !h.legacy && !arrived.IsZero() && arrived.Before(t0) {
		want = &AsnLateForArrival{
			Header: Header{Number: amNumber, At: h.now}, SupplierRef: amSupplier, AppointmentID: "appt-1", VisitID: "visit-1",
			AsnRegisteredAt: t0, ArrivedAt: arrived, LatenessSeconds: int64(t0.Sub(arrived) / time.Second),
		}
		h.cov.ran("late")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LateForArrival(%v) = %+v, model %+v", arrived, got, want)
	}
}

type amView struct {
	Number       Number
	Supplier     string
	Owner        shared.OwnerRef
	Arrival      time.Time
	RegisteredAt time.Time
	Lines        []LineInput
	Cartons      int
	State        State
	Version      int64
	Snapshot     [3]any
	SnapLines    []LineInput
}

func amViewOf(a *Asn) amView {
	s := a.Snapshot()
	return amView{
		Number: a.Number(), Supplier: a.SupplierRef(), Owner: a.OwnerRef(), Arrival: a.ExpectedArrival(), RegisteredAt: a.RegisteredAt(),
		Lines: amLineInputs(a.Lines()), Cartons: len(a.Cartons()), State: a.State(), Version: a.Version(),
		Snapshot: [3]any{s.Number, s.State, s.OwnerRef}, SnapLines: amLineInputs(s.Lines),
	}
}

func (h *amHarness) model() amView {
	return amView{
		Number: amNumber, Supplier: amSupplier, Owner: h.owner, Arrival: h.arrival, RegisteredAt: h.registeredAt(),
		Lines: h.lines, Cartons: len(h.cartons), State: h.state, Version: h.version,
		Snapshot: [3]any{Number(amNumber), h.state, h.owner}, SnapLines: h.lines,
	}
}

// check: getters, snapshot and the stored shape agree with the model; Receivable is exactly
// Registered or Receiving; a terminal state never leaves.
func (h *amHarness) check(t *rapid.T) {
	want := h.model()
	if got := amViewOf(h.a); !reflect.DeepEqual(got, want) {
		t.Fatalf("asn\n got %+v\nwant %+v", got, want)
	}
	if h.a.State().Receivable() != (h.state == Registered || h.state == Receiving) {
		t.Fatalf("Receivable(%s) = %v", h.state, h.a.State().Receivable())
	}
	if h.terminal && h.state != Closed && h.state != Cancelled {
		t.Fatalf("left a terminal state for %s", h.state)
	}
	h.terminal = h.state == Closed || h.state == Cancelled
	back, err := RehydrateDraft(h.a.Persisted())
	if err != nil {
		t.Fatalf("RehydrateDraft(Persisted()) refused an accepted state: %v", err)
	}
	if got := amViewOf(back); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(back.Persisted(), h.a.Persisted()) {
		t.Fatalf("restored asn\n got %+v\nwant %+v", got, want)
	}
}

func (h *amHarness) states() []string { return []string{string(h.state)} }

func runAsnModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		h := newAmHarness(t, cov)
		cov.repeat(t, map[string]func(*rapid.T){"cancel": h.cancel, "begin": h.begin, "complete": h.complete, "late": h.late}, h.check, h.states)
	})
}

// TestAsnModelProp: random Cancel / BeginReceiving / Complete / LateForArrival sequences, legal
// and illegal in every state, keep the ASN equal to its model.
func TestAsnModelProp(t *testing.T) {
	runAsnModel(t, nil)
}

// TestAsnModelPropCoverage: every state is reached and every command is both accepted and
// refused at the default 100 checks.
func TestAsnModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runAsnModel(t, cov)
	cov.require(t, string(Receiving), string(Closed), string(Cancelled))
	for _, o := range []string{
		"ok:cancel:Registered", "err:cancel:Registered", "err:cancel:Receiving", "err:cancel:Closed", "err:cancel:Cancelled",
		"ok:begin:Registered", "ok:begin:Receiving", "err:begin:Closed", "err:begin:Cancelled",
		"ok:complete:Receiving", "err:complete:Registered", "err:complete:Closed", "err:complete:Cancelled", "late",
	} {
		if cov.actions[o] == 0 {
			t.Errorf("outcome %s never happened (%v)", o, cov.actions)
		}
	}
}
