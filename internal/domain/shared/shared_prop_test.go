package shared

import (
	"errors"
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

// Class B (PBT.md): the shared value objects. Each property compares the parser with a naive
// oracle written from the documented rule, plus the round trip of the accepted text.

// rmText draws a text of valid runes whose length sits on the bounds (0, 1, max, max+1) half
// the time, with one invalid rune put in at a random place in a third of the draws, so both the
// length rule and the character rule are hit at their edges.
func rmText(t *rapid.T, valid, invalid string, maxLen int) string {
	n := rapid.OneOf(rapid.SampledFrom([]int{0, 1, maxLen - 1, maxLen, maxLen + 1}), rapid.IntRange(0, maxLen+1)).Draw(t, "len")
	ok := []rune(valid)
	out := make([]rune, n)
	for i := range out {
		out[i] = ok[rapid.IntRange(0, len(ok)-1).Draw(t, "rune")]
	}
	if n > 0 && rapid.IntRange(0, 2).Draw(t, "spoil") == 0 {
		bad := []rune(invalid)
		out[rapid.IntRange(0, n-1).Draw(t, "at")] = bad[rapid.IntRange(0, len(bad)-1).Draw(t, "bad")]
	}
	return string(out)
}

// TestOwnerRefOracleProp: an owner reference is at most 64 bytes of [A-Za-z0-9._-] (empty is
// fleet-owned stock); accepted text comes back unchanged.
func TestOwnerRefOracleProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rmText(t, "azAZ09mM._-", "/ :@`[{~\x00é", MaxOwnerRefLength)
		ok := len(s) <= MaxOwnerRefLength
		for _, c := range []byte(s) {
			ok = ok && strings.IndexByte("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-", c) >= 0
		}
		o, err := NewOwnerRef(s)
		if ok != (err == nil) || (ok && o.String() != s) || (!ok && (!errors.Is(err, ErrInvalidOwnerRef) || o != "")) {
			t.Fatalf("NewOwnerRef(%q) = %q, %v; oracle ok=%v", s, o, err, ok)
		}
	})
}

// TestSKUOracleProp: a SKU is 1..64 characters with no whitespace, control character or '/'.
func TestSKUOracleProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rmText(t, "Sk1-.Ö", "/ \n\x7f\u2003", MaxSKULength)
		runes := []rune(s)
		ok := len(runes) >= 1 && len(runes) <= MaxSKULength && !strings.ContainsFunc(s, func(r rune) bool {
			return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r)
		})
		sku, err := NewSKU(s)
		if ok != (err == nil) || (ok && sku.String() != s) || (!ok && !errors.Is(err, ErrInvalidSKU)) {
			t.Fatalf("NewSKU(%q) = %q, %v; oracle ok=%v", s, sku, err, ok)
		}
	})
}

// TestQuantityAndReasonBoundsProp: a quantity is valid exactly on 1..MaxQuantity; a reason
// exactly when it has at most 200 runes and no control character.
func TestQuantityAndReasonBoundsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		q := rapid.OneOf(rapid.Int64(), rapid.SampledFrom([]int64{-1, 0, 1, MaxQuantity, MaxQuantity + 1})).Draw(t, "q")
		if err := ValidateQuantity(q); (err == nil) != (q >= 1 && q <= MaxQuantity) || (err != nil && !errors.Is(err, ErrInvalidQuantity)) {
			t.Fatalf("ValidateQuantity(%d) = %v", q, err)
		}
		n := rapid.SampledFrom([]int{0, 1, MaxReasonLength - 1, MaxReasonLength, MaxReasonLength + 1}).Draw(t, "n")
		bad := rapid.SampledFrom([]string{"", "", "\n", "\x00", "\u0085"}).Draw(t, "control")
		reason := strings.Repeat("é", n) + bad
		ok := len([]rune(reason)) <= MaxReasonLength && bad == ""
		if err := ValidateReason(reason); (err == nil) != ok || (err != nil && !errors.Is(err, ErrInvalidReason)) {
			t.Fatalf("ValidateReason(%d runes + %q) = %v, oracle ok=%v", n, bad, err, ok)
		}
	})
}

// TestPackLevelRoundTripProp: ParsePackLevel accepts exactly the four levels and String
// returns the parsed text.
func TestPackLevelRoundTripProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.SampledFrom([]string{"EACH", "INNER", "CASE", "PALLET", "each", "", "CASES", " CASE"}).Draw(t, "level")
		l, err := ParsePackLevel(s)
		ok := s == "EACH" || s == "INNER" || s == "CASE" || s == "PALLET"
		if ok != (err == nil) || (ok && l.String() != s) || (!ok && !errors.Is(err, ErrInvalidPackLevel)) {
			t.Fatalf("ParsePackLevel(%q) = %q, %v", s, l, err)
		}
	})
}
