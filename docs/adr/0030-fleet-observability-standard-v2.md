# ADR 0030: Fleet observability standard v2

## Status

Accepted (2026-12-25). Builds on [ADR 0009](./0009-trace-context-through-the-outbox-and-runtime-telemetry-and-packaging-fixes.md).

## Context

Every binary already set up OTLP traces and metrics and the outbox carried the
W3C trace context, but log lines had no trace ids, Postgres, Kafka, MCP calls
had no spans, and error texts that quote payload or row values could reach
telemetry.

## Decision

- Logs are wrapped with `telemetry.WithTraceContext`; request and message paths
  use the `*Context` calls.
- One HTTP chain (`internal/adapters/httpobs`) on REST, reports, MCP and A2A;
  `/healthz` and `/readyz` are excluded, unmatched paths are logged as
  `unmatched`.
- Every pgxpool uses `internal/adapters/pgtrace`: otelpgx with statement text,
  pool statistics, and errors reduced to their class and SQLSTATE.
- One producer span per published message (relay and dead letter) and one
  consumer span per handling attempt. The relay re-parents the stored
  `traceparent` on its own span; a row without one relays unchanged.
- One span per MCP tool call and A2A skill; client-chosen names that are not
  advertised are `unknown`.
- Logs and spans carry `internal/application/errdesc` text or a fixed reason,
  never a payload or row value. `x-dlq-error` keeps the validation or
  PostgreSQL cause; payload decode causes are value-free there too.
- The chart renders `OTEL_SERVICE_NAME` per component from `otel.serviceName`.

## Consequences

The `traceparent` a consumer receives now names the relay's producer span, in
the same trace as the request. Diagnosing a rejected event needs the
dead-letter message or the database, not the log line. No API, event, schema,
migration or business rule changes.
