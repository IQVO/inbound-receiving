package kafka

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	tracingSecret      = "value-that-must-not-leak"
	tracingTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	tracingTraceparent = "00-" + tracingTraceID + "-00f067aa0ba902b7-01"
)

func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})
	return rec
}

// A poison event gets a failed consume span in the producer's trace and a
// producer span for its dead letter, and its payload reaches neither the
// logs, the spans nor x-dlq-error.
func TestConsumeAndDeadLetterAreTracedWithoutPayloadValues(t *testing.T) {
	rec := recordSpans(t)
	value := anWire(t, "evt-poison", "com.warehouse.wms.inbound-receiving.asn.ASNRegistered", "ASN-1",
		time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC), map[string]any{"asn_number": "ASN-1", "expected_arrival": tracingSecret})
	reader := &fakeReader{queue: []kafkago.Message{{
		Topic: "warehouse.inbound-receiving.analytics", Value: value,
		Headers: []kafkago.Header{{Key: "traceparent", Value: []byte(tracingTraceparent)}},
	}}}
	dlq := &fakeDLQ{}
	logs := &lockedBuffer{}
	c := &AnalyticsConsumer{
		Reader: reader, Projection: &recordingProjection{}, DLQ: dlq, DLQTopic: "dlq",
		Logger: slog.New(slog.NewJSONHandler(logs, nil)),
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop := consumeLoop{reader: reader, handle: c.HandleMessage, logger: c.Logger, name: "test"}
		_ = loop.run(ctx)
	}()
	waitFor(t, func() bool { return len(reader.commits()) == 1 })
	cancel()
	<-done

	written := dlq.written()
	if len(written) != 1 {
		t.Fatalf("dead letters = %d, want 1: %s", len(written), logs.String())
	}
	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range rec.Ended() {
		spans[s.Name()] = s
		if s.SpanContext().TraceID().String() != tracingTraceID {
			t.Errorf("span %q left the producer's trace", s.Name())
		}
	}
	consume, publish := spans["kafka.consume warehouse.inbound-receiving.analytics"], spans["kafka.publish dlq"]
	if consume == nil || publish == nil {
		t.Fatalf("spans = %v", spans)
	}
	if consume.Status().Code != codes.Error || publish.Parent().SpanID() != consume.SpanContext().SpanID() {
		t.Errorf("consume status = %v, dead-letter parent = %s", consume.Status(), publish.Parent().SpanID())
	}
	var all bytes.Buffer
	all.WriteString(logs.String() + consume.Status().Description)
	for _, h := range written[0].Headers {
		all.Write(h.Value)
		if h.Key == "traceparent" && !strings.Contains(string(h.Value), publish.SpanContext().SpanID().String()) {
			t.Errorf("dead-letter traceparent = %s, want the producer span", h.Value)
		}
	}
	if strings.Contains(all.String(), tracingSecret) {
		t.Errorf("payload value leaked: %s", all.String())
	}
	if !strings.Contains(logs.String(), "analytics: dead-lettering") {
		t.Errorf("no dead-letter log line: %s", logs.String())
	}
}
