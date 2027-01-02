package postgres

import (
	"encoding/json"

	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
)

// datedJSON is the stored shape of one element of receipt_lines.dated.
type datedJSON struct {
	Lot            string `json:"lot,omitempty"`
	Expiry         string `json:"expiry,omitempty"`
	BestBefore     string `json:"best_before,omitempty"`
	ProductionDate string `json:"production_date,omitempty"`
	Good           int64  `json:"good"`
}

// datedToJSON is "" (stored as NULL) for a line with no dated units.
func datedToJSON(in []receipt.DatedQuantity) (string, error) {
	if len(in) == 0 {
		return "", nil
	}
	out := make([]datedJSON, 0, len(in))
	for _, d := range in {
		out = append(out, datedJSON{
			Lot: d.Dates.Lot, Expiry: d.Dates.Expiry, BestBefore: d.Dates.BestBefore,
			ProductionDate: d.Dates.ProductionDate, Good: d.Good,
		})
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}

func datedFromJSON(raw []byte) ([]receipt.DatedQuantity, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var in []datedJSON
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	out := make([]receipt.DatedQuantity, 0, len(in))
	for _, d := range in {
		out = append(out, receipt.DatedQuantity{
			Dates: receipt.GoodsDates{Lot: d.Lot, Expiry: d.Expiry, BestBefore: d.BestBefore, ProductionDate: d.ProductionDate},
			Good:  d.Good,
		})
	}
	return out, nil
}
