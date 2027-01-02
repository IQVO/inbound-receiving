package kafka

import (
	"context"
	"log/slog"
	"time"

	kafkago "github.com/segmentio/kafka-go"

	"github.com/claudioed/inbound-receiving/internal/adapters/kafka/cloudevents"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// The two product-master types the packaging consumer acts on, byte-identical
// to product-master's AsyncAPI. Every other type on ProductTopic is ignored
// (ProductRegistered belongs to the product consumer, ProductPackLevelMeasured
// carries no fact receiving needs).
const (
	TypePackLevelDeclared = "com.warehouse.wms.product-master.product.ProductPackLevelDeclared"
	TypePackLevelRetired  = "com.warehouse.wms.product-master.product.ProductPackLevelRetired"
	// TypeShelfLifeDeclared feeds the shelf-life copy (ADR 0031).
	TypeShelfLifeDeclared = "com.warehouse.wms.product-master.product.ProductShelfLifeDeclared"
)

// packLevelDeclaredData is the part of product-master's ProductPackLevelDeclared
// payload the PackagingView needs (restated here, never imported; snake_case as
// product-master ships it).
type packLevelDeclaredData struct {
	SKU           string    `json:"sku"`
	Level         string    `json:"level"`
	GTIN          string    `json:"gtin"`
	ChildGTIN     string    `json:"child_gtin"`
	QtyOfChild    int64     `json:"qty_of_child"`
	UnitsPerPack  int64     `json:"units_per_pack"`
	EffectiveFrom time.Time `json:"effective_from"`
	Version       int64     `json:"version"`
}

// packLevelRetiredData is the part of ProductPackLevelRetired this service needs.
type packLevelRetiredData struct {
	GTIN        string    `json:"gtin"`
	EffectiveTo time.Time `json:"effective_to"`
	Version     int64     `json:"version"`
}

// PackLevelDeclaredApplier is the use case the consumer drives for a declared
// level (usecases.ApplyPackLevelDeclared).
type PackLevelDeclaredApplier interface {
	Handle(ctx context.Context, eventID string, d usecases.PackLevelDeclared) (usecases.Outcome, error)
}

// PackLevelRetiredApplier is the use case the consumer drives for a retired
// level (usecases.ApplyPackLevelRetired).
type PackLevelRetiredApplier interface {
	Handle(ctx context.Context, eventID, gtin string, effectiveTo time.Time, version int64) (usecases.Outcome, error)
}

// PackagingConsumer consumes ProductTopic under its OWN stable consumer group
// (a new group replays the topic from the start, so the PackagingView is
// complete whenever the service first runs) and keeps the PackagingView local
// projection (contracts R8). It never calls product-master.
type PackagingConsumer struct {
	// Reader, when set, is used as-is (unit tests inject a fake); nil means
	// Run builds the real reader, after the topic wait (ADR 0028).
	Reader   Reader
	Declared PackLevelDeclaredApplier
	Retired  PackLevelRetiredApplier
	// ShelfLife feeds the shelf-life copy (ADR 0031); nil ignores the type.
	ShelfLife ShelfLifeDeclaredApplier
	Logger    *slog.Logger
	Retry     RetryPolicy

	reader lazyReader // builds the real reader after the wait
	wait   topicWait  // ADR 0028: no group join before the topic exists
	sleep  sleepFunc  // test hook; nil => real, ctx-cancellable sleep
}

// NewPackagingConsumer reads ProductTopic from brokers under groupID (from
// PACKAGING_CONSUMER_GROUP, never a literal). It does not dial or join: the
// reader is built by Run once the topic exists (ADR 0028).
func NewPackagingConsumer(brokers []string, groupID string, declared PackLevelDeclaredApplier, retired PackLevelRetiredApplier, logger *slog.Logger) *PackagingConsumer {
	return NewPackagingConsumerForTopic(brokers, ProductTopic, groupID, declared, retired, logger)
}

// NewPackagingConsumerForTopic is NewPackagingConsumer on an explicit topic, so
// an integration test can point the identical logic at a throwaway topic.
func NewPackagingConsumerForTopic(brokers []string, topic, groupID string, declared PackLevelDeclaredApplier, retired PackLevelRetiredApplier, logger *slog.Logger) *PackagingConsumer {
	return &PackagingConsumer{
		Reader:   nil,
		reader:   lazyReader{brokers: brokers, topic: topic, groupID: groupID},
		Declared: declared,
		Retired:  retired,
		Logger:   defaultLogger(logger),
		wait:     newTopicWait(brokers, topic, logger),
	}
}

// Run consumes until ctx is cancelled or the reader fails. It first waits
// for the topic to exist (ADR 0028), then builds the reader and joins. A
// message's offset is committed only after HandleMessage returned nil.
func (c *PackagingConsumer) Run(ctx context.Context) error {
	if err := c.wait.await(ctx); err != nil {
		return err
	}
	loop := consumeLoop{
		reader: c.reader.open(c.Reader),
		handle: func(ctx context.Context, msg kafkago.Message) error { return c.HandleMessage(ctx, msg.Value) },
		logger: defaultLogger(c.Logger),
		name:   "packaging consumer",
		retry:  c.Retry,
		sleep:  c.sleep,
	}
	return loop.run(ctx)
}

// Close releases the reader (the injected one, or the one Run built).
func (c *PackagingConsumer) Close() error { return c.reader.close(c.Reader) }

// HandleMessage returns nil for everything deterministic (logged) and a
// non-nil error ONLY for a transient failure, after the unit of work rolled
// back.
func (c *PackagingConsumer) HandleMessage(ctx context.Context, value []byte) error {
	logger := defaultLogger(c.Logger)
	e, err := cloudevents.Decode(value)
	if err != nil {
		markFailed(ctx, reasonNotCloudEvent)
		logger.WarnContext(ctx, "skipping a message that is not a valid CloudEvent", "topic", ProductTopic, "error", reasonNotCloudEvent)
		return nil
	}
	switch e.Type() {
	case TypePackLevelDeclared:
		return c.declared(ctx, logger, e.ID(), func(d *packLevelDeclaredData) error { return decodeData(e, d) })
	case TypePackLevelRetired:
		return c.retired(ctx, logger, e.ID(), func(d *packLevelRetiredData) error { return decodeData(e, d) })
	case TypeShelfLifeDeclared:
		return c.shelfLife(ctx, logger, e.ID(), func(d *shelfLifeDeclaredData) error { return decodeData(e, d) })
	default:
		return nil
	}
}

var (
	declaredSpec = eventSpec[packLevelDeclaredData]{
		kind: "ProductPackLevelDeclared", processed: "pack level declared processed",
		attrs: func(d packLevelDeclaredData) []any { return []any{"sku", d.SKU, "level", d.Level, logGTIN, d.GTIN} },
	}
	retiredSpec = eventSpec[packLevelRetiredData]{
		kind: "ProductPackLevelRetired", processed: "pack level retired processed",
		attrs: func(d packLevelRetiredData) []any { return []any{logGTIN, d.GTIN} },
	}
)

const logGTIN = "gtin"

func (c *PackagingConsumer) declared(ctx context.Context, logger *slog.Logger, id string, decode func(*packLevelDeclaredData) error) error {
	return applyEvent(ctx, logger, id, declaredSpec, decode, c.applyDeclared)
}

func (c *PackagingConsumer) applyDeclared(ctx context.Context, id string, d packLevelDeclaredData) (usecases.Outcome, error) {
	return c.Declared.Handle(ctx, id, usecases.PackLevelDeclared{
		SKU: d.SKU, Level: d.Level, GTIN: d.GTIN, ChildGTIN: d.ChildGTIN, QtyOfChild: d.QtyOfChild,
		UnitsPerPack: d.UnitsPerPack, EffectiveFrom: d.EffectiveFrom, Version: d.Version,
	})
}

func (c *PackagingConsumer) retired(ctx context.Context, logger *slog.Logger, id string, decode func(*packLevelRetiredData) error) error {
	return applyEvent(ctx, logger, id, retiredSpec, decode, c.applyRetired)
}

func (c *PackagingConsumer) applyRetired(ctx context.Context, id string, d packLevelRetiredData) (usecases.Outcome, error) {
	return c.Retired.Handle(ctx, id, d.GTIN, d.EffectiveTo, d.Version)
}
