package mcp_test

import (
	"context"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/claudioed/inbound-receiving/internal/adapters/outbound/memory"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// Every advertised tool keeps its name on its span, a failed or refused call
// is an error span, and no argument reaches a span.
func TestEveryToolCallHasASpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	session := connectSession(t, depsFor(memory.NewAsnRepo(), memory.NewAppointmentRepo(), memory.NewReceiptRepo(),
		memory.NewDockDoors(), usecases.ModeKafka))
	ctx := context.Background()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	call := func(name string, args map[string]any) sdktrace.ReadOnlySpan {
		t.Helper()
		before := len(rec.Ended())
		_, _ = session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		spans := rec.Ended()[before:]
		if len(spans) != 1 {
			t.Fatalf("%s: spans = %d, want 1", name, len(spans))
		}
		return spans[0]
	}
	for _, tool := range tools.Tools {
		if got := call(tool.Name, nil).Name(); got != "mcp.tool "+tool.Name {
			t.Errorf("span name = %q, want the tool %q", got, tool.Name)
		}
	}
	const secret = "value-that-must-not-leak"
	for name, s := range map[string]sdktrace.ReadOnlySpan{
		"mcp.tool get_asn": call("get_asn", map[string]any{"asn_number": secret}),
		"mcp.tool unknown": call(secret, nil),
	} {
		if s.Name() != name || s.Status().Code != codes.Error || strings.Contains(s.Status().Description, secret) {
			t.Errorf("span = %q %v, want failed %q", s.Name(), s.Status(), name)
		}
	}
}
