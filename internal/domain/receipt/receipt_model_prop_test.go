package receipt

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/appointment"
	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// The Receipt model test (fleet standard section 2). The model is plain data: per line the
// expected/good/damaged/held tallies, the carton ledger as a list of entries, the raised
// findings, the version, the state and the clock. Every command method of the aggregate is
// one action, including its illegal forms (closed receipt, unknown line, bad quantity,
// condition, reason, case count, inconsistent scan inputs); every return value, error and
// event is compared with what the model predicts, and the invariant compares every getter and
// Rehydrate(Persisted()) with the model after each step.

// rmZone is the zone the harness passes its instants in: every stored or published instant
// must come back in UTC.
var rmZone = time.FixedZone("rm-03", -3*60*60)

const (
	rmSupplier = "ACME"
	rmLot      = "L9"
	rmExpiry   = "2028-01-31"
	rmUnknown  = shared.SKU("SKU-Z")
)

func rmSSCC(n int) gs1.SSCC {
	s, err := gs1.NewSSCC(fmt.Sprintf("0034567890%07d", n))
	if err != nil {
		panic(err)
	}
	return s
}

func rmGTIN(prefix string, n int) gs1.GTIN {
	g, err := gs1.NewGTIN(fmt.Sprintf("%s%04d", prefix, n))
	if err != nil {
		panic(err)
	}
	return g
}

func rmGLN(n int) gs1.GLN {
	payload := fmt.Sprintf("12345678%04d", n)
	cd, err := gs1.Mod10CheckDigit(payload)
	if err != nil {
		panic(err)
	}
	g, err := gs1.ParseGLN(fmt.Sprintf("%s%d", payload, cd))
	if err != nil {
		panic(err)
	}
	return g
}

type rmLine struct {
	sku                          shared.SKU
	each, pack                   gs1.GTIN
	expected, good, damaged, hld int64
}

func (l rmLine) received() int64 { return l.good + l.damaged }

type rmCarton struct {
	lpn      string
	sscc     gs1.SSCC
	parent   gs1.SSCC
	kind     asn.CartonKind
	accepted bool
	receiver bool
	contents []CartonContent
	at       time.Time
	label    LabelData
}

// rmCartonView is every getter of one ledger entry.
type rmCartonView struct {
	LPN      string
	SSCC     gs1.SSCC
	Parent   gs1.SSCC
	Kind     asn.CartonKind
	Status   CartonStatus
	Sealed   bool
	Contents []CartonContent
	At       time.Time
	Source   SsccSource
	Label    LabelData
	Good     bool
}

func rmViewOf(c Carton) rmCartonView {
	return rmCartonView{
		LPN: c.LPN(), SSCC: c.SSCC(), Parent: c.ParentSSCC(), Kind: c.Kind(), Status: c.Status(), Sealed: c.Sealed(),
		Contents: c.Contents(), At: c.ReceivedAt(), Source: c.SSCCSource(), Label: c.Label(), Good: c.IsGood(),
	}
}

// view is what the model says the entry's getters return.
func (c rmCarton) view() rmCartonView {
	v := rmCartonView{
		LPN: c.lpn, SSCC: c.sscc, Parent: c.parent, Kind: c.kind, Status: CartonExpected,
		Contents: append([]CartonContent(nil), c.contents...), Label: c.label,
	}
	if c.accepted {
		v.Status, v.Sealed, v.At, v.Good = CartonAccepted, true, c.at, true
		for _, x := range c.contents {
			v.Good = v.Good && x.Condition == ConditionGood
		}
	}
	switch {
	case c.sscc.IsZero():
	case c.receiver:
		v.Source = SsccReceiver
	default:
		v.Source = SsccSupplier
	}
	return v
}

// receiptHarness drives one Receipt against its model.
type receiptHarness struct {
	r        *Receipt
	cov      *modelCoverage
	cartonAs bool
	owner    shared.OwnerRef
	appt     string
	door     string
	lines    []rmLine
	cartons  []rmCarton
	findings []CartonFinding
	version  int64
	closed   bool
	policy   bool
	closedAt time.Time
	lastAt   time.Time
	now      time.Time
	serial   int
	lpnSeq   int
}

