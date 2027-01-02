package receipt

import (
	"time"

	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// RejectShelfLife records a scan refused for its date as a carton finding:
// nothing is booked (ADR 0031).
func (r *Receipt) RejectShelfLife(refusal *ShelfLifeError, sscc gs1.SSCC, at time.Time) (ScanResult, error) {
	if err := r.requireOpen(); err != nil {
		return ScanResult{}, err
	}
	return r.reject(at, nil, refusal.finding(sscc)), nil
}

// judgeContents judges every content of a manifest carton. A mixed carton's
// contents keep their own manifest dates before the carton-wide ones; a
// homogeneous carton's scanned dates win over what the manifest announced.
func judgeContents(kind asn.CartonKind, manifest []CartonContent, in CartonScan) ([]acceptance, []CartonDiscrepancy) {
	accepted := make([]acceptance, len(manifest))
	var findings []CartonDiscrepancy
	for i, x := range manifest {
		announced := GoodsDates{Lot: x.Lot, Expiry: x.Expiry}
		dates := in.Dates.or(announced)
		if kind == asn.CartonMixed {
			dates = announced.or(in.Dates)
		}
		var refusal *ShelfLifeError
		accepted[i], refusal = in.ShelfLife.judge(x.SKU, dates, in.Condition)
		if refusal != nil {
			findings = append(findings, refusal.finding(in.SSCC))
		}
	}
	return accepted, findings
}
