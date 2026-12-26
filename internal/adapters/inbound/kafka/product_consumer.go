package kafka

import (
	"context"
	"errors"
	"log/slog"

	kafkago "github.com/segmentio/kafka-go"

	"github.com/claudioed/inbound-receiving/internal/adapters/kafka/cloudevents"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// ProductTopic is product-master's integration topic.
const ProductTopic = "warehouse.product-master.events"

// TypeProductRegistered is the only type the product consumer acts on,
// byte-identical to product-master's AsyncAPI. Every other type on the topic
// is ignored.
const TypeProductRegistered = "com.warehouse.wms.product-master.product.ProductRegistered"

// productRegisteredData is the part of product-master's v1 ProductRegistered
// payload this service needs (restated here, never imported).
type productRegisteredData struct {
	SKU string `json:"sku"`
}

// ProductConsumer consumes ProductTopic under a stable consumer group and
// keeps the known_skus local copy (ADR 0003). It drives the shared
// StringEventUseCase port (usecases.ApplyProductRegistered): the SKU is the
// single-string payload.
type ProductConsumer struct {
	// Reader, when set, is used as-is (unit tests inject a fake); nil means
	// Run builds the real reader, after the topic wait (ADR 0028).
	Reader Reader
	Apply  StringEventUseCase
	Logger *slog.Logger
	Retry  RetryPolicy

	reader lazyReader // builds the real reader after the wait
	wait   topicWait  // ADR 0028: no group join before the topic exists
	sleep  sleepFunc  // test hook; nil => real, ctx-cancellable sleep
}

// NewProductConsumer reads ProductTopic from brokers under groupID (from
// PRODUCT_CONSUMER_GROUP, never a literal). It does not dial and does not
// join: the reader is built by Run once the topic exists (ADR 0028).
func NewProductConsumer(brokers []string, groupID string, apply StringEventUseCase, logger *slog.Logger) *ProductConsumer {
	return NewProductConsumerForTopic(brokers, ProductTopic, groupID, apply, logger)
}

// NewProductConsumerForTopic is NewProductConsumer on an explicit topic, so an
// integration test can point the identical logic at a throwaway topic.
func NewProductConsumerForTopic(brokers []string, topic, groupID string, apply StringEventUseCase, logger *slog.Logger) *ProductConsumer {
	return &ProductConsumer{
		Reader: nil,
		reader: lazyReader{brokers: brokers, topic: topic, groupID: groupID},
		Apply:  apply,
		Logger: defaultLogger(logger),
		wait:   newTopicWait(brokers, topic, logger),
	}
}

// Run consumes until ctx is cancelled or the reader fails. It first waits
// for the topic to exist (ADR 0028: a group joined against a missing topic
// never picks it up), then builds the reader and joins. A message's offset
// is committed only after HandleMessage returned nil.
func (c *ProductConsumer) Run(ctx context.Context) error {
	if err := c.wait.await(ctx); err != nil {
		return err
	}
	loop := consumeLoop{
		reader: c.reader.open(c.Reader),
		handle: func(ctx context.Context, msg kafkago.Message) error { return c.HandleMessage(ctx, msg.Value) },
		logger: defaultLogger(c.Logger),
		name:   "product consumer",
		retry:  c.Retry,
		sleep:  c.sleep,
	}
	return loop.run(ctx)
}

// Close releases the reader (the injected one, or the one Run built).
func (c *ProductConsumer) Close() error { return c.reader.close(c.Reader) }

// HandleMessage returns nil for everything deterministic (logged) and a
// non-nil error ONLY for a transient failure, after the unit of work rolled
// back.
func (c *ProductConsumer) HandleMessage(ctx context.Context, value []byte) error {
	logger := defaultLogger(c.Logger)
	e, err := cloudevents.Decode(value)
	if err != nil {
		markFailed(ctx, reasonNotCloudEvent)
		logger.WarnContext(ctx, "skipping a message that is not a valid CloudEvent", "topic", ProductTopic, "error", reasonNotCloudEvent)
		return nil
	}
	if e.Type() != TypeProductRegistered {
		return nil
	}
	var data productRegisteredData
	if err := decodeData(e, &data); err != nil {
		markFailed(ctx, sanitizeErr(err))
		logger.WarnContext(ctx, "skipping a malformed ProductRegistered payload", "event_id", sanitizeLog(e.ID()), "error", sanitizeErr(err))
		return nil
	}
	outcome, err := c.Apply.Handle(ctx, e.ID(), data.SKU)
	if errors.Is(err, usecases.ErrInvalidEvent) {
		markFailed(ctx, reasonInvalidEvent)
		logger.WarnContext(ctx, "skipping an invalid ProductRegistered", "event_id", sanitizeLog(e.ID()), "sku", sanitizeLog(data.SKU), "error", reasonInvalidEvent)
		return nil
	}
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "product registered processed", "event_id", sanitizeLog(e.ID()), "sku", sanitizeLog(data.SKU), "outcome", sanitizeLog(string(outcome)))
	return nil
}
