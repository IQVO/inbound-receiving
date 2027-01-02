package usecases

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/application/repository"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// ScanKind is what a scan resolves to (contracts section 6).
type ScanKind string

// The scan kinds.
const (
	// ScanSSCC identifies a carton: its manifest is accepted.
	ScanSSCC ScanKind = "SSCC"
	// ScanCaseGTIN identifies cases by their case GTIN: cases x units per pack.
	ScanCaseGTIN ScanKind = "CASE_GTIN"
	// ScanEachGTIN identifies single units by their each GTIN.
	ScanEachGTIN ScanKind = "EACH_GTIN"
)

// ReceiveScanCommand is the input of ReceiveScan. Give EITHER Scan (the raw
// string a scanner delivered, parsed with gs1.ParseScan) OR Kind and ID (a
// client that already parsed it; the service re-validates). Kind is also the
// kind the screen expects: with a raw Scan, ExpectedKind plays that part and
// may be empty. Qty is cases for a case GTIN and eaches for an each GTIN
// (default 1); it is ignored for an SSCC. Condition defaults to Good.
// OverrideReason is the optional tolerance override of ADR 0026: required
// when the booking pushes a line beyond the declared over band.
type ReceiveScanCommand struct {
	ReceiptID       string
	Scan            string
	Kind            string
	ID              string
	Qty             int64
	ExpectedKind    string
	Condition       string
	Lot             string
	Expiry          string
	CountedContents []CountedContent
	OverrideReason  string
	ExpectedVersion int64
	// BestBefore and ProductionDate complete Lot and Expiry, and
	// ShelfLifeOverrideReason accepts short-dated goods (ADR 0031).
	BestBefore              string
	ProductionDate          string
	ShelfLifeOverrideReason string
}

// CountedContent is one line of the audit count of a mixed carton: Qty
// eaches of SKU (0 = none found).
type CountedContent struct {
	SKU string
	Qty int64
}

// MaxCountedContents bounds the audit count of one scan.
const MaxCountedContents = 200

// ScanOutcome is the answer of ReceiveScan: the receipt after the scan, what
// the scan resolved to and what it did.
type ScanOutcome struct {
	Receipt *receipt.Receipt
	Kind    ScanKind
	Result  receipt.ScanResult
}

// ReceiveScan receives by scan (ADR 0012 decision 6): an SSCC accepts the
// carton's manifest, a case GTIN books cases x units per pack, an each GTIN
// books eaches. Every booking goes through the receipt's own rules, so
// ReceiptLineReceived stays the sole quantity authority and the carton events
// are identity only. A scan that is refused with a finding (unexpected,
// duplicate, unknown GTIN, case quantity) is NOT an error: it commits the
// finding as CartonDiscrepancyRaised and books nothing. A scan of the wrong
// kind is an error and changes nothing.
type ReceiveScan struct {
	Writer
	Packaging ports.PackagingDirectory
	// Limits are the carton handling limits of ADR 0014; zero = unchecked.
	Limits receipt.CartonLimits
	// SiteGLNs are this warehouse's receiving GLNs (RECEIVING_SITE_GLNS, ADR
	// 0024); the zero value turns the destination rule off.
	SiteGLNs receipt.SiteGLNs
	metrics  ports.ReceiptMetrics
}

// WithMetrics attaches the business-metric port (optional).
func (uc *ReceiveScan) WithMetrics(m ports.ReceiptMetrics) *ReceiveScan {
	uc.metrics = m
	return uc
}

// scanInput is a command after parsing: what was scanned and what the caller
// expected.
type scanInput struct {
	expected  ScanKind // "" when the caller did not say
	sscc      gs1.SSCC
	gtin      gs1.GTIN
	labelGTIN gs1.GTIN // AI 02 of a case label
	labelQty  int64    // AI 37 of a case label
	qty       int64
	lot       string
	expiry    string
	counted   []CountedContent

	// label is what a raw GS1-128 label said besides its identifiers (ADR 0024);
	// shipTo is its AI 410. violation is set instead of everything above when the
	// raw scan is a GS1-128 element string that violates the standard.
	label     receipt.LabelData
	shipTo    gs1.GLN
	violation *receipt.LabelViolation
	// startsWithSSCC tells a refused label's kind: it begins with AI 00.
	startsWithSSCC bool

	bestBefore     string
	productionDate string
	// life is what the scanned dates are judged against (ADR 0031).
	life receipt.ShelfLife
}

