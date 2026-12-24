package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"

	inboundhttp "github.com/claudioed/inbound-receiving/internal/adapters/inbound/http"
	"github.com/claudioed/inbound-receiving/internal/adapters/kafka/cloudevents"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/idgen"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/kafka"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/memory"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// Model-based test of the receiving service (fleet standard section 2.8) on the REAL router:
// the POST commands run the real use cases over the in-memory repositories, the memory
// idempotency store, the advice store, the policy store and one rolling-back unit of work, with
// the real CloudEvents encoder. The model is two flat ASNs (state, version, expected lines),
// their receipts (state, tallies, version), the ACME receiving policy, the outbox length and the
// Idempotency-Key table. Every step is one of:
//   - a command with a fresh key (register-time ASNs; open, receive, close, cancel, declare): the
//     status, the problem slug, the receipt/ASN state and version and the CloudEvents appended to
//     the outbox (type, subject, count; every row decodes as CloudEvents 1.0) match the model;
//   - retry: the previous request again with the same key. A stored answer (2xx or a FINAL
//     problem) replays byte-identically with Idempotency-Replayed: true and appends nothing; a
//     RETRYABLE problem is not stored, so the command runs again;
//   - reuse: a stored key with another request: 409 idempotency-key-reused, nothing changes;
//   - no key: 400 idempotency-key-required, nothing changes.

type rrRig struct {
	router http.Handler
	outbox *memory.OutboxRepo
}

func newRrRig() *rrRig {
	asns, appts, receipts := memory.NewAsnRepo(), memory.NewAppointmentRepo(), memory.NewReceiptRepo()
	skus, doors := memory.NewKnownSkus(), memory.NewDockDoors()
	ob, processed := memory.NewOutboxRepo(), memory.NewProcessedEventRepo()
	policies, advice := memory.NewPolicyRepo(), memory.NewAdviceStore(receipts)
	uow := memory.NewUnitOfWork(asns, appts, receipts, skus, doors, ob, processed, policies, advice)
	clock := &mutableClock{}
	clock.set(startOfDay)
	w := usecases.Writer{
		Asns: asns, Appointments: appts, Receipts: receipts, Policies: policies, Advice: advice,
		Outbox: ob, Encoder: kafka.NewEncoder(), UoW: uow, Clock: clock, IDs: idgen.UUID{},
	}
	s := &inboundhttp.Server{
		RegisterAsn: &usecases.RegisterAsn{Writer: w, SkuMode: usecases.ModePermissive, Skus: skus},
		CancelAsn:   &usecases.CancelAsn{Writer: w}, GetAsn: &usecases.GetAsn{Asns: asns},
		OpenReceipt: &usecases.OpenReceipt{Writer: w}, ReceiveLine: &usecases.ReceiveLine{Writer: w},
		CloseReceipt: &usecases.CloseReceipt{Writer: w}, GetReceipt: &usecases.GetReceipt{Receipts: receipts},
		DeclareReceivingPolicy: &usecases.DeclareReceivingPolicy{Writer: w},
		Idempotency:            memory.NewIdempotencyStore(),
	}
	return &rrRig{router: inboundhttp.NewRouter(s), outbox: ob}
}

type rrResp struct {
	status   int
	body     string
	replayed bool
	etag     string
	json     map[string]any
}

func (r *rrRig) do(method, path, body, key string) rrResp {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	r.router.ServeHTTP(rec, req)
	out := rrResp{status: rec.Code, body: rec.Body.String(), replayed: rec.Header().Get(inboundhttp.IdempotencyReplayedHeader) == "true", etag: rec.Header().Get("ETag")}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.json)
	return out
}

type rrEvent struct{ typ, subject string }

func rrType(entity, name string) string { return cloudevents.Type(entity, name) }

type rrAsn struct {
	number   string
	expected [2]int64
	state    string
	version  int64
}

type rrReceipt struct {
	id            string
	asn           int
	good, damaged [2]int64
	closed        bool
	version       int64
}

