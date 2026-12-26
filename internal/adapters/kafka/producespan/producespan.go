// Package producespan is the producer span of one published Kafka message.
package producespan

import (
	"context"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/claudioed/inbound-receiving/internal/application/errdesc"
)

// Start opens a "kafka.publish <topic>" span under the span of ctx and returns
// the headers to send, carrying that span's context in place of any stored one,
// plus the function that records the write's outcome and ends the span.
// headers is not modified.
func Start(ctx context.Context, tracerName, topic string, headers []kafkago.Header) ([]kafkago.Header, func(error)) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "kafka.publish "+topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(topic),
			semconv.MessagingOperationName("publish"),
		),
	)
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	out := make([]kafkago.Header, 0, len(headers)+len(carrier))
	seen := map[string]bool{}
	for _, h := range headers {
		if v, ok := carrier[h.Key]; ok {
			h.Value = []byte(v)
			seen[h.Key] = true
		}
		out = append(out, h)
	}
	for _, k := range otel.GetTextMapPropagator().Fields() {
		if v, ok := carrier[k]; ok && !seen[k] {
			out = append(out, kafkago.Header{Key: k, Value: []byte(v)})
		}
	}
	return out, func(err error) {
		if err != nil {
			span.SetStatus(codes.Error, errdesc.Of(err))
		}
		span.End()
	}
}

// Parent returns ctx continuing the trace stored in headers, and whether the
// headers carried one.
func Parent(ctx context.Context, headers []kafkago.Header) (context.Context, bool) {
	carrier := propagation.MapCarrier{}
	for _, h := range headers {
		carrier[h.Key] = string(h.Value)
	}
	return otel.GetTextMapPropagator().Extract(ctx, carrier), carrier["traceparent"] != ""
}
