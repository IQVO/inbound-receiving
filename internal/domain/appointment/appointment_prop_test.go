package appointment

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
)

// Class B (PBT.md): the DockAppointment is a read-only local copy of a dock-scheduling
// appointment, rebuilt whole by Rehydrate on every applied event; it has no command. These are
// Hughes-style properties: postconditions of Rehydrate (getters return the inputs, the window in
// UTC), a reference oracle for Covers and for the door-code rule, and a metamorphic relation on
// the window.

var apZone = time.FixedZone("ap+09", 9*60*60)

const apID = "appt-223e4567-e89b-12d3-a456-426614174000"

func apNumbers(t *rapid.T) []string {
	n := rapid.IntRange(1, 4).Draw(t, "asns")
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("ASN-%d", i*7+rapid.IntRange(0, 6).Draw(t, "asnSuffix")))
	}
	return out
}

// TestAppointmentRehydratePostconditionsProp: a valid appointment comes back exactly as given,
// its window in UTC, its ASN list in booking order and as a copy; Covers agrees with a linear
// search of the list for listed and unlisted numbers.
func TestAppointmentRehydratePostconditionsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		numbers := apNumbers(t)
		start := time.Date(2026, 11, 3, 6, 0, 0, 0, time.UTC).Add(time.Duration(rapid.IntRange(0, 600).Draw(t, "startMin")) * time.Minute)
		end := start.Add(time.Duration(rapid.IntRange(1, 240).Draw(t, "lenMin")) * time.Minute)
		state := rapid.SampledFrom([]State{Booked, CheckedIn, Completed, Cancelled}).Draw(t, "state")
		version := rapid.Int64Range(0, 9).Draw(t, "version")
		d, err := Rehydrate(apID, "DOOR-7", "Carrier & Co", start.In(apZone), end.In(apZone), numbers, state, version)
		if hasDuplicate(numbers) {
			if !errors.Is(err, ErrDuplicateAsn) {
				t.Fatalf("duplicate ASN numbers %v: %v", numbers, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("Rehydrate: %v", err)
		}
		got := []any{d.ID(), d.DoorCode(), d.Carrier(), d.Window().Start(), d.Window().End(), d.State(), d.Version()}
		want := []any{ID(apID), DoorCode("DOOR-7"), "Carrier & Co", start, end, state, version}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("getters %v, want %v", got, want)
		}
		listed := d.AsnNumbers()
		if len(listed) != len(numbers) {
			t.Fatalf("AsnNumbers %v, want %v", listed, numbers)
		}
		for i, n := range numbers {
			if string(listed[i]) != n {
				t.Fatalf("AsnNumbers %v, want %v", listed, numbers)
			}
		}
		listed[0] = "CHANGED"
		if d.AsnNumbers()[0] != asn.Number(numbers[0]) {
			t.Fatal("AsnNumbers leaked its backing array")
		}
		probe := fmt.Sprintf("ASN-%d", rapid.IntRange(0, 30).Draw(t, "probe"))
		if d.Covers(asn.Number(probe)) != slices.Contains(numbers, probe) {
			t.Fatalf("Covers(%s) = %v over %v", probe, d.Covers(asn.Number(probe)), numbers)
		}
	})
}

func hasDuplicate(xs []string) bool {
	seen := map[string]bool{}
	for _, x := range xs {
		if seen[x] {
			return true
		}
		seen[x] = true
	}
	return false
}

