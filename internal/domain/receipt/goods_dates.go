package receipt

import (
	"errors"
	"time"

	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// MaxLotLength bounds a lot number (GS1 AI 10).
const MaxLotLength = 20

var (
	// ErrInvalidGoodsDates is returned for a typed date that is not a date or a
	// lot longer than MaxLotLength.
	ErrInvalidGoodsDates = errors.New("lot must be at most 20 characters and dates must be YYYY-MM-DD")
)

// GoodsDates is what identifies the age of goods: the lot and the dates as ISO
// YYYY-MM-DD. Every field is optional.
type GoodsDates struct {
	Lot            string
	Expiry         string
	BestBefore     string
	ProductionDate string
}

// IsZero reports whether nothing is known.
func (d GoodsDates) IsZero() bool { return d == GoodsDates{} }

// Validate refuses a value that would be lost: a long lot or a non-date.
func (d GoodsDates) Validate() error {
	if len(d.Lot) > MaxLotLength {
		return ErrInvalidGoodsDates
	}
	for _, s := range []string{d.Expiry, d.BestBefore, d.ProductionDate} {
		if _, ok := parseDay(s); s != "" && !ok {
			return ErrInvalidGoodsDates
		}
	}
	return nil
}

// normalised resolves a "-00" day to the last day of its month and drops what
// is not usable.
func (d GoodsDates) normalised() GoodsDates {
	day := func(s string) string {
		t, ok := parseDay(s)
		if !ok {
			return ""
		}
		return t.Format(time.DateOnly)
	}
	out := GoodsDates{Lot: d.Lot, Expiry: day(d.Expiry), BestBefore: day(d.BestBefore), ProductionDate: day(d.ProductionDate)}
	if len(out.Lot) > MaxLotLength {
		out.Lot = ""
	}
	return out
}

// or fills every unset field from fallback.
func (d GoodsDates) or(fallback GoodsDates) GoodsDates {
	pick := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	return GoodsDates{
		Lot: pick(d.Lot, fallback.Lot), Expiry: pick(d.Expiry, fallback.Expiry),
		BestBefore: pick(d.BestBefore, fallback.BestBefore), ProductionDate: pick(d.ProductionDate, fallback.ProductionDate),
	}
}

// DatedQuantity is the Good units of a line received with one set of dates.
type DatedQuantity struct {
	Dates GoodsDates
	Good  int64
}

// Dated returns the dated Good quantities of the line.
func (l Line) Dated() []DatedQuantity { return append([]DatedQuantity(nil), l.dated...) }

// recordDated adds Good units to their date set. It never writes into the
// slice it was given: a Line copied by Lines() shares it.
func (l *Line) recordDated(dates GoodsDates, qty int64, condition Condition) {
	if dates.IsZero() || condition != ConditionGood {
		return
	}
	l.dated = l.Dated()
	for i := range l.dated {
		if l.dated[i].Dates == dates {
			l.dated[i].Good += qty
			return
		}
	}
	l.dated = append(l.dated, DatedQuantity{Dates: dates, Good: qty})
}

// heldDates is the dates of held units: known only when every Good unit of the
// line shares them. Otherwise a hold is published undated, never refused.
func (l Line) heldDates() GoodsDates {
	if len(l.dated) != 1 || l.dated[0].Good != l.receivedGood {
		return GoodsDates{}
	}
	return l.dated[0].Dates
}

func validDated(sets []DatedQuantity, receivedGood int64) bool {
	var good int64
	for _, s := range sets {
		if s.Good < 1 || s.Good > shared.MaxQuantity {
			return false
		}
		good += s.Good
	}
	return good <= receivedGood
}