// rrOutcome is what the model predicts one fresh command answers.
type rrOutcome struct {
	status int
	slug   string // problem slug, "" on success
	final  bool   // a problem whose replay class is FINAL is stored like a 2xx
	events []rrEvent
	apply  func(rrResp)
}

type rrRequest struct{ method, path, body string }

type rrStored struct {
	req  rrRequest
	resp rrResp
}

type rrHarness struct {
	rig      *rrRig
	cov      *modelCoverage
	asns     [2]rrAsn
	receipts []rrReceipt
	band     *[4]float64 // over, overStop, under, underStop of ACME
	policyV  int64
	outbox   int
	keys     map[string]rrStored
	keySeq   int
	last     *rrRequest
	lastKey  string
}

func newRrHarness(t *rapid.T, cov *modelCoverage) *rrHarness {
	h := &rrHarness{rig: newRrRig(), cov: cov, keys: map[string]rrStored{}}
	for i := range h.asns {
		a := rrAsn{number: fmt.Sprintf("ASN-M%d", i+1), state: "Registered", version: 1}
		a.expected = [2]int64{rapid.Int64Range(1, 6).Draw(t, "expected1"), rapid.Int64Range(1, 6).Draw(t, "expected2")}
		body := fmt.Sprintf(`{"asnNumber":%q,"supplierRef":"ACME","lines":[{"lineNo":1,"sku":"SKU-1","expectedQty":%d},{"lineNo":2,"sku":"SKU-2","expectedQty":%d}]}`, a.number, a.expected[0], a.expected[1])
		resp := h.send(rrRequest{http.MethodPost, "/asns", body}, h.freshKey())
		if resp.status != http.StatusCreated {
			t.Fatalf("register %s: %d %s", a.number, resp.status, resp.body)
		}
		h.expectEvents(t, "register", []rrEvent{{rrType(kafka.EntityAsn, "ASNRegistered"), a.number}})
		h.asns[i] = a
	}
	return h
}

func (h *rrHarness) freshKey() string {
	h.keySeq++
	return fmt.Sprintf("rr-key-%04d", h.keySeq)
}

func (h *rrHarness) send(req rrRequest, key string) rrResp {
	return h.rig.do(req.method, req.path, req.body, key)
}

// expectEvents compares the rows appended to the outbox since the last step with the model:
// each one a valid CloudEvents 1.0 event of the predicted type and subject.
func (h *rrHarness) expectEvents(t *rapid.T, name string, want []rrEvent) {
	msgs := h.rig.outbox.Messages()
	var got []rrEvent
	for _, m := range msgs[h.outbox:] {
		e, err := cloudevents.Decode(m.Value)
		if err != nil {
			t.Fatalf("%s: outbox row is not CloudEvents 1.0: %v", name, err)
		}
		if e.Type() != m.EventType || e.Subject() != m.Subject {
			t.Fatalf("%s: row metadata %s/%s, envelope %s/%s", name, m.EventType, m.Subject, e.Type(), e.Subject())
		}
		got = append(got, rrEvent{e.Type(), e.Subject()})
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: published %v, model %v", name, got, want)
	}
	h.outbox = len(msgs)
}

// fresh sends req with a new key and checks the answer against the model's prediction.
func (h *rrHarness) fresh(t *rapid.T, name string, req rrRequest, o rrOutcome) {
	key := h.freshKey()
	resp := h.send(req, key)
	h.checkOutcome(t, name, resp, o)
	if o.slug == "" || o.final {
		h.keys[key] = rrStored{req: req, resp: resp}
	}
	h.last, h.lastKey = &req, key
}

