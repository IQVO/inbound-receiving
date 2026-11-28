//go:build integration

package kafka_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"

	inboundkafka "github.com/claudioed/inbound-receiving/internal/adapters/inbound/kafka"
	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/postgres"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// ADR 0011's known limit, turned into a test: a consumer group that joins
// while its topic does not exist yet must pick the topic up once it appears,
// without a restart. The consumer starts BEFORE the topic exists; the topic
// (and one valid event) appear afterwards; the local copy must converge.

// The broker here has topic auto-creation DISABLED, and the group coordinator
// is bootstrapped BEFORE the consumer starts. Both matter:
//
//   - The shared itest broker auto-creates topics on the consumer's own
//     offset/metadata round trips, so "the topic appears only when someone
//     else creates or writes it" never happens there and the missing-topic
//     window cannot be observed.
//   - On a fresh cluster the FIRST group join fails for several seconds with
//     Group Coordinator Not Available (the internal offsets topic is still
//     bootstrapping) and keeps retrying; a consumer started against a missing
//     topic would have its first SUCCESSFUL join happen after the topic
//     appeared, masking the defect. Bootstrapping the coordinator with a
//     throwaway group first makes the consumer's join succeed immediately —
//     while its topic is still missing, exactly the window ADR 0011 observed:
//     kafka-go's leader assigns no partitions for a missing topic and, with
//     WatchPartitionChanges off (the default, and this repo's readers), no
//     watcher ever triggers the rebalance when the topic comes into being.

var (
	noAutoCreateOnce    sync.Once
	noAutoCreateBrokers []string
	noAutoCreateErr     error
)

// startKafkaNoAutoCreate starts this file's dedicated Kafka container with
// auto.create.topics.enable=false.
func startKafkaNoAutoCreate(t *testing.T) []string {
	t.Helper()
	noAutoCreateOnce.Do(func() {
		ctx := context.Background()
		container, err := tckafka.Run(ctx, "confluentinc/confluent-local:7.6.1",
			tckafka.WithClusterID("inbound-receiving-topic-wait-itest"),
			testcontainers.WithEnv(map[string]string{"KAFKA_AUTO_CREATE_TOPICS_ENABLE": "false"}),
		)
		if err != nil {
			noAutoCreateErr = err
			return
		}
		t.Cleanup(func() { _ = container.Terminate(context.Background()) })
		noAutoCreateBrokers, noAutoCreateErr = container.Brokers(ctx)
	})
	if noAutoCreateErr != nil {
		t.Fatalf("start no-auto-create kafka container: %v", noAutoCreateErr)
	}
	return noAutoCreateBrokers
}

// TestProductConsumerPicksUpTopicCreatedAfterStart is the red-first evidence
// for the topic-existence wait (ADR 0028): on a fresh cluster before the
// first product-master event, warehouse.product-master.events does not exist
// yet, and kafka-go's reader joined against the missing topic and stayed
// silent (verified on a real broker for more than two minutes, ADR 0011).
func TestProductConsumerPicksUpTopicCreatedAfterStart(t *testing.T) {
	brokers := startKafkaNoAutoCreate(t)
	bootstrapGroupCoordinator(t, brokers)
	pool := startPostgresPool(t)
	// No createTopic here on purpose: the topic must NOT exist when the
	// consumer starts.
	topic := fmt.Sprintf("warehouse.product-master.events.late-itest-%d", time.Now().UnixNano())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	skus := postgres.NewKnownSkus(pool)
	uc := &usecases.ApplyProductRegistered{UoW: postgres.NewUnitOfWork(pool), ProcessedEvents: postgres.NewProcessedEventRepo(pool), Skus: skus}
	consumer := inboundkafka.NewProductConsumerForTopic(brokers, topic, groupFor(topic), uc, logger)
	runInBackground(t, func(ctx context.Context) { _ = consumer.Run(ctx) })
	t.Cleanup(func() { _ = consumer.Close() })

	// Leave the consumer alone against the missing topic for a while: the
	// group join succeeds (the coordinator is up) and assigns nothing,
	// exactly the window ADR 0011 observed.
	time.Sleep(3 * time.Second)

	// The topic appears, with one valid event on it.
	ensureTopic(t, brokers[0], topic)
	publish(t, brokers, topic,
		kafkago.Message{Key: []byte("SKU-LATE"), Value: event(t, "late-1", "/warehouse/product-master",
			inboundkafka.TypeProductRegistered, "SKU-LATE",
			map[string]any{"sku": "SKU-LATE", "description": "late arrival", "version": 1})},
	)

	eventually(t, "the consumer picked the topic up after it appeared", func() bool {
		ok, _ := skus.Exists(context.Background(), "SKU-LATE")
		return ok
	})
}

// bootstrapGroupCoordinator joins a throwaway group on a throwaway topic and
// commits one offset, so the cluster's group coordinator (the internal
// offsets topic) is fully up before the consumer under test starts. See the
// file comment for why this matters.
func bootstrapGroupCoordinator(t *testing.T, brokers []string) {
	t.Helper()
	topic := fmt.Sprintf("bootstrap.itest-%d", time.Now().UnixNano())
	createTopic(t, brokers[0], topic)
	publish(t, brokers, topic, kafkago.Message{Key: []byte("boot"), Value: []byte("bootstrap")})
	r := kafkago.NewReader(kafkago.ReaderConfig{Brokers: brokers, Topic: topic, GroupID: groupFor(topic)})
	defer func() { _ = r.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, err := r.FetchMessage(ctx)
	if err != nil {
		t.Fatalf("bootstrap reader: %v", err)
	}
	if err := r.CommitMessages(ctx, m); err != nil {
		t.Fatalf("bootstrap commit: %v", err)
	}
}

// ensureTopic creates a one-partition topic and waits for its leader,
// tolerating the topic existing already (a metadata request naming the topic
// can auto-create it on brokers that allow auto-creation).
func ensureTopic(t *testing.T, broker, topic string) {
	t.Helper()
	conn, err := kafkago.Dial("tcp", broker)
	if err != nil {
		t.Fatalf("dial broker: %v", err)
	}
	defer conn.Close()
	if err := conn.CreateTopics(kafkago.TopicConfig{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}); err != nil &&
		!topicAlreadyExists(err) {
		t.Fatalf("create topic: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if parts, err := conn.ReadPartitions(topic); err == nil && len(parts) == 1 && parts[0].Leader.ID != 0 {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("topic %s never got a leader", topic)
}

func topicAlreadyExists(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "exists")
}