// dates is what the scan knows about the age of the goods.
func (in scanInput) dates() receipt.GoodsDates {
	return receipt.GoodsDates{Lot: in.lot, Expiry: in.expiry, BestBefore: in.bestBefore, ProductionDate: in.productionDate}
}

// Handle runs the use case.
func (uc *ReceiveScan) Handle(ctx context.Context, cmd ReceiveScanCommand) (ScanOutcome, error) {
	id, err := receipt.NewID(cmd.ReceiptID)
	if err != nil {
		return ScanOutcome{}, err
	}
	condition, err := receipt.ParseCondition(defaultCondition(cmd.Condition))
	if err != nil {
		return ScanOutcome{}, err
	}
	reason, err := parseOverrideReason(cmd.OverrideReason)
	if err != nil {
		return ScanOutcome{}, err
	}
	in, err := parseScan(cmd, uc.now().Year())
	if err != nil {
		return ScanOutcome{}, err
	}
	override, err := receipt.ParseShelfLifeReason(cmd.ShelfLifeOverrideReason)
	if err != nil {
		return ScanOutcome{}, err
	}
	var out ScanOutcome
	err = uc.UoW.Do(ctx, func(ctx context.Context) error {
		r, err := uc.Receipts.Get(ctx, id)
		if err != nil {
			return err
		}
		loaded := r.Version()
		if err := checkVersion(cmd.ExpectedVersion, loaded); err != nil {
			return err
		}
		scanned := in
		if scanned.life, err = uc.shelfLife(ctx, r, override); err != nil {
			return err
		}
		kind, res, err := uc.dispatch(ctx, r, scanned, condition)
		if err != nil {
			return err
		}
		// The tolerance seam of ADR 0026: the lines this scan booked are
		// judged against the policy's over band AFTER the booking, so the
		// refusal (hard stop, or a missing reason code in the override
		// zone) aborts this unit of work and books nothing.
		a, err := uc.Asns.Get(ctx, r.AsnNumber())
		if err != nil {
			return err
		}
		if err := uc.enforceScanTolerance(ctx, r, a, res.Events, reason); err != nil {
			return err
		}
		if err := uc.saveReceipt(ctx, r, loaded, res.Events); err != nil {
			return err
		}
		out = ScanOutcome{Receipt: r, Kind: kind, Result: res}
		return nil
	})
	if err != nil {
		return ScanOutcome{}, err
	}
	uc.recordMetrics(ctx, out.Result)
	return out, nil
}

func defaultCondition(c string) string {
	if c == "" {
		return string(receipt.ConditionGood)
	}
	return c
}

// recordMetrics counts the units accepted once the unit of work committed.
func (uc *ReceiveScan) recordMetrics(ctx context.Context, res receipt.ScanResult) {
	if uc.metrics == nil {
		return
	}
	for _, e := range res.Events {
		if line, ok := e.(receipt.ReceiptLineReceived); ok {
			uc.metrics.LineReceived(ctx, strings.ToLower(string(line.Condition)), line.Quantity)
		}
	}
}

// dispatch resolves the scan against the PackagingView and runs the matching
// receipt operation.
func (uc *ReceiveScan) dispatch(ctx context.Context, r *receipt.Receipt, in scanInput, condition receipt.Condition) (ScanKind, receipt.ScanResult, error) {
	now := uc.now()
	if in.violation != nil {
		return uc.refuseLabel(ctx, r, in, now)
	}
	if !uc.SiteGLNs.Accepts(in.shipTo) {
		return uc.refuseDestination(ctx, r, in, now)
	}
	if !in.sscc.IsZero() {
		if err := expectKind(in.expected, ScanSSCC); err != nil {
			return "", receipt.ScanResult{}, err
		}
		res, err := uc.acceptCarton(ctx, r, in, condition, now)
		return ScanSSCC, res, err
	}
	level, err := uc.Packaging.ByGTIN(ctx, in.gtin)
	if errors.Is(err, repository.ErrPackLevelNotFound) {
		res, err := r.RejectUnknownGtin(in.gtin, now)
		return gtinKind(in.expected), res, err
	}
	if err != nil {
		return "", receipt.ScanResult{}, err
	}
	switch level.Level {
	case shared.PackCase:
		return uc.receiveCases(r, in, level, condition, now)
	case shared.PackEach:
		return uc.receiveEaches(r, in, level, condition, now)
	default:
		return "", receipt.ScanResult{}, fmt.Errorf("%w: %s", ErrUnsupportedPackLevel, level.Level)
	}
}