func (h *rrHarness) checkOutcome(t *rapid.T, name string, resp rrResp, o rrOutcome) {
	if resp.status != o.status || resp.replayed {
		t.Fatalf("%s: %d %s (replayed=%v), model %d %s", name, resp.status, resp.body, resp.replayed, o.status, o.slug)
	}
	if o.slug != "" {
		if typ, _ := resp.json["type"].(string); !strings.HasSuffix(typ, "/"+o.slug) {
			t.Fatalf("%s: problem %s, model %s", name, resp.body, o.slug)
		}
		h.expectEvents(t, name, nil)
		h.cov.ran(name + ":" + o.slug)
		return
	}
	o.apply(resp)
	h.expectEvents(t, name, o.events)
	h.cov.ran(name + ":ok")
}

func rrBad(status int, slug string, final bool) rrOutcome {
	return rrOutcome{status: status, slug: slug, final: final}
}

func (h *rrHarness) openReceiptOf(asn int) int {
	for i, r := range h.receipts {
		if r.asn == asn && !r.closed {
			return i
		}
	}
	return -1
}

func (h *rrHarness) open(t *rapid.T) {
	i := rapid.IntRange(0, 1).Draw(t, "openAsn")
	a := &h.asns[i]
	req := rrRequest{http.MethodPost, "/receipts", fmt.Sprintf(`{"asnNumber":%q}`, a.number)}
	var o rrOutcome
	switch {
	case a.state == "Closed" || a.state == "Cancelled":
		o = rrBad(http.StatusConflict, "asn-not-receivable", false)
	case h.openReceiptOf(i) >= 0:
		o = rrBad(http.StatusConflict, "receipt-already-open", false)
	default:
		// the service mints the receipt id: the published subject is the id of the answer
		evs := []rrEvent{{rrType(kafka.EntityReceipt, "ReceiptOpened"), ""}}
		o = rrOutcome{status: http.StatusCreated, events: evs, apply: func(resp rrResp) {
			id, _ := resp.json["receiptId"].(string)
			evs[0].subject = id
			for _, r := range h.receipts {
				if r.id == id {
					t.Fatalf("open minted a used receipt id %s", id)
				}
			}
			if a.state == "Registered" {
				a.state, a.version = "Receiving", a.version+1
			}
			h.receipts = append(h.receipts, rrReceipt{id: id, asn: i, version: 1})
			h.checkVersion(t, resp, 1)
		}}
	}
	h.fresh(t, "open", req, o)
}

func (h *rrHarness) checkVersion(t *rapid.T, resp rrResp, want int64) {
	if resp.etag != fmt.Sprintf("%q", fmt.Sprint(want)) {
		t.Fatalf("ETag %s, model version %d (%s)", resp.etag, want, resp.body)
	}
}

// drawReceipt picks a receipt the model knows, or an unknown (well-formed) id.
func (h *rrHarness) drawReceipt(t *rapid.T) (int, string) {
	n := len(h.receipts)
	if n == 0 || rapid.IntRange(0, 7).Draw(t, "unknownReceipt") == 0 {
		return -1, "rcpt-00000000-0000-4000-8000-000000000000"
	}
	i := rapid.IntRange(0, n-1).Draw(t, "receipt")
	return i, h.receipts[i].id
}

