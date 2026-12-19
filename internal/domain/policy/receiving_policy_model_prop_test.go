package policy

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// The ReceivingPolicy model test (fleet standard section 2). The aggregate's only command is
// Declare, the create-or-replace of the policy of one (owner, supplier) key against the
// version the caller loaded. The model is a map from key to the declared band, version and
// declaration time; declarations draw valid and invalid keys, versions and bands (unset, equal
// ends, inverted, above 1, negative, NaN), and the invariant rebuilds every stored policy from
// its persisted shape.

var pmZone = time.FixedZone("pm-07", -7*60*60)

type pmKey struct{ owner, supplier string }

type pmEntry struct {
	band    BandInput
	version int64
	at      time.Time
	p       *ReceivingPolicy
}

type pmHarness struct {
	cov      *modelCoverage
	policies map[pmKey]pmEntry
	now      time.Time
}

var (
	pmOwners    = []string{"", "", "tenant-a", "bad owner!", strings.Repeat("o", shared.MaxOwnerRefLength+1)}
	pmSuppliers = []string{"ACME", "ACME", "GLOBEX", "", "   ", "ac\x01me", strings.Repeat("s", maxSupplierRefLength), strings.Repeat("s", maxSupplierRefLength+1)}
	pmSides     = [][2]float64{{0, 0}, {0, 0.5}, {0.1, 0.25}, {0.25, 1}, {0.3, 0.3}, {0.5, 0.2}, {0.1, 1.5}, {-0.1, 0.5}, {math.NaN(), 0.5}, {0, math.Inf(1)}}
)

// pmValidSide is ADR 0026 for one side: unset (both zero), or 0 <= tolerance < hard stop <= 1.
func pmValidSide(s [2]float64) (set, ok bool) {
	if s[0] == 0 && s[1] == 0 {
		return false, true
	}
	return true, s[0] >= 0 && s[0] < s[1] && s[1] <= 1
}

func pmPredict(owner, supplier string, over, under [2]float64, loaded int64) error {
	if strings.TrimSpace(supplier) == "" || len([]rune(supplier)) > maxSupplierRefLength || strings.ContainsRune(supplier, '\x01') {
		return asn.ErrInvalidSupplierRef
	}
	if len(owner) > shared.MaxOwnerRefLength || strings.Contains(owner, " ") || strings.Contains(owner, "!") {
		return shared.ErrInvalidOwnerRef
	}
	if loaded < 0 {
		return ErrInvalidVersion
	}
	overSet, overOK := pmValidSide(over)
	underSet, underOK := pmValidSide(under)
	if (!overSet && !underSet) || !overOK || !underOK {
		return ErrInvalidBand
	}
	return nil
}

func (h *pmHarness) declare(t *rapid.T) {
	key := pmKey{rapid.SampledFrom(pmOwners).Draw(t, "owner"), rapid.SampledFrom(pmSuppliers).Draw(t, "supplier")}
	over := rapid.SampledFrom(pmSides).Draw(t, "over")
	under := rapid.SampledFrom(pmSides).Draw(t, "under")
	current := h.policies[key].version
	loaded := rapid.SampledFrom([]int64{current, current, current, -1, current + 2}).Draw(t, "loadedVersion")
	h.now = h.now.Add(time.Duration(rapid.IntRange(0, 90).Draw(t, "seconds")) * time.Second)
	band := BandInput{Over: over[0], OverStop: over[1], Under: under[0], UnderStop: under[1]}
	p, ev, err := Declare(key.owner, key.supplier, band, loaded, h.now.In(pmZone))
	want := pmPredict(key.owner, key.supplier, over, under, loaded)
	if want != nil {
		if !errors.Is(err, want) || p != nil || !reflect.DeepEqual(ev, ReceivingPolicyDeclared{}) {
			t.Fatalf("Declare(%q, %q, %+v, %d) = %v %+v %v, model refuses with %v", key.owner, key.supplier, band, loaded, p, ev, err, want)
		}
		h.cov.ran("err:" + want.Error()[:20])
		return
	}
	if err != nil {
		t.Fatalf("Declare(%q, %q, %+v, %d): %v, model accepts", key.owner, key.supplier, band, loaded, err)
	}
	wantEv := ReceivingPolicyDeclared{SupplierRef: key.supplier, OwnerRef: shared.OwnerRef(key.owner), BandInput: band, Version: loaded + 1, DeclaredAt: h.now}
	if !reflect.DeepEqual(ev, wantEv) {
		t.Fatalf("event %+v, model %+v", ev, wantEv)
	}
	h.cov.ran("ok:declare")
	if current > 0 {
		h.cov.ran("ok:replace")
	}
	h.policies[key] = pmEntry{band: band, version: loaded + 1, at: h.now, p: p}
}

