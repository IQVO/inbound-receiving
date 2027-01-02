package receipt

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// DateBasis says which date of the label rules a product's shelf life (ADR 0031).
type DateBasis string

// The bases of product-master's ProductShelfLifeDeclared.
const (
	BasisExpiry     DateBasis = "EXPIRY"
	BasisBestBefore DateBasis = "BEST_BEFORE"
	// BasisNone declares that the product is not date-controlled.
	BasisNone DateBasis = "NONE"
)

// ShelfLifeRule is the local copy of one product's shelf-life rule, as
// product-master declared it (ADR 0031).
type ShelfLifeRule struct {
	SKU   shared.SKU
	Basis DateBasis
	// TotalShelfLifeDays is 0 when not given.
	TotalShelfLifeDays int
	MinDaysAtReceipt   int
	MinDaysAtShip      int
	Version            int64
}

// DateControlled reports whether goods of the product must carry a date.
func (r ShelfLifeRule) DateControlled() bool {
	return r.Basis == BasisExpiry || r.Basis == BasisBestBefore
}

// ShelfLifeReason is the reason code that accepts goods with less than the
// minimum life left (ADR 0031). It never accepts expired or undated goods.
type ShelfLifeReason string

// The reason codes of ADR 0031.
const (
	ShelfLifeSupplierAgreed  ShelfLifeReason = "supplier-agreed"
	ShelfLifeQualityApproved ShelfLifeReason = "quality-approved"
	ShelfLifeUrgentDemand    ShelfLifeReason = "urgent-demand"
)

var (
	// ErrInvalidShelfLifeReason is returned for a reason outside the closed list.
	ErrInvalidShelfLifeReason = errors.New("shelf-life override reason must be supplier-agreed, quality-approved or urgent-demand")
	// ErrExpiryMissing: a date-controlled product arrived with no usable date.
	ErrExpiryMissing = errors.New("the product is date-controlled and no expiry date can be read")
	// ErrExpired: the goods are past their date.
	ErrExpired = errors.New("the goods are past their date")
	// ErrShortShelfLife: less life left than the product needs at receipt.
	ErrShortShelfLife = errors.New("the goods have less than the minimum shelf life at receipt")
)

// ParseShelfLifeReason validates a reason text; "" means no override.
func ParseShelfLifeReason(value string) (ShelfLifeReason, error) {
	switch r := ShelfLifeReason(value); r {
	case "", ShelfLifeSupplierAgreed, ShelfLifeQualityApproved, ShelfLifeUrgentDemand:
		return r, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidShelfLifeReason, value)
	}
}

// The carton findings of a scan refused for its date (ADR 0031).
const (
	KindExpiryMissing  Kind = "ExpiryMissing"
	KindShortShelfLife Kind = "ShortShelfLife"
	KindExpired        Kind = "Expired"
)

// ShelfLife is what a receiving command judges dates against: the rules of the
// receipt's SKUs, the site's local date and the optional override. The zero
// value judges nothing.
type ShelfLife struct {
	Rules    map[shared.SKU]ShelfLifeRule
	Today    time.Time
	Override ShelfLifeReason
}

// LineIntake is the dates of the goods booked on a line and what they are
// judged against.
type LineIntake struct {
	Dates     GoodsDates
	ShelfLife ShelfLife
}

// ShelfLifeError is the refusal of one SKU's goods for their date.
type ShelfLifeError struct {
	Kind    Kind
	SKU     shared.SKU
	Basis   DateBasis
	MinDays int
	// ExpiresOn is "" when no date could be read.
	ExpiresOn string
}

// Error implements error.
func (e *ShelfLifeError) Error() string {
	switch e.Kind {
	case KindExpiryMissing:
		return fmt.Sprintf("%s: sku %s needs a date (basis %s)", ErrExpiryMissing, e.SKU, e.Basis)
	case KindExpired:
		return fmt.Sprintf("%s: sku %s dated %s", ErrExpired, e.SKU, e.ExpiresOn)
	default:
		return fmt.Sprintf("%s: sku %s dated %s needs %d days", ErrShortShelfLife, e.SKU, e.ExpiresOn, e.MinDays)
	}
}

// Unwrap maps the refusal to its sentinel.
func (e *ShelfLifeError) Unwrap() error {
	switch e.Kind {
	case KindExpiryMissing:
		return ErrExpiryMissing
	case KindExpired:
		return ErrExpired
	default:
		return ErrShortShelfLife
	}
}

// finding is the refusal as a carton finding: Expected is "sku:basis" for a
// missing date, else "sku:minimum days"; Actual is "sku:date".
func (e *ShelfLifeError) finding(sscc gs1.SSCC) CartonDiscrepancy {
	sku := string(e.SKU) + ":"
	d := CartonDiscrepancy{Kind: e.Kind, SSCC: sscc, Expected: sku + strconv.Itoa(e.MinDays)}
	if e.Kind == KindExpiryMissing {
		d.Expected = sku + string(e.Basis)
		return d
	}
	d.Actual = sku + e.ExpiresOn
	return d
}

// acceptance is what an accepted booking records: the dates to publish and the
// override that was needed ("" when none).
type acceptance struct {
	dates    GoodsDates
	override ShelfLifeReason
}

// judge decides whether goods of sku with these dates may be booked in the
// condition. A product with no rule, or one not date-controlled, is not judged
// and records nothing, so its events are unchanged. Damaged units never become
// usable stock: their dates are recorded and not judged.
func (s ShelfLife) judge(sku shared.SKU, dates GoodsDates, condition Condition) (acceptance, *ShelfLifeError) {
	rule, ok := s.Rules[sku]
	if !ok || !rule.DateControlled() {
		return acceptance{}, nil
	}
	out := acceptance{dates: dates.normalised()}
	if condition != ConditionGood {
		return out, nil
	}
	refuse := &ShelfLifeError{SKU: sku, Basis: rule.Basis, MinDays: rule.MinDaysAtReceipt}
	today := calendarDay(s.Today)
	// A printed expiry date in the past is final whatever the basis.
	if day, ok := parseDay(out.dates.Expiry); ok && day.Before(today) {
		refuse.Kind, refuse.ExpiresOn = KindExpired, out.dates.Expiry
		return acceptance{}, refuse
	}
	expiresOn, ok := rule.expiresOn(out.dates)
	if !ok {
		refuse.Kind = KindExpiryMissing
		return acceptance{}, refuse
	}
	refuse.ExpiresOn = expiresOn.Format(time.DateOnly)
	if expiresOn.Before(today) {
		refuse.Kind = KindExpired
		return acceptance{}, refuse
	}
	if expiresOn.Before(today.AddDate(0, 0, rule.MinDaysAtReceipt)) {
		if s.Override == "" {
			refuse.Kind = KindShortShelfLife
			return acceptance{}, refuse
		}
		out.override = s.Override
	}
	return out, nil
}

// expiresOn is the date of the rule's basis on the label, else the production
// date plus the total shelf life.
func (r ShelfLifeRule) expiresOn(d GoodsDates) (time.Time, bool) {
	basis := d.Expiry
	if r.Basis == BasisBestBefore {
		basis = d.BestBefore
	}
	if day, ok := parseDay(basis); ok {
		return day, true
	}
	produced, ok := parseDay(d.ProductionDate)
	if !ok || r.TotalShelfLifeDays < 1 {
		return time.Time{}, false
	}
	return produced.AddDate(0, 0, r.TotalShelfLifeDays), true
}

func calendarDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