func (h *rrHarness) receive(t *rapid.T) {
	i, id := h.drawReceipt(t)
	line := rapid.SampledFrom([]int{1, 2, 1, 2, 0, 3}).Draw(t, "line")
	// Boundary quantities: up to the expected total and one over it, so closes land inside, in
	// the override zone and beyond the hard stop of the declared bands.
	rest := int64(1)
	if i >= 0 && line >= 1 && line <= 2 {
		r := h.receipts[i]
		rest = max(h.asns[r.asn].expected[line-1]-r.good[line-1]-r.damaged[line-1], 1)
	}
	qty := rapid.SampledFrom([]int64{1, 2, 3, rest, rest, rest + 1, 0, -1}).Draw(t, "qty")
	cond := rapid.SampledFrom([]string{"Good", "Good", "Good", "Damaged", "Broken"}).Draw(t, "condition")
	req := rrRequest{http.MethodPost, "/receipts/" + id + "/lines", fmt.Sprintf(`{"lineNo":%d,"quantity":%d,"condition":%q}`, line, qty, cond)}
	var o rrOutcome
	switch {
	case cond != "Good" && cond != "Damaged":
		o = rrBad(http.StatusBadRequest, "invalid-condition", true)
	case i < 0:
		o = rrBad(http.StatusNotFound, "receipt-not-found", true)
	case h.receipts[i].closed:
		o = rrBad(http.StatusConflict, "receipt-closed", true)
	case line < 1 || line > 2:
		o = rrBad(http.StatusUnprocessableEntity, "line-not-on-asn", false)
	case qty < 1:
		o = rrBad(http.StatusBadRequest, "invalid-quantity", true)
	default:
		o = rrOutcome{status: http.StatusCreated, events: []rrEvent{{rrType(kafka.EntityReceipt, "ReceiptLineReceived"), id}}, apply: func(resp rrResp) {
			r := &h.receipts[i]
			if cond == "Good" {
				r.good[line-1] += qty
			} else {
				r.damaged[line-1] += qty
			}
			r.version++
			h.checkVersion(t, resp, r.version)
		}}
	}
	h.fresh(t, "receive", req, o)
}

// rrBands are the ACME policies a declaration draws: valid bands and two invalid ones.
var rrBands = [][4]float64{{0, 0.5, 0, 0.5}, {0.25, 0.5, 0.25, 1}, {0, 1, 0, 0}, {0.5, 0.5, 0, 0}, {0, 0, 0, 0}}

func (h *rrHarness) declare(t *rapid.T) {
	b := rapid.SampledFrom(rrBands).Draw(t, "band")
	req := rrRequest{http.MethodPost, "/receiving-policies", fmt.Sprintf(`{"supplierRef":"ACME","overTolerance":%v,"overHardStop":%v,"underTolerance":%v,"underHardStop":%v}`, b[0], b[1], b[2], b[3])}
	if b == rrBands[3] || b == rrBands[4] {
		h.fresh(t, "declare", req, rrBad(http.StatusBadRequest, "invalid-tolerance-band", true))
		return
	}
	status := http.StatusCreated
	if h.band != nil {
		status = http.StatusOK
	}
	h.fresh(t, "declare", req, rrOutcome{status: status, events: []rrEvent{{rrType(kafka.EntityPolicy, "ReceivingPolicyDeclared"), "ACME"}}, apply: func(resp rrResp) {
		h.band = &b
		h.policyV++
		h.checkVersion(t, resp, h.policyV)
	}})
}

// judge is ADR 0026 for one side of one line: "" accepted, else the refusal slug.
func rrJudge(diff, expected int64, tol, stop float64, reason string) string {
	if diff < 1 || stop <= 0 {
		return ""
	}
	v := float64(diff) / float64(expected)
	switch {
	case v <= tol:
		return ""
	case v >= stop:
		return "tolerance-blocked"
	case reason == "":
		return "tolerance-override-required"
	}
	return ""
}

func (h *rrHarness) refusal(r rrReceipt, reason string) string {
	if h.band == nil {
		return ""
	}
	b, a := *h.band, h.asns[r.asn]
	for l := range 2 {
		got := r.good[l] + r.damaged[l]
		if s := rrJudge(a.expected[l]-got, a.expected[l], b[2], b[3], reason); s != "" {
			return s
		}
		if s := rrJudge(got-a.expected[l], a.expected[l], b[0], b[1], reason); s != "" {
			return s
		}
	}
	return ""
}

