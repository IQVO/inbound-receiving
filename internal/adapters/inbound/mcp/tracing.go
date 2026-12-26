package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/claudioed/inbound-receiving/internal/adapters/inbound/mcp"

// spanToolNames bounds the tool names that reach a span name: any other name a
// client sends is reported as "unknown".
var spanToolNames = map[string]bool{
	"get_asn": true, "list_asns": true, "get_appointment": true, "list_appointments": true,
	"get_receipt": true, "list_receipts": true, "list_docks": true,
}

// traceToolCalls gives every tools/call one span, including the calls the SDK
// refuses before a handler runs. Error texts quote arguments, so only the
// failure itself is recorded.
func traceToolCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		name := "unknown"
		if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil && spanToolNames[p.Name] {
			name = p.Name
		}
		ctx, span := otel.Tracer(tracerName).Start(ctx, "mcp.tool "+name,
			trace.WithAttributes(attribute.String("mcp.tool.name", name)))
		defer span.End()

		res, err := next(ctx, method, req)
		if out, ok := res.(*mcp.CallToolResult); err != nil || (ok && out != nil && out.IsError) {
			span.SetStatus(codes.Error, "tool call failed")
		}
		return res, err
	}
}
