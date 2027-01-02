package usecases

import (
	"context"
	"errors"
	"fmt"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/application/repository"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// AssignSsccCommand is the input of AssignSscc: the case GTIN of a case that
// arrived without an SSCC label. Condition defaults to Good; ExpectedVersion 0
// means "not sent".
type AssignSsccCommand struct {
	ReceiptID       string
	GTIN            string
	Condition       string
	Lot             string
	Expiry          string
	ExpectedVersion int64
	// BestBefore, ProductionDate and ShelfLifeOverrideReason as on a scan (ADR 0031).
	BestBefore              string
	ProductionDate          string
	ShelfLifeOverrideReason string
}

// AssignOutcome is the answer of AssignSscc: the receipt after the command, the
// SSCC allocated, the carton it labels and what the receipt did.
type AssignOutcome struct {
	Receipt *receipt.Receipt
	SSCC    gs1.SSCC
	Carton  receipt.Carton
	Result  receipt.ScanResult
}

// AssignSscc gives a case that arrived without a label an SSCC of the
// receiver's own (ADR 0024): it allocates the next serial under the configured
// GS1 company prefix and receives ONE case of the scanned case GTIN under that
// SSCC (marked receiver-assigned). Without a configured prefix it answers
// receipt.ErrCompanyPrefixNotConfigured and changes nothing: the prefix is a
// licensed asset the business supplies, there is no default.
type AssignSscc struct {
	Writer
	Packaging ports.PackagingDirectory
	// Prefix is RECEIVER_GS1_COMPANY_PREFIX; the zero value is "not configured".
	Prefix  receipt.CompanyPrefix
	Serials ports.SsccSerials
}

// shelfLifeInput validates the typed dates and the override reason.
func (cmd AssignSsccCommand) shelfLifeInput() (receipt.ShelfLifeReason, error) {
	override, err := receipt.ParseShelfLifeReason(cmd.ShelfLifeOverrideReason)
	if err != nil {
		return "", err
	}
	return override, receipt.GoodsDates{BestBefore: cmd.BestBefore, ProductionDate: cmd.ProductionDate}.Validate()
}

// Handle runs the use case.
func (uc *AssignSscc) Handle(ctx context.Context, cmd AssignSsccCommand) (AssignOutcome, error) {
	id, err := receipt.NewID(cmd.ReceiptID)
	if err != nil {
		return AssignOutcome{}, err
	}
	gtin, err := gs1.ParseGTIN(cmd.GTIN)
	if err != nil {
		return AssignOutcome{}, err
	}
	condition, err := receipt.ParseCondition(defaultCondition(cmd.Condition))
	if err != nil {
		return AssignOutcome{}, err
	}
	override, err := cmd.shelfLifeInput()
	if err != nil {
		return AssignOutcome{}, err
	}
	if uc.Prefix.IsZero() {
		return AssignOutcome{}, receipt.ErrCompanyPrefixNotConfigured
	}
	var out AssignOutcome
	err = uc.UoW.Do(ctx, func(ctx context.Context) error {
		var err error
		out, err = uc.assign(ctx, id, gtin, condition, override, cmd)
		return err
	})
	if err != nil {
		return AssignOutcome{}, err
	}
	return out, nil
}

// assign is the body of the unit of work.
func (uc *AssignSscc) assign(ctx context.Context, id receipt.ID, gtin gs1.GTIN, condition receipt.Condition, override receipt.ShelfLifeReason, cmd AssignSsccCommand) (AssignOutcome, error) {
	r, err := uc.Receipts.Get(ctx, id)
	if err != nil {
		return AssignOutcome{}, err
	}
	loaded := r.Version()
	if err := checkVersion(cmd.ExpectedVersion, loaded); err != nil {
		return AssignOutcome{}, err
	}
	// Everything that can refuse comes before a serial is taken.
	if r.State() != receipt.StateOpen {
		return AssignOutcome{}, receipt.ErrReceiptClosed
	}
	level, err := uc.caseLevel(ctx, r, gtin)
	if err != nil {
		return AssignOutcome{}, err
	}
	life, err := uc.shelfLife(ctx, r, override)
	if err != nil {
		return AssignOutcome{}, err
	}
	sscc, err := uc.allocate(ctx)
	if err != nil {
		return AssignOutcome{}, err
	}
	res, err := r.AssignSscc(cmd.caseScan(level, condition, sscc, life), uc.now())
	if err != nil {
		return AssignOutcome{}, err
	}
	if err := uc.saveReceipt(ctx, r, loaded, res.Events); err != nil {
		return AssignOutcome{}, err
	}
	return AssignOutcome{Receipt: r, SSCC: sscc, Carton: res.Cartons[0], Result: res}, nil
}

// caseScan is the one case received under the allocated SSCC.
func (cmd AssignSsccCommand) caseScan(level repository.PackLevel, condition receipt.Condition, sscc gs1.SSCC, life receipt.ShelfLife) receipt.CaseScan {
	return receipt.CaseScan{
		SKU: level.SKU, Pack: receipt.CasePack{GTIN: level.GTIN, UnitsPerPack: level.UnitsPerPack}, ChildGTIN: level.ChildGTIN,
		Cases: 1, Condition: condition, Lot: cmd.Lot, Expiry: cmd.Expiry, LPNs: []string{sscc.String()}, AssignedSSCC: sscc,
		BestBefore: cmd.BestBefore, ProductionDate: cmd.ProductionDate, ShelfLife: life,
	}
}

// caseLevel resolves the GTIN to its CASE level and checks its SKU is on the ASN.
func (uc *AssignSscc) caseLevel(ctx context.Context, r *receipt.Receipt, gtin gs1.GTIN) (repository.PackLevel, error) {
	level, err := uc.Packaging.ByGTIN(ctx, gtin)
	if errors.Is(err, repository.ErrPackLevelNotFound) {
		return repository.PackLevel{}, fmt.Errorf("%w: %s", ErrUnknownGtin, gtin)
	}
	if err != nil {
		return repository.PackLevel{}, err
	}
	if level.Level != shared.PackCase {
		return repository.PackLevel{}, fmt.Errorf("%w: AssignSscc needs a case GTIN, %s is %s", ErrScanKindMismatch, gtin, level.Level)
	}
	if _, ok := r.LineOfSKU(level.SKU); !ok {
		return repository.PackLevel{}, receipt.ErrLineNotOnAsn
	}
	return level, nil
}

func (uc *AssignSscc) allocate(ctx context.Context) (gs1.SSCC, error) {
	serial, err := uc.Serials.NextSerial(ctx, uc.Prefix)
	if err != nil {
		return gs1.SSCC{}, err
	}
	return uc.Prefix.Build(serial)
}