func (h *rrHarness) closeAct(t *rapid.T) {
	i, id := h.drawReceipt(t)
	reason := rapid.SampledFrom([]string{"", "", "supplier-agreed", "made-up"}).Draw(t, "overrideReason")
	body := ""
	if reason != "" {
		body = fmt.Sprintf(`{"overrideReason":%q}`, reason)
	}
	req := rrRequest{http.MethodPost, "/receipts/" + id + "/closures", body}
	var o rrOutcome
	switch {
	case reason == "made-up":
		o = rrBad(http.StatusBadRequest, "invalid-override-reason", true)
	case i < 0:
		o = rrBad(http.StatusNotFound, "receipt-not-found", true)
	case h.receipts[i].closed:
		o = rrBad(http.StatusConflict, "receipt-closed", true)
	case h.refusal(h.receipts[i], reason) != "":
		o = rrBad(http.StatusConflict, h.refusal(h.receipts[i], reason), false)
	default:
		o = rrOutcome{status: http.StatusOK, events: []rrEvent{
			{rrType(kafka.EntityReceipt, "ReceiptClosed"), id}, {rrType(kafka.EntityReceipt, "ReceivingAdviceIssued"), id},
		}, apply: func(resp rrResp) {
			r := &h.receipts[i]
			r.closed, r.version = true, r.version+1
			a := &h.asns[r.asn]
			a.state, a.version = "Closed", a.version+1
			h.checkVersion(t, resp, r.version)
		}}
	}
	h.fresh(t, "close", req, o)
}

func (h *rrHarness) cancel(t *rapid.T) {
	i := rapid.IntRange(0, 1).Draw(t, "cancelAsn")
	a := &h.asns[i]
	if a.state == "Registered" && rapid.IntRange(0, 2).Draw(t, "cancelNow") != 0 {
		return // cancelling is absorbing: keep most ASNs alive long enough to be received
	}
	req := rrRequest{http.MethodPost, "/asns/" + a.number + "/cancellations", ""}
	var o rrOutcome
	switch a.state {
	case "Receiving":
		o = rrBad(http.StatusConflict, "asn-in-progress", false)
	case "Closed", "Cancelled":
		o = rrBad(http.StatusConflict, "asn-terminal", true)
	default:
		o = rrOutcome{status: http.StatusOK, events: []rrEvent{{rrType(kafka.EntityAsn, "ASNCancelled"), a.number}}, apply: func(resp rrResp) {
			a.state, a.version = "Cancelled", a.version+1
			h.checkVersion(t, resp, a.version)
		}}
	}
	h.fresh(t, "cancel", req, o)
}

// retry re-sends the previous request with its key.
func (h *rrHarness) retry(t *rapid.T) {
	if h.last == nil {
		return
	}
	stored, ok := h.keys[h.lastKey]
	if !ok {
		// a RETRYABLE answer was not stored: the same key runs the command again; nothing
		// changed meanwhile, so it answers the same refusal again, freshly
		resp := h.send(*h.last, h.lastKey)
		if resp.replayed || resp.status < 400 {
			t.Fatalf("retry of an unstored refusal: %d replayed=%v %s", resp.status, resp.replayed, resp.body)
		}
		h.expectEvents(t, "retry", nil)
		h.cov.ran("retry:rerun")
		return
	}
	resp := h.send(*h.last, h.lastKey)
	if !resp.replayed || resp.status != stored.resp.status || resp.body != stored.resp.body {
		t.Fatalf("replay: %d replayed=%v %s, stored %d %s", resp.status, resp.replayed, resp.body, stored.resp.status, stored.resp.body)
	}
	h.expectEvents(t, "retry", nil)
	h.cov.ran("retry:replayed")
}

// reuse sends another request under a stored key.
func (h *rrHarness) reuse(t *rapid.T) {
	for key, s := range h.keys {
		other := rrRequest{http.MethodPost, "/asns/" + h.asns[0].number + "/cancellations", `{"reason":"other request"}`}
		if s.req == other {
			continue
		}
		resp := h.send(other, key)
		if typ, _ := resp.json["type"].(string); resp.status != http.StatusConflict || !strings.HasSuffix(typ, "/idempotency-key-reused") {
			t.Fatalf("reused key: %d %s", resp.status, resp.body)
		}
		h.expectEvents(t, "reuse", nil)
		h.cov.ran("reuse:409")
		return
	}
}

