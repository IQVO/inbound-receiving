// Package kafka is the outbound Kafka adapter: it encodes the domain events
// of the Asn and Receipt aggregates into CloudEvents 1.0
// outbox messages (Encoder) and writes drained outbox rows to the broker
// (RelaySink). Envelopes are built ONLY through
// internal/adapters/kafka/cloudevents. Payloads are exactly the ones pinned
// in apis/asyncapi.yaml.
package kafka

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/claudioed/inbound-receiving/internal/adapters/kafka/cloudevents"
	"github.com/claudioed/inbound-receiving/internal/application/outbox"
	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/policy"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
)

// Topic is this service's integration-event topic.
const Topic = "warehouse.inbound-receiving.events"

// The `<entity>` segment of every published type:
// com.warehouse.wms.inbound-receiving.<entity>.<EventName>.
const (
	EntityAsn     = "asn"
	EntityReceipt = "receipt"
	EntityPolicy  = "policy"
)

// schemaVersion is the dataschema version of every payload below
// (urn:warehouse:inbound-receiving:events:<EventName>:v1).
const schemaVersion = 1

// Encoder implements ports.EventEncoder: each domain event becomes one
// outbox.Message holding the CloudEvents bytes, the Kafka key and the
// content-type header. The CloudEvents `id` is minted HERE, once, and
// persisted with the outbox row, so a relay retry republishes the same id.
type Encoder struct {
	// NewID mints a CloudEvents id; uuid.NewString when nil.
	NewID func() string
	// Topic overrides the destination topic (Topic when empty).
	Topic string
}

// NewEncoder returns an Encoder minting random UUID v4 ids.
func NewEncoder() *Encoder { return &Encoder{NewID: uuid.NewString} }

var _ ports.EventEncoder = (*Encoder)(nil)

// row is what the three aggregates' encoders hand to build.
type row struct {
	entity    string
	eventName string
	subject   string
	key       string
	at        time.Time
	data      any
}

// EncodeAsn encodes Asn events in order. An event type it does not publish
// is a programming error and fails the whole call.
func (e *Encoder) EncodeAsn(events ...asn.Event) ([]outbox.Message, error) {
	return encodeAll(e, events, asnRow)
}

// EncodeReceipt encodes Receipt events in order.
func (e *Encoder) EncodeReceipt(events ...receipt.Event) ([]outbox.Message, error) {
	return encodeAll(e, events, receiptRow)
}

// EncodePolicy encodes ReceivingPolicy events in order (ADR 0026).
func (e *Encoder) EncodePolicy(events ...policy.Event) ([]outbox.Message, error) {
	return encodeAll(e, events, policyRow)
}

func encodeAll[T interface{ EventName() string }](e *Encoder, events []T, toRow func(T) (row, error)) ([]outbox.Message, error) {
	return encodeStream(e.NewID, e.Topic, Topic, cloudevents.StreamEvents, events, toRow)
}