func newReceiptHarness(t *rapid.T, cov *modelCoverage) *receiptHarness {
	h := &receiptHarness{cov: cov, now: t0, version: 1, serial: 100}
	h.cartonAs = rapid.Bool().Draw(t, "cartonAsn")
	if !rapid.Bool().Draw(t, "walkIn") {
		h.appt, h.door = apptID, doorOne
	}
	n := rapid.IntRange(1, 3).Draw(t, "lines")
	draft := asn.Draft{Number: asnNum, SupplierRef: rmSupplier}
	for i := range n {
		// powers of two make the band boundaries (0.125, 0.25, 0.5) exact variances
		exp := rapid.OneOf(rapid.SampledFrom([]int64{2, 4, 8}), rapid.Int64Range(1, 8)).Draw(t, "expected")
		l := rmLine{sku: shared.SKU(fmt.Sprintf("SKU-%d", i+1)), each: rmGTIN("100012345", i), pack: rmGTIN("200012345", i), expected: exp}
		h.lines = append(h.lines, l)
		draft.Lines = append(draft.Lines, asn.LineInput{LineNo: i + 1, SKU: string(l.sku), ExpectedQty: exp})
	}
	if h.cartonAs {
		h.owner, draft.OwnerRef = owner, owner
		draft.Cartons = h.manifest(t)
	}
	a, _, err := asn.RegisterDraft(draft, t0)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	r, evs, err := Open(rid, a.Snapshot(), h.appt, h.door, t0.In(rmZone))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	want := []Event{ReceiptOpened{Header: Header{ID: rid, Asn: asnNum, At: t0}, AppointmentID: appointment.ID(h.appt), DoorCode: appointment.DoorCode(h.door)}}
	if !reflect.DeepEqual(evs, want) {
		t.Fatalf("open events %+v, want %+v", evs, want)
	}
	h.r = r
	return h
}

// manifest splits every line into one homogeneous case carton plus, for the remainder of
// every line, one mixed carton.
func (h *receiptHarness) manifest(t *rapid.T) []asn.CartonInput {
	var out []asn.CartonInput
	mixed := rmCarton{kind: asn.CartonMixed}
	for i, l := range h.lines {
		qty := rapid.Int64Range(1, l.expected).Draw(t, "caseQty")
		c := rmCarton{sscc: rmSSCC(i + 1), kind: asn.CartonHomogeneousCase, contents: []CartonContent{{LineNo: i + 1, SKU: l.sku, GTIN: l.each, Qty: qty}}}
		if i == 0 && rapid.Bool().Draw(t, "onPallet") {
			c.parent = rmSSCC(99)
		}
		h.cartons = append(h.cartons, c)
		if rest := l.expected - qty; rest > 0 {
			mixed.contents = append(mixed.contents, CartonContent{LineNo: i + 1, SKU: l.sku, GTIN: l.each, Qty: rest})
		}
	}
	if len(mixed.contents) > 0 {
		mixed.sscc = rmSSCC(50)
		h.cartons = append(h.cartons, mixed)
	}
	for i, c := range h.cartons {
		h.cartons[i].lpn = c.sscc.String()
		in := asn.CartonInput{SSCC: c.sscc.String(), ParentSSCC: c.parent.String(), Kind: string(c.kind)}
		for _, x := range c.contents {
			in.Contents = append(in.Contents, asn.ContentInput{LineNo: x.LineNo, SKU: string(x.SKU), GTIN: x.GTIN.String(), Qty: x.Qty})
		}
		out = append(out, in)
	}
	return out
}

// tick advances the model clock by one minute: one command per minute.
func (h *receiptHarness) tick() { h.now = h.now.Add(time.Minute) }

// at is the current instant as the harness passes it (a non-UTC zone).
func (h *receiptHarness) at() time.Time { return h.now.In(rmZone) }

func (h *receiptHarness) hdr() Header { return Header{ID: rid, Asn: asnNum, At: h.now} }

var rmErrLabels = map[error]string{
	ErrReceiptClosed: "closed", ErrLineNotOnAsn: "line", shared.ErrInvalidQuantity: "qty", ErrInvalidCondition: "cond",
	ErrHoldExceedsGood: "exceeds", ErrInvalidHoldReason: "reason", ErrCountedContentsNotMixed: "countedNotMixed",
	ErrInvalidCount: "count", ErrScanMismatch: "scanMismatch", ErrInvalidCases: "cases", ErrReceiptNotClosed: "notClosed",
}