func (h *rrHarness) noKey(t *rapid.T) {
	resp := h.send(rrRequest{http.MethodPost, "/receipts", fmt.Sprintf(`{"asnNumber":%q}`, h.asns[0].number)}, "")
	if typ, _ := resp.json["type"].(string); resp.status != http.StatusBadRequest || !strings.HasSuffix(typ, "/idempotency-key-required") {
		t.Fatalf("no key: %d %s", resp.status, resp.body)
	}
	h.expectEvents(t, "noKey", nil)
	h.cov.ran("noKey:400")
}

// check reads every ASN and receipt back through the API and compares them with the model.
func (h *rrHarness) check(t *rapid.T) {
	for _, a := range h.asns {
		resp := h.rig.do(http.MethodGet, "/asns/"+a.number, "", "")
		if resp.status != http.StatusOK || resp.json["state"] != a.state || resp.json["version"] != float64(a.version) {
			t.Fatalf("GET %s = %d %s, model %s v%d", a.number, resp.status, resp.body, a.state, a.version)
		}
	}
	for _, r := range h.receipts {
		resp := h.rig.do(http.MethodGet, "/receipts/"+r.id, "", "")
		state := "Open"
		if r.closed {
			state = "Closed"
		}
		lines, _ := resp.json["lines"].([]any)
		if resp.status != http.StatusOK || resp.json["state"] != state || len(lines) != 2 {
			t.Fatalf("GET %s = %d %s, model %s", r.id, resp.status, resp.body, state)
		}
		h.checkVersion(t, resp, r.version)
		for l, raw := range lines {
			line, _ := raw.(map[string]any)
			if line["receivedGood"] != float64(r.good[l]) || line["receivedDamaged"] != float64(r.damaged[l]) {
				t.Fatalf("receipt %s line %d = %v, model %d/%d", r.id, l+1, line, r.good[l], r.damaged[l])
			}
		}
	}
}

func (h *rrHarness) states() []string {
	var out []string
	for _, a := range h.asns {
		out = append(out, "asn:"+a.state)
	}
	if h.band != nil {
		out = append(out, "policy")
	}
	return out
}

func runReceivingRouterModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		h := newRrHarness(t, cov)
		cov.repeat(t, map[string]func(*rapid.T){
			"open": h.open, "receive": h.receive, "receive2": h.receive, "close": h.closeAct, "cancel": h.cancel,
			"declare": h.declare, "retry": h.retry, "reuse": h.reuse, "noKey": h.noKey,
		}, h.check, h.states)
	})
}

// TestReceivingRouterModelProp: random command sequences over the real router keep the ASNs,
// the receipts, the outbox and the Idempotency-Key table equal to the model.
func TestReceivingRouterModelProp(t *testing.T) {
	runReceivingRouterModel(t, nil)
}

// TestReceivingRouterModelPropCoverage: every command outcome and replay class happens at the
// default 100 checks (three pooled runs).
func TestReceivingRouterModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 3 {
		runReceivingRouterModel(t, cov)
	}
	cov.require(t, "asn:Receiving", "asn:Closed", "asn:Cancelled", "policy")
	for _, o := range []string{
		"open:ok", "open:receipt-already-open", "open:asn-not-receivable",
		"receive:ok", "receive:invalid-condition", "receive:receipt-not-found", "receive:receipt-closed", "receive:line-not-on-asn", "receive:invalid-quantity",
		"close:ok", "close:receipt-closed", "close:invalid-override-reason", "close:tolerance-blocked", "close:tolerance-override-required",
		"cancel:ok", "cancel:asn-in-progress", "cancel:asn-terminal", "declare:ok", "declare:invalid-tolerance-band",
		"retry:replayed", "retry:rerun", "reuse:409", "noKey:400",
	} {
		if cov.actions[o] == 0 {
			t.Errorf("outcome %s never happened (%v)", o, cov.actions)
		}
	}
	t.Logf("outcomes %v", cov.actions)
}