// restoreUndated: a stored policy without a declaration time is refused.
func (h *pmHarness) restoreUndated(t *rapid.T) {
	for _, e := range h.policies {
		ps := e.p.Persisted()
		ps.DeclaredAt = time.Time{}
		if _, err := Rehydrate(ps); !errors.Is(err, ErrInvalidDeclaredAt) {
			t.Fatalf("Rehydrate without DeclaredAt: %v", err)
		}
		ps.DeclaredAt, ps.Version = e.at, 0
		if _, err := Rehydrate(ps); !errors.Is(err, ErrInvalidVersion) {
			t.Fatalf("Rehydrate at version 0: %v", err)
		}
		return
	}
}

type pmView struct {
	Owner                            shared.OwnerRef
	Supplier, Key                    string
	Over, OverStop, Under, UnderStop float64
	DeclaredAt                       time.Time
	Version                          int64
}

func pmViewOf(p *ReceivingPolicy) pmView {
	return pmView{p.OwnerRef(), p.SupplierRef(), p.Key(), p.OverTolerance(), p.OverHardStop(), p.UnderTolerance(), p.UnderHardStop(), p.DeclaredAt(), p.Version()}
}

func (k pmKey) lookup() string {
	if k.owner == "" {
		return k.supplier
	}
	return k.owner + "/" + k.supplier
}

// check: every declared policy's getters equal the model, and so does its rebuilt copy.
func (h *pmHarness) check(t *rapid.T) {
	for k, e := range h.policies {
		want := pmView{shared.OwnerRef(k.owner), k.supplier, k.lookup(), e.band.Over, e.band.OverStop, e.band.Under, e.band.UnderStop, e.at, e.version}
		if got := pmViewOf(e.p); got != want {
			t.Fatalf("policy %v = %+v, model %+v", k, got, want)
		}
		back, err := Rehydrate(e.p.Persisted())
		if err != nil {
			t.Fatalf("Rehydrate(Persisted()) refused a declared policy: %v", err)
		}
		if got := pmViewOf(back); got != want || back.Persisted() != e.p.Persisted() {
			t.Fatalf("restored policy %v = %+v, model %+v", k, got, want)
		}
	}
}

func (h *pmHarness) states() []string {
	var out []string
	for k, e := range h.policies {
		if e.version > 1 {
			out = append(out, "replaced")
		}
		if k.owner != "" {
			out = append(out, "client")
		}
		if e.band.OverStop == 0 || e.band.UnderStop == 0 {
			out = append(out, "oneSided")
		}
	}
	return out
}

func runPolicyModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		h := &pmHarness{cov: cov, policies: map[pmKey]pmEntry{}, now: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}
		cov.repeat(t, map[string]func(*rapid.T){"declare": h.declare, "restoreUndated": h.restoreUndated}, h.check, h.states)
	})
}

// TestReceivingPolicyModelProp: random declarations, valid and invalid, keep every policy key
// equal to its model (band, version = loaded + 1, declaration time in UTC, lookup key).
func TestReceivingPolicyModelProp(t *testing.T) {
	runPolicyModel(t, nil)
}

// TestReceivingPolicyModelPropCoverage: replacements, client keys, one-sided bands and every
// refusal happen at the default 100 checks.
func TestReceivingPolicyModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runPolicyModel(t, cov)
	cov.require(t, "replaced", "client", "oneSided")
	for _, e := range []error{asn.ErrInvalidSupplierRef, shared.ErrInvalidOwnerRef, ErrInvalidVersion, ErrInvalidBand} {
		if cov.actions["err:"+e.Error()[:20]] == 0 {
			t.Errorf("refusal %v never happened (%v)", e, cov.actions)
		}
	}
	if cov.actions["ok:replace"] == 0 {
		t.Errorf("no replacement was declared (%v)", cov.actions)
	}
}
