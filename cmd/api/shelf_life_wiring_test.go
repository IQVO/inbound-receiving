package main

import (
	"testing"

	inboundhttp "github.com/claudioed/inbound-receiving/internal/adapters/inbound/http"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/memory"
)

func TestSiteTimezoneAndShelfLifeRulesReachTheReceivingUseCases(t *testing.T) {
	t.Parallel()
	loc, err := parseSiteLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	if def, err := parseSiteLocation(""); err != nil || def.String() != "UTC" {
		t.Fatalf("unset = %v, %v", def, err)
	}
	for _, bad := range []string{"Local", "Mars/Olympus"} {
		if _, err := parseSiteLocation(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	ad := adapters{shelfLife: memory.NewShelfLifeRules()}.withLabelSettings(config{siteLocation: loc})
	s := buildServer(ad, &inboundhttp.Readiness{}, nil, nil)
	for name, w := range map[string]bool{
		"line":   s.ReceiveLine.ShelfLife != nil && s.ReceiveLine.SiteLocation == loc,
		"scan":   s.ReceiveScan.ShelfLife != nil && s.ReceiveScan.SiteLocation == loc,
		"assign": s.AssignSscc.ShelfLife != nil && s.AssignSscc.SiteLocation == loc,
	} {
		if !w {
			t.Errorf("%s is not wired", name)
		}
	}
}
