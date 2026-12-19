package receipt

import (
	"fmt"
	"reflect"
	"strings"

	"pgregory.net/rapid"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// Carton commands of the Receipt model test: AcceptCarton, ReceiveCases, AssignSscc,
// ReceiveFlatCarton and the three rejections.

// rmResult is what the model predicts a carton command returns.
type rmResult struct {
	accepted bool
	cartons  []rmCartonView
	findings []CartonDiscrepancy
	events   []Event
}

func (h *receiptHarness) raised(fs []CartonDiscrepancy) []Event {
	out := make([]Event, 0, len(fs))
	for _, f := range fs {
		out = append(out, CartonDiscrepancyRaised{Header: h.hdr(), CartonDiscrepancy: f})
	}
	return out
}

func (h *receiptHarness) commitFindings(fs []CartonDiscrepancy) {
	for _, f := range fs {
		h.findings = append(h.findings, CartonFinding{CartonDiscrepancy: f, At: h.now})
	}
}

// rejected is a scan that books nothing: its findings are raised and the version advances.
func (h *receiptHarness) rejected(cartons []rmCartonView, fs ...CartonDiscrepancy) (rmResult, func()) {
	return rmResult{cartons: cartons, findings: fs, events: h.raised(fs)}, func() {
		h.commitFindings(fs)
		h.version++
	}
}

// scan compares a carton command's result with the model and reports whether the command
// was taken (accepted or rejected with findings), so the caller commits the model change.
func (h *receiptHarness) scan(t *rapid.T, name string, res ScanResult, err, want error, exp rmResult) bool {
	if !h.outcome(t, name, err, want) {
		if !reflect.DeepEqual(res, ScanResult{}) {
			t.Fatalf("refused %s returned %+v", name, res)
		}
		return false
	}
	var views []rmCartonView
	for _, c := range res.Cartons {
		views = append(views, rmViewOf(c))
	}
	if res.Accepted != exp.accepted || !reflect.DeepEqual(views, exp.cartons) {
		t.Fatalf("%s: accepted=%v cartons %+v, model %v %+v", name, res.Accepted, views, exp.accepted, exp.cartons)
	}
	if (len(res.Discrepancies) > 0 || len(exp.findings) > 0) && !reflect.DeepEqual(res.Discrepancies, exp.findings) {
		t.Fatalf("%s findings\n got %+v\nwant %+v", name, res.Discrepancies, exp.findings)
	}
	sameEvents(t, name, res.Events, exp.events)
	for _, f := range exp.findings {
		h.cov.ran("finding:" + string(f.Kind))
	}
	if !exp.accepted {
		h.cov.ran("reject:" + name + ":" + string(exp.findings[0].Kind))
	}
	return true
}

// drawLedger picks a ledger entry that has an SSCC (-1: a fresh SSCC).
func (h *receiptHarness) drawLedger(t *rapid.T) int {
	var idx []int
	for i, c := range h.cartons {
		switch {
		case c.sscc.IsZero():
		case c.accepted:
			idx = append(idx, i)
		default:
			idx = append(idx, i, i, i)
		}
	}
	idx = append(idx, -1)
	return rapid.SampledFrom(idx).Draw(t, "ledger")
}

func (h *receiptHarness) freshSSCC() gs1.SSCC {
	h.serial++
	return rmSSCC(h.serial)
}

func (h *receiptHarness) lineOf(sku shared.SKU) int {
	for i, l := range h.lines {
		if l.sku == sku {
			return i + 1
		}
	}
	return 0
}

func (h *receiptHarness) ledgerIndex(s gs1.SSCC) int {
	for i, c := range h.cartons {
		if c.sscc == s {
			return i
		}
	}
	return -1
}

func rmDrawLabel(t *rapid.T) LabelData {
	return rapid.SampledFrom([]LabelData{{}, {Serial: "S1", PurchaseOrder: "PO-7"}, {Expiry: "2027-05-31"}}).Draw(t, "label")
}

func (h *receiptHarness) accept(t *rapid.T) {
	idx := h.drawLedger(t)
	in := CartonScan{Condition: rmDrawCond(t), ReceivedElsewhere: rapid.IntRange(0, 9).Draw(t, "elsewhere") == 0, Label: rmDrawLabel(t)}
	if idx < 0 {
		in.SSCC = h.freshSSCC()
	} else {
		in.SSCC = h.cartons[idx].sscc
		h.decorate(t, &in, h.cartons[idx])
	}
	if rapid.Bool().Draw(t, "limits") {
		in.Limits = CartonLimits{MaxGrossWeightG: 1000, MaxLongestSideMm: 600}
		in.Declared = DeclaredCarton{
			GrossWeightG:  rapid.SampledFrom([]int64{0, 1000, 1001}).Draw(t, "weight"),
			LongestSideMm: rapid.SampledFrom([]int64{0, 600, 601}).Draw(t, "side"),
		}
	}
	h.tick()
	exp, commit, want := h.predictAccept(in, idx)
	res, err := h.r.AcceptCarton(in, h.at())
	if h.scan(t, "accept", res, err, want, exp) {
		commit()
	}
}

// decorate draws what the label, the PackagingView and an audit count say about a ledger
// carton: correct facts, or one contradiction at a time.
func (h *receiptHarness) decorate(t *rapid.T, in *CartonScan, c rmCarton) {
	sku, qty := c.contents[0].SKU, rmQty(c.contents)
	l := h.lines[c.contents[0].LineNo-1]
	if c.kind == asn.CartonMixed {
		if rapid.Bool().Draw(t, "mixedPack") {
			in.CasePacks = map[shared.SKU]CasePack{sku: {GTIN: l.pack, UnitsPerPack: 99}}
		}
		if rapid.IntRange(0, 2).Draw(t, "audit") != 0 {
			in.Counted = h.drawCount(t, c)
		}
		return
	}
	switch rapid.IntRange(0, 9).Draw(t, "labelFault") {
	case 0:
		in.LabelContentGTIN = rmGTIN("300012345", 1) // resolves to no SKU
	case 1:
		in.LabelContentGTIN, in.LabelContentSKU = rmGTIN("100012345", 7), rmUnknown
	case 2:
		in.LabelCount = qty + 1
	case 3:
		in.CasePacks = map[shared.SKU]CasePack{sku: {GTIN: l.pack, UnitsPerPack: qty + 1}}
	case 4:
		in.Counted = []CountedContent{{SKU: sku, Qty: qty}}
	default:
		if rapid.Bool().Draw(t, "withLabel") {
			in.LabelContentGTIN, in.LabelContentSKU, in.LabelCount = l.each, sku, qty
		}
		if rapid.Bool().Draw(t, "withPack") {
			in.CasePacks = map[shared.SKU]CasePack{sku: {GTIN: l.pack, UnitsPerPack: qty}}
		}
	}
}

func rmQty(cs []CartonContent) int64 {
	var n int64
	for _, x := range cs {
		n += x.Qty
	}
	return n
}

// drawCount is an audit count of a mixed carton: per manifest SKU the right count or one off,
// plus at most one fault (repeated SKU, negative count, unknown SKU, a SKU of another line).
// Observation O1 (PBT.md): a count of zero for every SKU is accepted and leaves an Accepted
// carton without contents that Rehydrate refuses, so the generator keeps one count positive.
func (h *receiptHarness) drawCount(t *rapid.T, c rmCarton) []CountedContent {
	var out []CountedContent
	var total int64
	for _, m := range c.contents {
		q := rapid.SampledFrom([]int64{m.Qty, m.Qty, m.Qty - 1, m.Qty + 1, 0}).Draw(t, "count")
		out = append(out, CountedContent{SKU: m.SKU, Qty: q})
		total += q
	}
	if total == 0 {
		out[0].Qty = c.contents[0].Qty
	}
	switch rapid.IntRange(0, 6).Draw(t, "countFault") {
	case 0:
		out = append(out, CountedContent{SKU: out[0].SKU, Qty: 1})
	case 1:
		out[0].Qty = -1
	case 2, 3:
		out = append(out, CountedContent{SKU: rmUnknown, Qty: 1})
	case 4, 5:
		for i, l := range h.lines {
			if !rmListed(c.contents, l.sku) {
				out = append(out, CountedContent{SKU: l.sku, GTIN: h.lines[i].each, Qty: rapid.Int64Range(0, 2).Draw(t, "extra")})
				break
			}
		}
	}
	return out
}

func rmListed(cs []CartonContent, sku shared.SKU) bool {
	for _, x := range cs {
		if x.SKU == sku {
			return true
		}
	}
	return false
}

func (h *receiptHarness) predictAccept(in CartonScan, idx int) (rmResult, func(), error) {
	switch {
	case h.closed:
		return rmResult{}, nil, ErrReceiptClosed
	case !rmCondValid(in.Condition):
		return rmResult{}, nil, ErrInvalidCondition
	case idx >= 0 && h.cartons[idx].accepted:
		exp, commit := h.rejected([]rmCartonView{h.cartons[idx].view()}, CartonDiscrepancy{Kind: KindDuplicateSscc, SSCC: in.SSCC})
		return exp, commit, nil
	case in.ReceivedElsewhere:
		exp, commit := h.rejected(nil, CartonDiscrepancy{Kind: KindDuplicateSscc, SSCC: in.SSCC})
		return exp, commit, nil
	case idx < 0:
		exp, commit := h.rejected(nil, CartonDiscrepancy{Kind: KindUnexpectedCarton, SSCC: in.SSCC})
		return exp, commit, nil
	}
	c := h.cartons[idx]
	if len(in.Counted) > 0 && c.kind != asn.CartonMixed {
		return rmResult{}, nil, ErrCountedContentsNotMixed
	}
	if fs := h.labelFindings(c, in); len(fs) > 0 {
		exp, commit := h.rejected(nil, fs...)
		return exp, commit, nil
	}
	contents, findings, err := h.audit(c, in)
	if err != nil {
		return rmResult{}, nil, err
	}
	return h.acceptManifest(idx, in, contents, findings)
}

// labelFindings: a homogeneous carton must agree with its label's content GTIN and count and
// with the active CASE level of its SKU.
func (h *receiptHarness) labelFindings(c rmCarton, in CartonScan) []CartonDiscrepancy {
	if c.kind != asn.CartonHomogeneousCase {
		return nil
	}
	sku, qty := c.contents[0].SKU, rmQty(c.contents)
	var out []CartonDiscrepancy
	switch {
	case in.LabelContentGTIN.IsZero():
	case in.LabelContentSKU == "":
		out = append(out, CartonDiscrepancy{Kind: KindUnknownGtin, SSCC: in.SSCC, Actual: in.LabelContentGTIN.String()})
	case in.LabelContentSKU != sku:
		out = append(out, CartonDiscrepancy{Kind: KindMixedCaseDeclaredAsCasePack, SSCC: in.SSCC, Expected: string(sku), Actual: string(in.LabelContentSKU)})
	}
	if in.LabelCount != 0 && in.LabelCount != qty {
		out = append(out, CartonDiscrepancy{Kind: KindCaseQtyMismatch, SSCC: in.SSCC, Expected: fmt.Sprint(qty), Actual: fmt.Sprint(in.LabelCount)})
	}
	if p, ok := in.CasePacks[sku]; ok && p.UnitsPerPack != qty {
		out = append(out, CartonDiscrepancy{Kind: KindCaseQtyMismatch, SSCC: in.SSCC, Expected: fmt.Sprint(p.UnitsPerPack), Actual: fmt.Sprint(qty)})
	}
	return out
}

func rmCountOf(counted []CountedContent, sku shared.SKU) int64 {
	for _, x := range counted {
		if x.SKU == sku {
			return x.Qty
		}
	}
	return 0
}

func rmMismatch(s gs1.SSCC, sku shared.SKU, expected, actual int64) CartonDiscrepancy {
	return CartonDiscrepancy{Kind: KindMixedCartonContentMismatch, SSCC: s, Expected: fmt.Sprintf("%s:%d", sku, expected), Actual: fmt.Sprintf("%s:%d", sku, actual)}
}

// audit: without a count the manifest is received; with one the COUNTED quantities are, and
// every SKU whose count differs from the manifest is a finding.
func (h *receiptHarness) audit(c rmCarton, in CartonScan) ([]CartonContent, []CartonDiscrepancy, error) {
	if len(in.Counted) == 0 {
		return append([]CartonContent(nil), c.contents...), nil, nil
	}
	for i, x := range in.Counted {
		if x.Qty < 0 || rmListedCount(in.Counted[:i], x.SKU) {
			return nil, nil, ErrInvalidCount
		}
	}
	var contents []CartonContent
	var findings []CartonDiscrepancy
	for _, m := range c.contents {
		got := rmCountOf(in.Counted, m.SKU)
		if got != m.Qty {
			findings = append(findings, rmMismatch(in.SSCC, m.SKU, m.Qty, got))
		}
		if got > 0 {
			m.Qty = got
			contents = append(contents, m)
		}
	}
	for _, x := range in.Counted {
		if rmListed(c.contents, x.SKU) {
			continue
		}
		lineNo := h.lineOf(x.SKU)
		if lineNo == 0 {
			return nil, nil, ErrLineNotOnAsn
		}
		if x.Qty > 0 {
			findings = append(findings, rmMismatch(in.SSCC, x.SKU, 0, x.Qty))
			contents = append(contents, CartonContent{LineNo: lineNo, SKU: x.SKU, GTIN: x.GTIN, Qty: x.Qty})
		}
	}
	return contents, findings, nil
}

func rmListedCount(cs []CountedContent, sku shared.SKU) bool {
	for _, x := range cs {
		if x.SKU == sku {
			return true
		}
	}
	return false
}

// book applies contents to a copy of the lines; any unit count the line rules refuse refuses
// the whole carton.
func (h *receiptHarness) book(contents []CartonContent, c Condition) ([]rmLine, error) {
	lines := append([]rmLine(nil), h.lines...)
	for _, x := range contents {
		if err := rmPredictBook(lines[x.LineNo-1], x.Qty); err != nil {
			return nil, err
		}
		rmAdd(&lines[x.LineNo-1], x.Qty, c)
	}
	return lines, nil
}

func rmOverLimit(in CartonScan) []CartonDiscrepancy {
	var exp, act []string
	if in.Limits.MaxGrossWeightG > 0 && in.Declared.GrossWeightG > in.Limits.MaxGrossWeightG {
		exp, act = append(exp, fmt.Sprintf("grossWeightG:%d", in.Limits.MaxGrossWeightG)), append(act, fmt.Sprintf("grossWeightG:%d", in.Declared.GrossWeightG))
	}
	if in.Limits.MaxLongestSideMm > 0 && in.Declared.LongestSideMm > in.Limits.MaxLongestSideMm {
		exp, act = append(exp, fmt.Sprintf("longestSideMm:%d", in.Limits.MaxLongestSideMm)), append(act, fmt.Sprintf("longestSideMm:%d", in.Declared.LongestSideMm))
	}
	if len(exp) == 0 {
		return nil
	}
	return []CartonDiscrepancy{{Kind: KindCartonOverLimit, SSCC: in.SSCC, Expected: strings.Join(exp, ","), Actual: strings.Join(act, ",")}}
}

func (h *receiptHarness) acceptManifest(idx int, in CartonScan, contents []CartonContent, findings []CartonDiscrepancy) (rmResult, func(), error) {
	lines, err := h.book(contents, in.Condition)
	if err != nil {
		return rmResult{}, nil, err
	}
	c := h.cartons[idx]
	var events []Event
	for i, x := range contents {
		ev := ReceiptLineReceived{Header: h.hdr(), LineNo: x.LineNo, SKU: x.SKU, Quantity: x.Qty, Condition: in.Condition, OwnerRef: h.owner, SSCC: in.SSCC}
		if p, ok := in.CasePacks[x.SKU]; ok && c.kind == asn.CartonHomogeneousCase {
			ev.PackGTIN, ev.Cases = p.GTIN, 1
		}
		events = append(events, ev)
		contents[i].Condition = in.Condition
	}
	c.accepted, c.contents, c.at, c.label = true, contents, h.now, in.Label
	events = append(events, h.cartonReceived(c))
	findings = append(findings, rmOverLimit(in)...)
	events = append(events, h.raised(findings)...)
	audited := len(in.Counted) > 0
	return rmResult{accepted: true, cartons: []rmCartonView{c.view()}, findings: findings, events: events}, func() {
		h.lines, h.cartons[idx] = lines, c
		h.commitFindings(findings)
		h.lastAt, h.version = h.now, h.version+1
		if audited {
			h.cov.ran("ok:accept:audit")
		}
	}, nil
}

func (h *receiptHarness) cartonReceived(c rmCarton) ReceiptCartonReceived {
	v := c.view()
	return ReceiptCartonReceived{
		Header: h.hdr(), OwnerRef: h.owner, SSCC: c.sscc, ParentSSCC: c.parent, Sealed: true, LPN: c.lpn,
		Contents: v.Contents, SSCCSource: v.Source, Label: c.label,
	}
}

// drawCaseScan draws a case-GTIN scan of the model's lines, with one inconsistency at a time.
func (h *receiptHarness) drawCaseScan(t *rapid.T) (CaseScan, int) {
	i := rapid.IntRange(0, len(h.lines)).Draw(t, "caseLine")
	in := CaseScan{
		SKU: rmUnknown, Pack: CasePack{GTIN: rmGTIN("200012345", 9), UnitsPerPack: rapid.SampledFrom([]int64{1, 2, 3, 3, 0}).Draw(t, "unitsPerPack")},
		ChildGTIN: rmGTIN("100012345", 9), Cases: rapid.SampledFrom([]int64{1, 1, 2, 3, 0, MaxCasesPerScan + 1}).Draw(t, "cases"),
		Condition: rmDrawCond(t), Lot: rmLot, Expiry: rmExpiry, Label: rmDrawLabel(t),
	}
	if i < len(h.lines) {
		in.SKU, in.Pack.GTIN, in.ChildGTIN = h.lines[i].sku, h.lines[i].pack, h.lines[i].each
	}
	return in, i + 1
}

func (h *receiptHarness) lpns(n int64) []string {
	out := make([]string, 0, n)
	for range min(n, 3) {
		h.lpnSeq++
		out = append(out, fmt.Sprintf("LPN-%04d", h.lpnSeq))
	}
	return out
}

func (h *receiptHarness) cases(t *rapid.T) {
	in, lineNo := h.drawCaseScan(t)
	in.LPNs = h.lpns(in.Cases)
	if rapid.IntRange(0, 7).Draw(t, "lpnFault") == 0 {
		in.LPNs = append(in.LPNs, "LPN-EXTRA")
	}
	want := error(nil)
	if rapid.IntRange(0, 9).Draw(t, "assignedOnCases") == 0 {
		in.AssignedSSCC, want = h.freshSSCC(), ErrScanMismatch
	}
	h.tick()
	exp, commit := rmResult{}, func() {}
	if want == nil {
		exp, commit, want = h.predictCases(in, lineNo)
	}
	res, err := h.r.ReceiveCases(in, h.at())
	if h.scan(t, "cases", res, err, want, exp) {
		commit()
	}
}

func (h *receiptHarness) assign(t *rapid.T) {
	in, lineNo := h.drawCaseScan(t)
	in.Cases = 1
	idx := h.drawLedger(t)
	in.AssignedSSCC = h.freshSSCC()
	if idx >= 0 {
		in.AssignedSSCC = h.cartons[idx].sscc
	}
	in.LPNs = []string{in.AssignedSSCC.String()}
	shape := rapid.IntRange(0, 7).Draw(t, "assignShape")
	switch shape {
	case 0:
		in.Cases = 2
	case 1:
		in.LPNs = []string{"LPN-OTHER"}
	}
	h.tick()
	want, exp, commit := ErrScanMismatch, rmResult{}, func() {}
	if shape > 1 && idx < 0 {
		exp, commit, want = h.predictCases(in, lineNo)
	}
	res, err := h.r.AssignSscc(in, h.at())
	if h.scan(t, "assign", res, err, want, exp) {
		commit()
	}
}

// predictCases: Cases x UnitsPerPack eaches booked by one line event, one sealed carton per
// case, and UnlabelledCarton per case when the ledger already holds an SSCC-labelled carton.
func (h *receiptHarness) predictCases(in CaseScan, lineNo int) (rmResult, func(), error) {
	switch {
	case h.closed:
		return rmResult{}, nil, ErrReceiptClosed
	case !rmCondValid(in.Condition):
		return rmResult{}, nil, ErrInvalidCondition
	case in.Cases < 1 || in.Cases > MaxCasesPerScan:
		return rmResult{}, nil, ErrInvalidCases
	case int64(len(in.LPNs)) != in.Cases:
		return rmResult{}, nil, ErrScanMismatch
	case lineNo > len(h.lines):
		return rmResult{}, nil, ErrLineNotOnAsn
	case in.Pack.UnitsPerPack < 1:
		return rmResult{}, nil, shared.ErrInvalidQuantity
	}
	qty := in.Cases * in.Pack.UnitsPerPack
	lines, err := h.book([]CartonContent{{LineNo: lineNo, Qty: qty}}, in.Condition)
	if err != nil {
		return rmResult{}, nil, err
	}
	labelled := h.ledgerLabelled()
	exp := rmResult{accepted: true, events: []Event{ReceiptLineReceived{
		Header: h.hdr(), LineNo: lineNo, SKU: in.SKU, Quantity: qty, Condition: in.Condition, OwnerRef: h.owner,
		PackGTIN: in.Pack.GTIN, Cases: in.Cases, SSCC: in.AssignedSSCC,
	}}}
	var added []rmCarton
	for _, lpn := range in.LPNs {
		c := rmCarton{
			lpn: lpn, sscc: in.AssignedSSCC, kind: asn.CartonHomogeneousCase, accepted: true, receiver: !in.AssignedSSCC.IsZero(), at: h.now, label: in.Label,
			contents: []CartonContent{{LineNo: lineNo, SKU: in.SKU, GTIN: in.ChildGTIN, Qty: in.Pack.UnitsPerPack, Lot: rmLot, Expiry: rmExpiry, Condition: in.Condition}},
		}
		added = append(added, c)
		exp.cartons = append(exp.cartons, c.view())
		exp.events = append(exp.events, h.cartonReceived(c))
		if labelled {
			exp.findings = append(exp.findings, CartonDiscrepancy{Kind: KindUnlabelledCarton, Actual: lpn})
		}
	}
	exp.events = append(exp.events, h.raised(exp.findings)...)
	return exp, func() {
		h.lines, h.cartons = lines, append(h.cartons, added...)
		h.commitFindings(exp.findings)
		h.lastAt, h.version = h.now, h.version+1
	}, nil
}

// ledgerLabelled pins today's rule for UnlabelledCarton: the ledger holds a carton with an
// SSCC. Observation O2 (PBT.md): on a FLAT ASN that is also true after a flat-carton scan or an
// assigned SSCC, so later case scans raise UnlabelledCarton although no label was promised.
func (h *receiptHarness) ledgerLabelled() bool {
	for _, c := range h.cartons {
		if !c.sscc.IsZero() {
			return true
		}
	}
	return false
}

func (h *receiptHarness) flat(t *rapid.T) {
	idx := h.drawLedger(t)
	in := CartonScan{Condition: rmDrawCond(t), ReceivedElsewhere: rapid.IntRange(0, 9).Draw(t, "flatElsewhere") == 0, Label: rmDrawLabel(t)}
	in.SSCC = h.freshSSCC()
	if idx >= 0 {
		in.SSCC = h.cartons[idx].sscc
	}
	i := rapid.IntRange(0, len(h.lines)+1).Draw(t, "flatLine")
	switch {
	case i < len(h.lines):
		in.LabelContentGTIN, in.LabelContentSKU = h.lines[i].each, h.lines[i].sku
	case i == len(h.lines):
		in.LabelContentGTIN = rmGTIN("300012345", 2) // resolves to no line
	}
	in.LabelCount = rapid.SampledFrom([]int64{0, 0, 1, 2, -1}).Draw(t, "flatCount")
	h.tick()
	exp, commit, want := h.predictFlat(in)
	res, err := h.r.ReceiveFlatCarton(in, h.at())
	if h.scan(t, "flat", res, err, want, exp) {
		commit()
	}
}

func (h *receiptHarness) predictFlat(in CartonScan) (rmResult, func(), error) {
	idx := h.ledgerIndex(in.SSCC)
	switch {
	case h.closed:
		return rmResult{}, nil, ErrReceiptClosed
	case !rmCondValid(in.Condition):
		return rmResult{}, nil, ErrInvalidCondition
	case idx >= 0:
		exp, commit := h.rejected([]rmCartonView{h.cartons[idx].view()}, CartonDiscrepancy{Kind: KindDuplicateSscc, SSCC: in.SSCC})
		return exp, commit, nil
	case in.ReceivedElsewhere:
		exp, commit := h.rejected(nil, CartonDiscrepancy{Kind: KindDuplicateSscc, SSCC: in.SSCC})
		return exp, commit, nil
	case in.LabelContentGTIN.IsZero():
		exp, commit := h.rejected(nil, CartonDiscrepancy{Kind: KindMissingContentGtin, SSCC: in.SSCC})
		return exp, commit, nil
	case h.lineOf(in.LabelContentSKU) == 0:
		exp, commit := h.rejected(nil, CartonDiscrepancy{Kind: KindUnknownGtin, SSCC: in.SSCC, Actual: in.LabelContentGTIN.String()})
		return exp, commit, nil
	}
	qty, lineNo := in.LabelCount, h.lineOf(in.LabelContentSKU)
	if qty == 0 {
		qty = 1 // a label without AI 37 is one unit
	}
	lines, err := h.book([]CartonContent{{LineNo: lineNo, Qty: qty}}, in.Condition)
	if err != nil {
		return rmResult{}, nil, err
	}
	c := rmCarton{
		lpn: in.SSCC.String(), sscc: in.SSCC, kind: asn.CartonHomogeneousCase, accepted: true, at: h.now, label: in.Label,
		contents: []CartonContent{{LineNo: lineNo, SKU: in.LabelContentSKU, GTIN: in.LabelContentGTIN, Qty: qty, Condition: in.Condition}},
	}
	events := []Event{
		ReceiptLineReceived{Header: h.hdr(), LineNo: lineNo, SKU: in.LabelContentSKU, Quantity: qty, Condition: in.Condition, OwnerRef: h.owner, SSCC: in.SSCC},
		h.cartonReceived(c),
	}
	return rmResult{accepted: true, cartons: []rmCartonView{c.view()}, events: events}, func() {
		h.lines, h.cartons = lines, append(h.cartons, c)
		h.lastAt, h.version = h.now, h.version+1
	}, nil
}

// reject: an unknown GTIN, a non-compliant label or a wrong destination books nothing and
// raises its finding.
func (h *receiptHarness) reject(t *rapid.T) {
	kind := rapid.IntRange(0, 2).Draw(t, "rejectKind")
	h.tick()
	var res ScanResult
	var err error
	var f CartonDiscrepancy
	switch kind {
	case 0:
		g := rmGTIN("400012345", 3)
		res, err = h.r.RejectUnknownGtin(g, h.at())
		f = CartonDiscrepancy{Kind: KindUnknownGtin, Actual: g.String()}
	case 1:
		v := LabelViolation{Reason: rapid.SampledFrom(AllLabelReasons()).Draw(t, "labelReason"), Scanned: "]C1BAD"}
		res, err = h.r.RejectLabel(v, rmSupplier, h.at())
		f = CartonDiscrepancy{Kind: KindLabelNonCompliant, Expected: string(v.Reason), Actual: v.Scanned, SupplierRef: rmSupplier}
	default:
		s := rapid.SampledFrom([]gs1.SSCC{{}, rmSSCC(77)}).Draw(t, "destinationSSCC")
		res, err = h.r.RejectDestination(s, rmGLN(5), rmSupplier, h.at())
		f = CartonDiscrepancy{Kind: KindWrongDestination, SSCC: s, Actual: rmGLN(5).String(), SupplierRef: rmSupplier}
	}
	want, exp, commit := error(nil), rmResult{}, func() {}
	if h.closed {
		want = ErrReceiptClosed
	} else {
		exp, commit = h.rejected(nil, f)
	}
	if h.scan(t, "reject", res, err, want, exp) {
		commit()
	}
}
