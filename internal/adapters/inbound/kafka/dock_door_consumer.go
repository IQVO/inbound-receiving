package kafka

import (
	"context"
	"errors"
	"log/slog"

	kafkago "github.com/segmentio/kafka-go"

	"github.com/claudioed/inbound-receiving/internal/adapters/kafka/cloudevents"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// FacilityTopic is facility-layout's integration topic.
const FacilityTopic = "warehouse.facility.events"

// The only facility-layout types the dock-door consumer acts on,
// byte-identical to its AsyncAPI.
const (
	TypeLocationSlotRegistered     = "com.warehouse.wms.facility-layout.locationslot.LocationSlotRegistered"
	TypeLocationSlotDecommissioned = "com.warehouse.wms.facility-layout.locationslot.LocationSlotDecommissioned"
)

// locationSlotData mirrors the part of facility-layout's camelCase
// LocationSlotRegistered / LocationSlotDecommissioned payloads this service
// needs. An absent role arrives as "".
type locationSlotData struct {
	LocationCode string `json:"locationCode"`
	Role         string `json:"role"`
	DockFlow     string `json:"dockFlow"`
}

// DoorRegistrar and StringEventUseCase are the use cases the dock-door
// consumer drives.
type (
	DoorRegistrar interface {
		Handle(ctx context.Context, eventID string, slot usecases.LocationSlot) (usecases.Outcome, error)
	}
)

// DockDoorConsumer consumes FacilityTopic under a stable consumer group and
// keeps the dock_doors local copy (ADR 0003).
type DockDoorConsumer struct {
	// Reader, when set, is used as-is (unit tests inject a fake); nil means
	// Run builds the real reader, after the topic wait (ADR 0028).
	Reader        Reader
	Registered    DoorRegistrar
	Decommissions StringEventUseCase
	Logger        *slog.Logger
	Retry         RetryPolicy

	reader lazyReader // builds the real reader after the wait
	wait   topicWait  // ADR 0028: no group join before the topic exists
	sleep  sleepFunc  // test hook; nil => real, ctx-cancellable sleep
}

// NewDockDoorConsumer reads FacilityTopic from brokers under groupID (from
// DOCK_DOOR_CONSUMER_GROUP, never a literal). It does not dial or join: the
// reader is built by Run once the topic exists (ADR 0028).
func NewDockDoorConsumer(brokers []string, groupID string, reg DoorRegistrar, dec StringEventUseCase, logger *slog.Logger) *DockDoorConsumer {
	return NewDockDoorConsumerForTopic(brokers, FacilityTopic, groupID, reg, dec, logger)
}

// NewDockDoorConsumerForTopic is NewDockDoorConsumer on an explicit topic.
func NewDockDoorConsumerForTopic(brokers []string, topic, groupID string, reg DoorRegistrar, dec StringEventUseCase, logger *slog.Logger) *DockDoorConsumer {
	return &DockDoorConsumer{
		Reader:        nil,
		reader:        lazyReader{brokers: brokers, topic: topic, groupID: groupID},
		Registered:    reg,
		Decommissions: dec,
		Logger:        defaultLogger(logger),
		wait:          newTopicWait(brokers, topic, logger),
	}
}

// Run consumes until ctx is cancelled or the reader fails. It first waits
// for the topic to exist (ADR 0028), then builds the reader and joins.
func (c *DockDoorConsumer) Run(ctx context.Context) error {
	if err := c.wait.await(ctx); err != nil {
		return err
	}
	loop := consumeLoop{
		reader: c.reader.open(c.Reader),
		handle: func(ctx context.Context, msg kafkago.Message) error { return c.HandleMessage(ctx, msg.Value) },
		logger: defaultLogger(c.Logger),
		name:   "dock door consumer",
		retry:  c.Retry,
		sleep:  c.sleep,
	}
	return loop.run(ctx)
}

// Close releases the reader (the injected one, or the one Run built).
func (c *DockDoorConsumer) Close() error { return c.reader.close(c.Reader) }

// HandleMessage returns nil for everything deterministic (logged) and a
// non-nil error ONLY for a transient failure.
func (c *DockDoorConsumer) HandleMessage(ctx context.Context, value []byte) error {
	logger := defaultLogger(c.Logger)
	e, err := cloudevents.Decode(value)
	if err != nil {
		markFailed(ctx, reasonNotCloudEvent)
		logger.WarnContext(ctx, "skipping a message that is not a valid CloudEvent", "topic", FacilityTopic, "error", reasonNotCloudEvent)
		return nil
	}
	if e.Type() != TypeLocationSlotRegistered && e.Type() != TypeLocationSlotDecommissioned {
		return nil
	}
	var data locationSlotData
	if err := decodeData(e, &data); err != nil {
		markFailed(ctx, sanitizeErr(err))
		logger.WarnContext(ctx, "skipping a malformed location slot payload", "event_id", sanitizeLog(e.ID()), "type", sanitizeLog(e.Type()), "error", sanitizeErr(err))
		return nil
	}
	var outcome usecases.Outcome
	if e.Type() == TypeLocationSlotRegistered {
		outcome, err = c.Registered.Handle(ctx, e.ID(), usecases.LocationSlot{LocationCode: data.LocationCode, Role: data.Role, DockFlow: data.DockFlow})
	} else {
		outcome, err = c.Decommissions.Handle(ctx, e.ID(), data.LocationCode)
	}
	if errors.Is(err, usecases.ErrInvalidEvent) {
		markFailed(ctx, reasonInvalidEvent)
		logger.WarnContext(ctx, "skipping an invalid location slot event", "event_id", sanitizeLog(e.ID()), "type", sanitizeLog(e.Type()), "location_code", sanitizeLog(data.LocationCode), "error", reasonInvalidEvent)
		return nil
	}
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "location slot event processed", "event_id", sanitizeLog(e.ID()), "type", sanitizeLog(e.Type()), "location_code", sanitizeLog(data.LocationCode), "outcome", sanitizeLog(string(outcome)))
	return nil
}