// outcome compares an error with the model's prediction (nil = accepted) and records the
// outcome; it reports whether the command was accepted.
func (h *receiptHarness) outcome(t *rapid.T, name string, err, want error) bool {
	switch {
	case want != nil && !errors.Is(err, want):
		t.Fatalf("%s: err = %v, model predicts %v", name, err, want)
	case want == nil && err != nil:
		t.Fatalf("%s: err = %v, model predicts success", name, err)
	case want != nil:
		h.cov.ran("err:" + name + ":" + rmErrLabels[want])
		return false
	}
	h.cov.ran("ok:" + name)
	return true
}

// sameEvents compares events, treating nil and empty alike.
func sameEvents(t *rapid.T, name string, got, want []Event) {
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s events\n got %+v\nwant %+v", name, got, want)
	}
}

// rmLineView is every getter of one line.
type rmLineView struct {
	LineNo                                  int
	SKU                                     shared.SKU
	Expected, Good, Damaged, Received, Held int64
}

// rmState is every getter of the receipt.
type rmState struct {
	ID            ID
	Asn           asn.Number
	Owner         shared.OwnerRef
	Appt          appointment.ID
	Door          appointment.DoorCode
	State         State
	Version       int64
	OpenedAt      time.Time
	ClosedAt      time.Time
	LastAt        time.Time
	Clock         time.Time
	Lines         []rmLineView
	Cartons       []rmCartonView
	Findings      []CartonFinding
	Discrepancies []Discrepancy
	Good          []string
}

func rmStateOf(r *Receipt) rmState {
	s := rmState{
		ID: r.ID(), Asn: r.AsnNumber(), Owner: r.OwnerRef(), Appt: r.AppointmentID(), Door: r.DoorCode(), State: r.State(),
		Version: r.Version(), OpenedAt: r.OpenedAt(), ClosedAt: r.ClosedAt(), LastAt: r.LastReceivedAt(), Clock: r.AdviceClock(),
		Findings: r.CartonDiscrepancies(), Discrepancies: r.Discrepancies(), Good: r.GoodCartonLPNs(),
	}
	for _, l := range r.Lines() {
		s.Lines = append(s.Lines, rmLineView{l.LineNo(), l.SKU(), l.ExpectedQty(), l.ReceivedGood(), l.ReceivedDamaged(), l.Received(), l.Held()})
	}
	for _, c := range r.Cartons() {
		s.Cartons = append(s.Cartons, rmViewOf(c))
	}
	return s
}

// clock is the advice SLA start: the last receive, else the opening.
func (h *receiptHarness) clock() time.Time {
	if h.lastAt.IsZero() {
		return t0
	}
	return h.lastAt
}

func (h *receiptHarness) model() rmState {
	s := rmState{
		ID: rid, Asn: asnNum, Owner: h.owner, Appt: appointment.ID(h.appt), Door: appointment.DoorCode(h.door), State: StateOpen,
		Version: h.version, OpenedAt: t0, ClosedAt: h.closedAt, LastAt: h.lastAt, Clock: h.clock(),
		Findings: append(make([]CartonFinding, 0), h.findings...), Discrepancies: h.plainDiscrepancies(),
	}
	if h.closed {
		s.State = StateClosed
	}
	for i, l := range h.lines {
		s.Lines = append(s.Lines, rmLineView{i + 1, l.sku, l.expected, l.good, l.damaged, l.received(), l.hld})
	}
	for _, c := range h.cartons {
		v := c.view()
		s.Cartons = append(s.Cartons, v)
		if v.Good {
			s.Good = append(s.Good, c.lpn)
		}
	}
	return s
}

