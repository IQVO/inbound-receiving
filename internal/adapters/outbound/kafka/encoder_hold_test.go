package kafka

import (
	"testing"

	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
)

// The ReceiptLineHeld wire format of ADR 0029: the receipt, the ASN (the Kafka
// key), the line, its SKU, the Good units held, the reason and the hold time;
// owner_ref only when the receipt has an owner.
func TestEncoderGoldenReceiptLineHeld(t *testing.T) {
	ev := receipt.ReceiptLineHeld{
		Header: receiptHeader(at(9, 8, 20)), LineNo: 1, SKU: "SKU-1", Quantity: 5, Reason: receipt.HoldQCPending,
	}
	msgs, err := (&Encoder{NewID: fixedID}).EncodeReceipt(ev)
	if err != nil {
		t.Fatal(err)
	}
	want := envelope("receipt", "ReceiptLineHeld", rcptID, "2026-10-09T08:20:00Z",
		`{"receipt_id":"`+rcptID+`","asn_number":"ASN-1001","line_no":1,"sku":"SKU-1","quantity":5,"reason":"QC_PENDING","held_at":"2026-10-09T08:20:00Z"}`)
	assertRow(t, msgs[0], "receipt.ReceiptLineHeld", rcptID, "ASN-1001", want)
}

func TestEncoderReceiptLineHeldWithOwner(t *testing.T) {
	ev := receipt.ReceiptLineHeld{
		Header: receiptHeader(at(9, 8, 20)), LineNo: 2, SKU: "SKU-2", Quantity: 1, Reason: receipt.HoldSuspect, OwnerRef: "DEPOSITOR-7",
	}
	msgs, err := (&Encoder{NewID: fixedID}).EncodeReceipt(ev)
	if err != nil {
		t.Fatal(err)
	}
	want := envelope("receipt", "ReceiptLineHeld", rcptID, "2026-10-09T08:20:00Z",
		`{"receipt_id":"`+rcptID+`","asn_number":"ASN-1001","line_no":2,"sku":"SKU-2","quantity":1,"reason":"SUSPECT","owner_ref":"DEPOSITOR-7","held_at":"2026-10-09T08:20:00Z"}`)
	assertRow(t, msgs[0], "receipt.ReceiptLineHeld", rcptID, "ASN-1001", want)
}

// The analytics copy carries the same payload under the analytics dataschema
// and the same id (FanoutEncoder, ADR 0006).
func TestFanoutEncoderReceiptLineHeld(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	f := &FanoutEncoder{Integration: &Encoder{}, Analytics: &AnalyticsEncoder{}, NewID: func() string { return id }}
	msgs, err := f.EncodeReceipt(receipt.ReceiptLineHeld{
		Header: receiptHeader(at(9, 8, 20)), LineNo: 1, SKU: "SKU-1", Quantity: 5, Reason: receipt.HoldQCPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].Topic != "warehouse.inbound-receiving.events" || msgs[1].Topic != AnalyticsTopic ||
		msgs[0].EventID != id || msgs[1].EventID != id || msgs[0].EventType != msgs[1].EventType ||
		msgs[1].DataSchema != "urn:warehouse:inbound-receiving:analytics:ReceiptLineHeld:v1" {
		t.Fatalf("rows = %+v", msgs)
	}
}
