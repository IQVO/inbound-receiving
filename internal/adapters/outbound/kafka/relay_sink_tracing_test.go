package kafka

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/claudioed/inbound-receiving/internal/application/outbox"
)

// Each published message gets a producer span under the stored trace, and the
// sent traceparent names that span; a row without one relays unchanged.
func TestRelaySink_ProducerSpans(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})

	w := &fakeWriter{}
	sink := NewRelaySinkWithWriter(w)
	const traceID, parentID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	err := sink.Send(context.Background(),
		outbox.Message{Topic: "t", Headers: []outbox.Header{{Key: "traceparent", Value: "00-" + traceID + "-" + parentID + "-01"}}},
		outbox.Message{Topic: "t"},
	)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	first := spans[0]
	if first.Name() != "kafka.publish t" || first.SpanKind() != trace.SpanKindProducer || first.Parent().SpanID().String() != parentID {
		t.Errorf("span = %s %v parent %s", first.Name(), first.SpanKind(), first.Parent().SpanID())
	}
	sent := w.got[0].Headers
	if len(sent) != 1 || !strings.Contains(string(sent[0].Value), first.SpanContext().SpanID().String()) {
		t.Errorf("sent headers = %v, want the producer span's traceparent", sent)
	}
	if len(w.got[1].Headers) != 0 {
		t.Errorf("untraced row gained headers: %v", w.got[1].Headers)
	}
}
