//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/postgres"
)

// The pool traces statements, and neither a bound value nor an error text that
// quotes one reaches a span.
func TestNewPool_TracesWithoutValues(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	// otelpgx only adds child spans, so the queries run under a parent.
	ctx, parent := otel.Tracer("test").Start(context.Background(), "parent")
	pool, err := postgres.NewPool(ctx, startPostgresPool(t).Config().ConnString())
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	const secret = "value-that-must-not-leak"
	var n int
	err = pool.QueryRow(ctx, "SELECT CAST($1::text AS int)", secret).Scan(&n)
	if err == nil || !strings.Contains(err.Error(), secret) {
		t.Fatalf("want a PostgreSQL error quoting the value, got %v", err)
	}
	parent.End()

	var statement, failed bool
	for _, s := range rec.Ended() {
		dump := s.Name() + " " + s.Status().Description
		for _, e := range s.Events() {
			dump += fmt.Sprint(e.Attributes)
		}
		for _, kv := range s.Attributes() {
			dump += " " + kv.Value.String()
		}
		statement = statement || strings.Contains(dump, "CAST($1::text AS int)")
		failed = failed || strings.Contains(dump, "22P02")
		if strings.Contains(dump, secret) {
			t.Errorf("span %q carries the value: %s", s.Name(), dump)
		}
	}
	if !statement || !failed {
		t.Errorf("statement traced = %v, SQLSTATE recorded = %v", statement, failed)
	}
}