// encodeStream encodes events in order onto one stream: each under a freshly
// minted id, to override (or defaultTopic when empty).
func encodeStream[T interface{ EventName() string }](newID func() string, override, defaultTopic, stream string, events []T, toRow func(T) (row, error)) ([]outbox.Message, error) {
	if newID == nil {
		newID = uuid.NewString
	}
	topic := override
	if topic == "" {
		topic = defaultTopic
	}
	out := make([]outbox.Message, 0, len(events))
	for _, ev := range events {
		r, err := toRow(ev)
		if err != nil {
			return nil, err
		}
		msg, err := build(r, newID(), topic, stream)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

func build(r row, id, topic, stream string) (outbox.Message, error) {
	value, err := cloudevents.New(cloudevents.Spec{
		ID:        id,
		Entity:    r.entity,
		EventName: r.eventName,
		Subject:   r.subject,
		Time:      r.at,
		Stream:    stream,
		Version:   schemaVersion,
		Data:      r.data,
	})
	if err != nil {
		return outbox.Message{}, fmt.Errorf("encode %s: %w", r.eventName, err)
	}
	ct := cloudevents.ContentTypeHeader()
	return outbox.Message{
		EventID:    id,
		Topic:      topic,
		EventType:  cloudevents.Type(r.entity, r.eventName),
		Subject:    r.subject,
		Key:        []byte(r.key),
		DataSchema: cloudevents.DataSchema(stream, r.eventName, schemaVersion),
		Value:      value,
		Headers:    []outbox.Header{{Key: ct.Key, Value: string(ct.Value)}},
	}, nil
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// policyRow maps a ReceivingPolicy event to its row (ADR 0026): subject and
// key are the supplier reference, the owner variant travels in the payload.
func policyRow(ev policy.Event) (row, error) {
	e, ok := ev.(policy.ReceivingPolicyDeclared)
	if !ok {
		return row{}, fmt.Errorf("kafka encoder: %s is not a published policy event", ev.EventName())
	}
	return row{
		entity: EntityPolicy, eventName: ev.EventName(), subject: e.SupplierRef, key: e.SupplierRef, at: ev.OccurredAt(),
		data: policyDeclaredData{
			SupplierRef: e.SupplierRef, OwnerRef: string(e.OwnerRef),
			OverTolerance: e.Over, UnderTolerance: e.Under, OverHardStop: e.OverStop, UnderHardStop: e.UnderStop,
			Version: e.Version, DeclaredAt: ts(e.DeclaredAt),
		},
	}, nil
}

func asnRow(ev asn.Event) (row, error) {
	number := string(ev.AsnNumber())
	r := row{entity: EntityAsn, eventName: ev.EventName(), subject: number, key: number, at: ev.OccurredAt()}
	switch e := ev.(type) {
	case asn.ASNRegistered:
		lines := make([]asnLineData, 0, len(e.Lines))
		for _, l := range e.Lines {
			lines = append(lines, asnLineData{LineNo: l.LineNo(), SKU: string(l.SKU()), ExpectedQty: l.ExpectedQty()})
		}
		d := asnRegisteredData{AsnNumber: number, SupplierRef: e.SupplierRef, OwnerRef: string(e.OwnerRef), Lines: lines, Cartons: asnCartons(e.Cartons)}
		if !e.ExpectedArrival.IsZero() {
			d.ExpectedArrival = ts(e.ExpectedArrival)
		}
		if !e.RegisteredAt.IsZero() {
			d.RegisteredAt = ts(e.RegisteredAt)
		}
		r.data = d
	case asn.ASNCancelled:
		r.data = asnCancelledData{AsnNumber: number, Reason: e.Reason}
	case asn.AsnLateForArrival:
		r.data = asnLateData{
			AsnNumber: number, SupplierRef: e.SupplierRef, AppointmentID: e.AppointmentID, VisitID: e.VisitID,
			AsnRegisteredAt: ts(e.AsnRegisteredAt), ArrivedAt: ts(e.ArrivedAt), LatenessSeconds: e.LatenessSeconds,
		}
	default:
		return row{}, fmt.Errorf("kafka encoder: %s is not a published asn event", ev.EventName())
	}
	return r, nil
}

func asnCartons(cartons []asn.Carton) []asnCartonData {
	var out []asnCartonData
	for _, c := range cartons {
		contents := make([]asnCartonContentData, 0, len(c.Contents()))
		for _, x := range c.Contents() {
			contents = append(contents, asnCartonContentData{
				LineNo: x.LineNo(), SKU: string(x.SKU()), GTIN: x.GTIN().String(), Qty: x.Qty(), Lot: x.Lot(), Expiry: x.Expiry(),
			})
		}
		d := asnCartonData{
			SSCC: c.SSCC().String(), ParentSSCC: c.ParentSSCC().String(), Kind: string(c.Kind()),
			Contents: contents, GrossWeightG: c.GrossWeightG(),
		}
		if dims, ok := c.Dims(); ok {
			d.Dims = &cartonDimsData{LengthMm: dims.LengthMm(), WidthMm: dims.WidthMm(), HeightMm: dims.HeightMm()}
		}
		out = append(out, d)
	}
	return out
}

func receiptRow(ev receipt.Event) (row, error) {
	id, number := string(ev.ReceiptID()), string(ev.AsnNumber())
	r := row{entity: EntityReceipt, eventName: ev.EventName(), subject: id, key: number, at: ev.OccurredAt()}
	switch e := ev.(type) {
	case receipt.ReceiptOpened:
		r.data = receiptOpenedData{
			ReceiptID: id, AsnNumber: number, AppointmentID: string(e.AppointmentID),
			DoorCode: string(e.DoorCode), OpenedAt: ts(e.At),
		}
	case receipt.ReceiptLineReceived:
		r.data = lineReceivedData{
			ReceiptID: id, AsnNumber: number, LineNo: e.LineNo, SKU: string(e.SKU),
			Quantity: e.Quantity, Condition: string(e.Condition), ReceivedAt: ts(e.At),
			OwnerRef: string(e.OwnerRef), PackGTIN: e.PackGTIN.String(), Cases: e.Cases, SSCC: e.SSCC.String(),
			goodsDatesData: goodsDatesData(e.Dates), ShelfLifeOverrideReason: string(e.ShelfLifeOverride),
		}
	case receipt.ReceiptLineHeld:
		r.data = lineHeldData{
			ReceiptID: id, AsnNumber: number, LineNo: e.LineNo, SKU: string(e.SKU),
			Quantity: e.Quantity, Reason: string(e.Reason), OwnerRef: string(e.OwnerRef), HeldAt: ts(e.At),
			goodsDatesData: goodsDatesData(e.Dates),
		}
	case receipt.ReceiptCartonReceived:
		contents := make([]cartonContentData, 0, len(e.Contents))
		for _, x := range e.Contents {
			contents = append(contents, cartonContentData{
				LineNo: x.LineNo, SKU: string(x.SKU), GTIN: x.GTIN.String(), Qty: x.Qty, Lot: x.Lot, Expiry: x.Expiry, Condition: string(x.Condition),
			})
		}
		r.data = cartonReceivedData{
			ReceiptID: id, AsnNumber: number, OwnerRef: string(e.OwnerRef), SSCC: e.SSCC.String(), ParentSSCC: e.ParentSSCC.String(),
			Sealed: e.Sealed, LPN: e.LPN, Contents: contents, ReceivedAt: ts(e.At),
			SSCCSource: string(e.SSCCSource), BestBefore: e.Label.BestBefore, Expiry: e.Label.Expiry,
			ProductionDate: e.Label.ProductionDate, PackagingDate: e.Label.PackagingDate, Serial: e.Label.Serial,
			PurchaseOrder: e.Label.PurchaseOrder, ShipToGLN: e.Label.ShipToGLN, ShipForGLN: e.Label.ShipForGLN,
		}
	case receipt.CartonDiscrepancyRaised:
		coding, _ := receipt.CodingOf(e.Kind)
		r.data = cartonDiscrepancyData{
			ReceiptID: id, SSCC: e.SSCC.String(), Kind: string(e.Kind), Expected: e.Expected, Actual: e.Actual, At: ts(e.At),
			W13Code: string(coding.W13), CBVDisposition: string(coding.CBV), SupplierRef: e.SupplierRef,
		}
	case receipt.ReceiptClosed:
		ds := make([]discrepancyData, 0, len(e.Discrepancies))
		for _, d := range e.Discrepancies {
			coding, _ := receipt.CodingOf(d.Kind)
			ds = append(ds, discrepancyData{
				LineNo: d.LineNo, SKU: string(d.SKU), Kind: string(d.Kind),
				ExpectedQty: d.ExpectedQty, ReceivedQty: d.ReceivedQty, DamagedQty: d.DamagedQty,
				W13Code: string(coding.W13), CBVDisposition: string(coding.CBV),
				ReasonCode: string(d.Reason),
			})
		}
		var tol *toleranceData
		if e.Tolerance != nil {
			tol = &toleranceData{
				OverTolerance: e.Tolerance.Band.Over, UnderTolerance: e.Tolerance.Band.Under,
				OverHardStop: e.Tolerance.Band.OverStop, UnderHardStop: e.Tolerance.Band.UnderStop,
			}
		}
		r.data = receiptClosedData{ReceiptID: id, AsnNumber: number, ClosedAt: ts(e.At), Discrepancies: ds, Tolerance: tol}
	case receipt.ReceiptStowCompleted:
		r.data = stowCompletedData{
			ReceiptID: id, AsnNumber: number, AppointmentID: string(e.AppointmentID), ArrivedAt: ts(e.ArrivedAt),
			ClosedAt: ts(e.ClosedAt), StowedAt: ts(e.StowedAt), DockToStockSeconds: e.DockToStockSeconds, CartonCount: e.CartonCount,
		}
	case receipt.ReceivingAdviceIssued:
		r.data = receivingAdviceIssued(id, number, e)
	case receipt.ReceivingAdviceOverdue:
		r.data = receivingAdviceOverdueData{
			ReceiptID: id, AsnNumber: number, LastCartonAt: ts(e.LastCartonAt), DueAt: ts(e.DueAt),
			SLASeconds: int64(e.SLA / time.Second), OverdueAt: ts(e.At),
		}
	default:
		return row{}, fmt.Errorf("kafka encoder: %s is not a published receipt event", ev.EventName())
	}
	return r, nil
}

// receivingAdviceIssued maps the advice (already bounded by the domain) to its
// payload. Lists are never null; an unmapped kind has no w13_code.
func receivingAdviceIssued(id, number string, e receipt.ReceivingAdviceIssued) receivingAdviceIssuedData {
	lines := make([]adviceLineData, 0, len(e.Lines))
	for _, l := range e.Lines {
		ds := make([]adviceDiscrepancyData, 0, len(l.Discrepancies))
		for _, d := range l.Discrepancies {
			ds = append(ds, adviceDiscrepancyData{
				Kind: string(d.Kind), Quantity: d.Quantity, W13Code: string(d.Coding.W13), CBVDisposition: string(d.Coding.CBV),
				ReasonCode: string(d.Reason),
			})
		}
		var ssccs []string
		for _, s := range l.SSCCs {
			ssccs = append(ssccs, s.String())
		}
		lines = append(lines, adviceLineData{
			LineNo: l.LineNo, SKU: string(l.SKU), GTIN: l.GTIN.String(),
			ExpectedQty: l.Expected, ReceivedQty: l.Received, AcceptedQty: l.Accepted, RejectedQty: l.Rejected, HeldQty: l.Held,
			SSCCCount: l.SSCCCount, SSCCs: ssccs, SSCCsTruncated: l.SSCCsTruncated, Discrepancies: ds,
			EarliestBestBefore: l.EarliestBestBefore, EarliestExpiry: l.EarliestExpiry,
		})
	}
	findings := make([]adviceFindingData, 0, len(e.CartonFindings))
	for _, f := range e.CartonFindings {
		coding, _ := receipt.CodingOf(f.Kind)
		findings = append(findings, adviceFindingData{
			Kind: string(f.Kind), SSCC: f.SSCC.String(), Expected: f.Expected, Actual: f.Actual, At: ts(f.At),
			W13Code: string(coding.W13), CBVDisposition: string(coding.CBV),
		})
	}
	return receivingAdviceIssuedData{
		ReceiptID: id, AsnNumber: number, DespatchAdviceRef: e.DespatchAdviceRef, SupplierRef: e.SupplierRef, OwnerRef: string(e.OwnerRef),
		IssuedAt: ts(e.At), LastCartonAt: ts(e.LastCartonAt), SLASeconds: int64(e.SLA / time.Second), WithinSLA: e.WithinSLA,
		Lines: lines, LinesTotal: e.LinesTotal, LinesTruncated: e.LinesTruncated,
		CartonFindings: findings, CartonFindingsTotal: e.CartonFindingsTotal,
	}
}
