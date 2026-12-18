package receipt

import (
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

type lineModel struct{ expected, good, damaged int64 }

// receiptModel is the oracle for a Receipt: per-line tallies, the version and the state
// the documented rules lead to.
type receiptModel struct {
	r       *Receipt
	lines   []lineModel
	version int64
	closed  bool
}

func (m *receiptModel) receive(t *rapid.T) {
	lineNo := rapid.IntRange(0, len(m.lines)+1).Draw(t, "lineNo")
	qty := rapid.Int64Range(-2, 40).Draw(t, "qty")
	cond := rapid.SampledFrom([]Condition{ConditionGood, ConditionDamaged, Condition("Weird")}).Draw(t, "condition")

	okLine := lineNo >= 1 && lineNo <= len(m.lines)
	okQty := shared.ValidateQuantity(qty) == nil
	okCond := cond == ConditionGood || cond == ConditionDamaged
	want := !m.closed && okLine && okQty && okCond

	events, err := m.r.ReceiveLine(lineNo, qty, cond, t0.Add(time.Minute))
	if (err == nil) != want {
		t.Fatalf("ReceiveLine(%d, %d, %s) closed=%v: err=%v, want success=%v", lineNo, qty, cond, m.closed, err, want)
	}
	if err != nil {
		if len(events) != 0 {
			t.Fatalf("refused receive returned events %v", events)
		}
		return
	}
	if len(events) != 1 || events[0].EventName() != "ReceiptLineReceived" {
		t.Fatalf("receive events = %v", events)
	}
	if cond == ConditionGood {
		m.lines[lineNo-1].good += qty
	} else {
		m.lines[lineNo-1].damaged += qty
	}
	m.version++
}

func (m *receiptModel) closeReceipt(t *rapid.T) {
	before := m.r.Discrepancies()
	events, err := m.r.Close(t0.Add(time.Hour))
	if m.closed {
		if !errors.Is(err, ErrReceiptClosed) {
			t.Fatalf("second close: err=%v, want ErrReceiptClosed", err)
		}
		return
	}
	if err != nil || len(events) == 0 {
		t.Fatalf("close: events=%v err=%v", events, err)
	}
	closedEv, ok := events[len(events)-1].(ReceiptClosed)
	if !ok || len(closedEv.Discrepancies) != len(before) {
		t.Fatalf("last close event %T carries %d discrepancies, want %d", events[len(events)-1], len(closedEv.Discrepancies), len(before))
	}
	m.closed = true
	m.version++
}

// check holds after every step: tallies, version and state match the model, and the
// discrepancies are exactly Short / Over / Damaged per line, in that order.
func (m *receiptModel) check(t *rapid.T) {
	if m.r.Version() != m.version || (m.r.State() == StateClosed) != m.closed {
		t.Fatalf("version=%d state=%s, model version=%d closed=%v", m.r.Version(), m.r.State(), m.version, m.closed)
	}
	var want []Kind
	for i, l := range m.lines {
		got := m.r.Lines()[i]
		if got.ReceivedGood() != l.good || got.ReceivedDamaged() != l.damaged || got.Received() != l.good+l.damaged {
			t.Fatalf("line %d tallies %d/%d, model %d/%d", i+1, got.ReceivedGood(), got.ReceivedDamaged(), l.good, l.damaged)
		}
		if recv := l.good + l.damaged; recv < l.expected {
			want = append(want, KindShort)
		} else if recv > l.expected {
			want = append(want, KindOver)
		}
		if l.damaged > 0 {
			want = append(want, KindDamaged)
		}
	}
	var got []Kind
	for _, d := range m.r.Discrepancies() {
		got = append(got, d.Kind)
	}
	if len(got) != len(want) {
		t.Fatalf("discrepancy kinds %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("discrepancy kinds %v, want %v", got, want)
		}
	}
}

// TestReceiptReceivingProp: random ReceiveLine / Close sequences over a random ASN keep
// the receipt equal to its model: a closed receipt never changes, a refused receive
// changes nothing, the version rises by one per accepted change, and the discrepancies
// are exactly the Short / Over / Damaged lines.
func TestReceiptReceivingProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(t, "lines")
		inputs := make([]asn.LineInput, n)
		model := make([]lineModel, n)
		for i := range inputs {
			exp := rapid.Int64Range(1, 50).Draw(t, "expected")
			inputs[i] = asn.LineInput{LineNo: i + 1, SKU: "SKU-" + string(rune('A'+i)), ExpectedQty: exp}
			model[i] = lineModel{expected: exp}
		}
		a, _, err := asn.Register(asnNum, "ACME", time.Time{}, inputs, t0)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		r, _, err := Open(rid, a.Snapshot(), apptID, doorOne, t0)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		m := &receiptModel{r: r, lines: model, version: 1}
		t.Repeat(map[string]func(*rapid.T){"receive": m.receive, "close": m.closeReceipt, "": m.check})
	})
}
