package kafka_test

import (
	"context"
	"testing"

	inboundkafka "github.com/claudioed/inbound-receiving/internal/adapters/inbound/kafka"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/memory"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared"
)

// The payloads are the ones of product-master's AsyncAPI examples.
func TestShelfLifeDeclaredFeedsTheLocalCopyByVersion(t *testing.T) {
	t.Parallel()
	rules := memory.NewShelfLifeRules()
	processed := memory.NewProcessedEventRepo()
	consumer := &inboundkafka.PackagingConsumer{ShelfLife: &usecases.ApplyShelfLifeDeclared{
		UoW: memory.NewUnitOfWork(), ProcessedEvents: processed, Rules: rules,
	}}
	send := func(id, data string) {
		t.Helper()
		msg := `{"specversion":"1.0","id":"` + id + `","source":"/warehouse/product-master",` +
			`"type":"com.warehouse.wms.product-master.product.ProductShelfLifeDeclared","subject":"SKU-1",` +
			`"time":"2026-10-06T21:06:00Z","datacontenttype":"application/json","data":` + data + `}`
		if err := consumer.HandleMessage(context.Background(), []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() receipt.ShelfLifeRule {
		t.Helper()
		got, err := rules.Rules(context.Background(), []shared.SKU{"SKU-1"})
		if err != nil {
			t.Fatal(err)
		}
		return got["SKU-1"]
	}
	send("e1", `{"sku":"SKU-1","date_basis":"BEST_BEFORE","total_shelf_life_days":365,"min_days_at_receipt":180,"min_days_at_ship":30,"version":7}`)
	want := receipt.ShelfLifeRule{SKU: "SKU-1", Basis: receipt.BasisBestBefore, TotalShelfLifeDays: 365, MinDaysAtReceipt: 180, MinDaysAtShip: 30, Version: 7}
	if got := stored(); got != want {
		t.Fatalf("rule = %+v", got)
	}
	send("e2", `{"sku":"SKU-1","date_basis":"NONE","min_days_at_receipt":0,"min_days_at_ship":0,"version":6}`)
	send("e3", `{"sku":"SKU-1","date_basis":"SOMETIMES","version":9}`)
	if got := stored(); got != want {
		t.Fatalf("an older or unknown rule must not apply: %+v", got)
	}
	send("e4", `{"sku":"SKU-1","date_basis":"NONE","min_days_at_receipt":0,"min_days_at_ship":0,"version":8}`)
	if got := stored(); got.Basis != receipt.BasisNone || got.DateControlled() {
		t.Fatalf("a withdrawn rule: %+v", got)
	}
}
