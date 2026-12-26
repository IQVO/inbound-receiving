package a2a

import (
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// A client-chosen skill id or argument never reaches a span.
func TestSkillSpansCarryNoClientText(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	const secret = "value-that-must-not-leak"
	w := newWire(t, newFixture().deps())
	w.skill(t, secret, nil)
	w.skill(t, skillAsnReceivingStatus, map[string]any{"asnNumber": secret})

	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	for i, want := range []string{"a2a.skill unknown", "a2a.skill " + skillAsnReceivingStatus} {
		s := spans[i]
		if s.Name() != want || s.Status().Code != codes.Error || strings.Contains(s.Status().Description, secret) {
			t.Errorf("span = %q %v, want failed %q", s.Name(), s.Status(), want)
		}
		for _, kv := range s.Attributes() {
			if strings.Contains(kv.Value.String(), secret) {
				t.Errorf("attribute %s carries client text", kv.Key)
			}
		}
	}
}