// check is the invariant: every getter equals the model, and so does the receipt rebuilt
// from its stored shape (Restore(Snapshot(x)) == x).
func (h *receiptHarness) check(t *rapid.T) {
	want := h.model()
	if got := rmStateOf(h.r); !reflect.DeepEqual(got, want) {
		t.Fatalf("receipt\n got %+v\nwant %+v", got, want)
	}
	back, err := Rehydrate(h.r.Persisted())
	if err != nil {
		t.Fatalf("Rehydrate(Persisted()) refused a state the commands accepted: %v", err)
	}
	if got := rmStateOf(back); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored receipt\n got %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(back.Persisted(), h.r.Persisted()) {
		t.Fatalf("Persisted round trip differs")
	}
}

// states are the coverage labels of the model's current state.
func (h *receiptHarness) states() []string {
	out := []string{"open"}
	if h.closed {
		out[0] = "closed"
		if h.policy {
			out = append(out, "closed:policy")
		}
		if h.cartonAs {
			out = append(out, "closed:cartonAsn")
		}
	}
	for _, l := range h.lines {
		switch {
		case l.received() > l.expected:
			out = append(out, "line:over")
		case l.received() == l.expected:
			out = append(out, "line:exact")
		}
		if l.hld > 0 {
			out = append(out, "line:held")
		}
	}
	for _, c := range h.cartons {
		if c.accepted && c.kind == asn.CartonMixed {
			out = append(out, "carton:mixedAccepted")
		}
	}
	return out
}

func (h *receiptHarness) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"receive": h.receive, "hold": h.hold, "accept": h.accept, "cases": h.cases, "assign": h.assign,
		"flat": h.flat, "reject": h.reject, "close": h.closeAct, "advice": h.advice, "overdue": h.overdue, "stow": h.stow,
	}
}

func runReceiptModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		h := newReceiptHarness(t, cov)
		cov.repeat(t, h.actions(), h.check, h.states)
	})
}

// TestReceiptModelProp: random command sequences, legal and illegal, keep the Receipt equal to
// its model: tallies, holds, carton ledger, findings, version, state, clock, discrepancies,
// every returned value and event, and the stored shape.
func TestReceiptModelProp(t *testing.T) {
	runReceiptModel(t, nil)
}

// TestReceiptModelPropCoverage: the generator reaches every outcome and state that matters
// (five pooled runs at the default 100 checks, so it is stable under gremlins).
func TestReceiptModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 5 {
		runReceiptModel(t, cov)
	}
	cov.require(t, rmRequired...)
	for _, o := range rmOutcomes {
		if cov.actions[o] == 0 {
			t.Errorf("outcome %s never happened (outcomes %v)", o, cov.actions)
		}
	}
	t.Logf("outcomes %v", cov.actions)
}

var rmRequired = []string{"open", "closed", "closed:policy", "closed:cartonAsn", "line:over", "line:exact", "line:held", "carton:mixedAccepted"}

var rmOutcomes = []string{
	"ok:receive", "err:receive:closed", "err:receive:line", "err:receive:qty", "err:receive:cond",
	"ok:hold", "err:hold:exceeds", "err:hold:reason", "err:hold:line", "err:hold:qty",
	"ok:accept", "ok:accept:audit", "reject:accept:" + string(KindDuplicateSscc), "reject:accept:" + string(KindUnexpectedCarton),
	"reject:accept:" + string(KindCaseQtyMismatch), "reject:accept:" + string(KindUnknownGtin), "reject:accept:" + string(KindMixedCaseDeclaredAsCasePack),
	"err:accept:countedNotMixed", "err:accept:count", "err:accept:line", "err:accept:cond", "finding:" + string(KindCartonOverLimit),
	"finding:" + string(KindMixedCartonContentMismatch), "finding:" + string(KindUnlabelledCarton), "finding:" + string(KindMissingCarton),
	"ok:cases", "err:cases:scanMismatch", "err:cases:cases", "err:cases:line", "err:cases:qty",
	"ok:assign", "err:assign:scanMismatch",
	"ok:flat", "reject:flat:" + string(KindDuplicateSscc), "reject:flat:" + string(KindMissingContentGtin), "reject:flat:" + string(KindUnknownGtin), "err:flat:qty",
	"ok:reject", "err:reject:closed",
	"ok:close", "ok:close:policy", "err:close:closed", "err:close:override", "err:close:blocked",
	"ok:advice", "err:advice:notClosed", "ok:overdue:due", "ok:stow:complete",
}