// TestWindowShiftInvariantProp: a window is valid exactly when it ends after it starts, and
// shifting both ends by the same amount (or changing their zone) keeps the verdict and the
// length (metamorphic).
func TestWindowShiftInvariantProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(rapid.Int64Range(0, 1e12).Draw(t, "start")))
		length := time.Duration(rapid.OneOf(rapid.Int64Range(-5, 5), rapid.Int64Range(-1e12, 1e12)).Draw(t, "length"))
		shift := time.Duration(rapid.Int64Range(-1e15, 1e15).Draw(t, "shift"))
		w, err := NewWindow(start, start.Add(length))
		ws, errs := NewWindow(start.Add(shift).In(apZone), start.Add(length+shift).In(apZone))
		if (err == nil) != (length > 0) || (errs == nil) != (err == nil) {
			t.Fatalf("length %v: err=%v shifted err=%v", length, err, errs)
		}
		if err != nil {
			if !errors.Is(err, ErrInvalidWindow) {
				t.Fatalf("err = %v", err)
			}
			return
		}
		if w.End().Sub(w.Start()) != length || ws.End().Sub(ws.Start()) != length || ws.Start().Location() != time.UTC || ws.Start() != start.Add(shift).UTC() {
			t.Fatalf("window %v..%v / %v..%v, length %v", w.Start(), w.End(), ws.Start(), ws.End(), length)
		}
	})
}

// TestDoorCodeOracleProp: NewDoorCode accepts exactly 1..64 characters with no '/', space or
// control character (naive rune scan as the oracle) and returns the text unchanged.
func TestDoorCodeOracleProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.OneOf(rapid.SampledFrom([]int{0, 1, MaxDoorCodeLength, MaxDoorCodeLength + 1}), rapid.IntRange(0, MaxDoorCodeLength+1)).Draw(t, "len")
		chars := make([]rune, n)
		for i := range chars {
			chars[i] = rapid.SampledFrom([]rune{'D', 'o', '7', '-', '_', 'é'}).Draw(t, "char")
		}
		if n > 0 && rapid.IntRange(0, 2).Draw(t, "spoil") == 0 {
			chars[rapid.IntRange(0, n-1).Draw(t, "at")] = rapid.SampledFrom([]rune{'/', ' ', '\t', '\x00', '\u00a0'}).Draw(t, "bad")
		}
		s := string(chars)
		ok := len(chars) >= 1 && len(chars) <= MaxDoorCodeLength && !strings.ContainsFunc(s, func(r rune) bool {
			return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r)
		})
		d, err := NewDoorCode(s)
		if ok != (err == nil) {
			t.Fatalf("NewDoorCode(%q) err = %v, oracle ok=%v", s, err, ok)
		}
		if ok && d.String() != s {
			t.Fatalf("NewDoorCode(%q) = %q", s, d)
		}
		if !ok && (!errors.Is(err, ErrInvalidDoorCode) || d != "") {
			t.Fatalf("NewDoorCode(%q) = %q, %v", s, d, err)
		}
	})
}

// TestAppointmentRehydrateRefusalsProp: a bad state, a negative version, a bad carrier or an
// empty ASN list is refused with its own error and nothing is built.
func TestAppointmentRehydrateRefusalsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := time.Date(2026, 11, 3, 6, 0, 0, 0, time.UTC)
		state, version, carrier, numbers := Booked, int64(0), "ACME Freight", []string{"ASN-1"}
		var want error
		switch rapid.IntRange(0, 4).Draw(t, "fault") {
		case 0:
			state, want = State(rapid.SampledFrom([]string{"", "booked", "NoShow"}).Draw(t, "badState")), ErrInvalidState
		case 1:
			version, want = rapid.Int64Range(-5, -1).Draw(t, "badVersion"), ErrInvalidVersion
		case 2:
			carrier, want = rapid.SampledFrom([]string{"", "   ", strings.Repeat("c", MaxCarrierLength+1), "a\x07b"}).Draw(t, "badCarrier"), ErrInvalidCarrier
		case 3:
			numbers, want = nil, ErrNoAsns
		default:
			carrier = strings.Repeat("c", MaxCarrierLength)
		}
		d, err := Rehydrate(apID, "DOOR-1", carrier, start, start.Add(time.Hour), numbers, state, version)
		if want == nil {
			if err != nil || d.Carrier() != carrier {
				t.Fatalf("Rehydrate at the carrier bound: %v", err)
			}
			return
		}
		if !errors.Is(err, want) || d != nil {
			t.Fatalf("Rehydrate = %v, %v; want %v", d, err, want)
		}
	})
}
