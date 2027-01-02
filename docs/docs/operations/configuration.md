---
id: configuration
title: Configuration
sidebar_label: Configuration
---

# Configuration

inbound-receiving ships **four binaries**, each configured only through
environment variables. There are no config files and no flags. Every table
below was built from the binary's `main.go` (and the adapter helpers it calls);
the "Source" column names the file that reads the variable.

| Binary | Role | Default listen address |
|---|---|---|
| `cmd/api` | REST API, local-copy Kafka consumers, outbox relay | `:8080` (`HTTP_ADDR`) |
| `cmd/mcp` | Read-only MCP server (Streamable HTTP) | `:8090` (`MCP_ADDR`) |
| `cmd/a2a` | Read-only A2A agent (JSON-RPC over HTTP) | `:8093` (`A2A_ADDR`) |
| `cmd/inbound-projector` | Analytics writer: consumes the analytics topic, projects into the analytical database | `:8091` admin port (`ADMIN_ADDR`) |
| `cmd/inbound-reports` | Read-only analytics reports over HTTP | `:8092` (`HTTP_ADDR`) |

Misconfiguration is refused at boot: each binary validates its environment
before opening any connection and exits non-zero with a message naming the
variable (for example `PRODUCT_CONSUMER_GROUP is required: the product consumer
always runs on real Kafka`).

**Postgres and Kafka are the only runtime** ([ADR 0011](/docs/adr/0011-postgres-and-kafka-are-the-only-runtime)):
there is no in-memory mode, no log sink, no optional relay and no consumer that
can be switched off. The `*_MODE` and `EVENT_PUBLISHER` names are kept because
the chart and warehouse-infra set them, but their only legal value is `kafka`.

## `cmd/api`

| Variable | Default | Required? | Meaning | Source |
|---|---|---|---|---|
| `HTTP_ADDR` | `:8080` | no | Listen address of the REST server (`/healthz`, `/readyz`, `/metrics` and every route of `apis/openapi.yaml`). | `cmd/api/main.go` |
| `DATABASE_URL` | unset | **yes** | Postgres DSN of the OLTP database. Missing = boot error (`DATABASE_URL is required`); there is no in-memory mode. The embedded migrations run first, then a pgx pool is opened and pinged. | `cmd/api/main.go` |
| `MIGRATIONS_DATABASE_URL` | value of `DATABASE_URL` | no | DSN used **only** for the boot migrations. Point it at Postgres directly when `DATABASE_URL` goes through PgBouncer: golang-migrate's session-scoped advisory lock does not survive transaction pooling. | `cmd/api/main.go` |
| `EVENT_PUBLISHER` | `kafka` | no | Kept because the chart and warehouse-infra set it. Unset or `kafka` publishes the outbox to Kafka; `log` is a boot error (`EVENT_PUBLISHER=log is not supported`) and any other value is too. The relay is always on. | `cmd/api/main.go` |
| `KAFKA_BROKERS` | unset | **yes** | Comma-separated broker list used by the relay sink, by the two local-copy consumers and by the `/readyz` Kafka check. Missing = boot error (`KAFKA_BROKERS is required`). Locally the fleet broker is `localhost:9092` (`docker compose up -d --wait`). | `cmd/api/main.go` |
| `OUTBOX_RELAY_INTERVAL` | `1s` | no | Relay poll interval. Accepts a Go duration (`500ms`, `2s`) or plain seconds (`2`, `0.5`). Malformed or non-positive values log a warning and fall back to `1s`. | `cmd/api/main.go`, `internal/adapters/outbound/outbox/relay.go` |
| `OUTBOX_MAX_ATTEMPTS` | `20` | no | Relay attempt cap ([ADR 0007](/docs/adr/0007-outbox-relay-attempt-cap)): a row that failed this many times is no longer claimed and is logged once at ERROR; it stays in `outbox_events` until re-armed (`UPDATE outbox_events SET attempts = 0 WHERE id = ...`, see the runbook). `0` = unlimited. Negative or unparsable values log a warning and use `20`. Chart: `config.outboxMaxAttempts`. | `cmd/api/main.go`, `internal/adapters/outbound/outbox/relay.go` |
| `CARTON_MAX_GROSS_WEIGHT_G` | `0` | no | `CartonOverLimit` weight limit in grams ([ADR 0014](/docs/adr/0014-carton-discrepancies-over-limit-mixed-count-and-label-data)): a carton whose DECLARED `grossWeightG` is above it is still accepted and raises `CartonDiscrepancyRaised`. `0` or unset = unchecked; negative or unparsable values log a warning and are unchecked. Chart: `config.cartonMaxGrossWeightG` (a negative value is refused at render). | `cmd/api/main.go`, `internal/domain/receipt/carton.go` |
| `CARTON_MAX_LONGEST_SIDE_MM` | `0` | no | `CartonOverLimit` size limit in millimetres, compared with the longest side of the declared `dims`; same semantics as `CARTON_MAX_GROSS_WEIGHT_G`. Chart: `config.cartonMaxLongestSideMm`. | `cmd/api/main.go`, `internal/domain/receipt/carton.go` |
| `HOUSEKEEPING_INTERVAL` | `1h` | no | Housekeeping sweeper interval ([ADR 0010](/docs/adr/0010-housekeeping-sweeper)); it sweeps once at start, then every interval. `0` disables the sweeper. Go duration or plain seconds; negative or malformed values log a warning and use the default. Chart: `config.housekeepingInterval` (via the ConfigMap). | `cmd/api/main.go`, `internal/adapters/outbound/postgres/sweeper.go` |
| `IDEMPOTENCY_KEY_TTL` | `24h` | no | `idempotency_keys` rows older than this are deleted: a retry after the TTL runs the handler again. `0` keeps keys forever. Chart: `config.idempotencyKeyTTL`. | `internal/adapters/outbound/postgres/sweeper.go` |
| `OUTBOX_RETENTION` | `168h` | no | PUBLISHED `outbox_events` rows older than this are deleted. Unpublished rows (including rows excluded at the attempt cap) are never swept. `0` keeps them forever. Chart: `config.outboxRetention`. | `internal/adapters/outbound/postgres/sweeper.go` |
| `PROCESSED_EVENTS_RETENTION` | `720h` | no | `processed_events` dedupe marks older than this are deleted. Keep it above the consumed topics' retention (Kafka default 7 days), or an older redelivery is applied again. `0` keeps marks forever. Chart: `config.processedEventsRetention`. | `internal/adapters/outbound/postgres/sweeper.go` |
| `RECEIVING_ADVICE_SLA` | `24h` | no | Committed window of the receiving advice after the last unit received ([ADR 0023](/docs/adr/0023-receiving-advice-at-close-with-standard-discrepancy-vocabulary)). The advice is issued at close, so `within_sla` is false only when the close comes later; the housekeeping tick raises `ReceivingAdviceOverdue` once for an Open receipt past the window. Go duration or plain seconds; zero, negative or malformed values log a warning and use `24h`. Chart: `config.receivingAdviceSla` (ConfigMap, `envFrom`). | `cmd/api/config.go`, `cmd/api/wire.go` |
| `RECEIVING_SITE_GLNS` | empty (rule off) | no | Comma-separated GLNs of the sites this receiving serves ([ADR 0024](/docs/adr/0024-gs1-label-receiving-validation-destination-earliest-best-before-and-receiver-assigned-sscc)). When set, a scanned label whose ship-to GLN (AI 410) names another GLN is refused as `WrongDestination` and nothing is booked; a label with no AI 410 is never refused for it. A malformed GLN (not 13 digits or a bad check digit) **refuses to boot**, naming the variable. Chart: `config.receivingSiteGlns` (ConfigMap, rendered only when set). | `cmd/api/config.go`, `cmd/api/wire.go` |
| `RECEIVING_SITE_TIMEZONE` | `UTC` | no | IANA time zone of the site ([ADR 0031](/docs/adr/0031-goods-dates-are-captured-and-checked-at-receiving)): its calendar date is "today" when goods expiry dates are checked at the dock. An unknown zone (or `Local`) **refuses to boot**. Chart: `config.receivingSiteTimezone`. | `cmd/api/config.go` |
| `RECEIVER_GS1_COMPANY_PREFIX` | empty (AssignSscc answers 409) | no | The GS1 company prefix, 7 to 10 digits, the receiver builds its own SSCCs from (`POST /receipts/{id}/sscc-assignments`, [ADR 0024](/docs/adr/0024-gs1-label-receiving-validation-destination-earliest-best-before-and-receiver-assigned-sscc)). It is a **licensed GS1 asset the business supplies: there is no default**. Unset, that endpoint answers `409 sscc-prefix-not-configured`. A malformed value refuses to boot. At boot the per-prefix Postgres sequence `sscc_serial_<prefix>` is created (the database role needs `CREATE` on the schema); serials are never reused. Quote it in Helm: a leading zero is part of the prefix. Chart: `config.receiverGs1CompanyPrefix` (ConfigMap, a malformed value fails `helm template`). | `cmd/api/config.go`, `cmd/api/wire.go`, `internal/adapters/outbound/postgres/ssccserials.go` |
| `PRODUCT_MODE` | `kafka` | no | The only mode is `kafka` (the default): the product consumer always runs and `POST /asns` rejects SKUs that are not in the local copy (ADR 0003). `permissive` and `off` are boot errors (`PRODUCT_MODE=permissive is not supported: this context runs on real Kafka`); any other value is a boot error too. | `cmd/api/main.go` |
| `PRODUCT_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the product consumer. Missing = boot error. There is no default on purpose: a random group would re-read the topic on every restart. | `cmd/api/main.go` |
| `DOCK_DOOR_MODE` | `kafka` | no | The only mode is `kafka` (the default): the dock-door consumer always runs and `GET /docks` lists the known inbound doors. `permissive` and `off` are boot errors. `GET /docks` always reports `mode: kafka`. | `cmd/api/main.go` |
| `DOCK_DOOR_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the dock-door consumer. Missing = boot error. | `cmd/api/main.go` |
| `PACKAGING_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the packaging consumer, which feeds the packaging view (pack level to eaches factor, used by case-level scans) from product-master's `ProductPackLevelDeclared` / `ProductPackLevelRetired` on `warehouse.product-master.events`. Missing = boot error. Chart: `config.packagingConsumerGroup`. | `cmd/api/main.go` |
| `DOCK_APPOINTMENT_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the dock-appointment consumer, which feeds the `appointments` local copy from dock-scheduling's `DockAppointmentBooked` / `DockAppointmentCancelled` (ADR 0019) and keeps its door and window current from `DockAppointmentRescheduled` / `DockAppointmentDoorReassigned` (ADR 0020) on `warehouse.dock-scheduling.events`. Missing = boot error; there is no off switch. Chart: `config.dockAppointmentConsumerGroup`. | `cmd/api/main.go` |
| `VISIT_ARRIVAL_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the visit-arrival consumer, which feeds the `visit_arrivals` local copy from yard-management's `VisitCheckedIn` on `warehouse.yard-management.events` (ADR 0021). Missing = boot error; there is no off switch. The topic may not exist yet: the reader retries and logs, readiness does not depend on it. Chart: `config.visitArrivalConsumerGroup`; warehouse-infra pins `inbound-receiving-visit-arrivals`. | `cmd/api/main.go` |
| `CARTON_STOW_CONSUMER_GROUP` | unset | **yes** | Stable consumer group of the carton-stow consumer, which feeds the `carton_stows` local copy from inventory-storage's `ContainerStowed` on `warehouse.inventory.events` (ADR 0021). Missing = boot error; there is no off switch. Chart: `config.cartonStowConsumerGroup`; warehouse-infra pins `inbound-receiving-carton-stows`. | `cmd/api/main.go` |
| `CORS_ALLOWED_ORIGINS` | `http://localhost:5173` | no | Comma-separated list of browser origins allowed by the CORS middleware (methods `GET`, `POST`; headers `Accept`, `Content-Type`, `Idempotency-Key`, `If-Match`; exposed `ETag`, `Location`). The default is the console shell's Vite dev port; add `http://localhost:5193` to call the API from the standalone `web/` remote. | `internal/adapters/inbound/http/server.go` |
| `SHUTDOWN_DRAIN_DELAY` | `5s` | no | Time between flipping `/readyz` to 503 on SIGTERM and closing the listener. `0` disables the wait; negative or unparsable values log a warning and use `5s`. | `cmd/api/main.go` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | no | OTLP/gRPC collector endpoint (insecure) for traces and metrics. A missing collector never blocks boot; telemetry is dropped. | `cmd/api/main.go`, `internal/adapters/outbound/telemetry/telemetry.go` |
| `OTEL_SERVICE_NAME` | the binary's own name | no | Overrides `service.name`; the chart sets it per component from `otel.serviceName`. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `SERVICE_VERSION` | `dev` | no | `service.version` resource attribute on every span and metric. | `cmd/api/main.go` |
| `ENVIRONMENT` | `local` | no | `deployment.environment.name` resource attribute. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`/`warning` or `error` (case-insensitive; anything else = `info`). Logs are JSON on stdout. | `cmd/api/main.go` |

Validation rules enforced by `loadConfig` (all raised before anything is opened
or the listener binds; each message names the variable):

- `DATABASE_URL`, `KAFKA_BROKERS`, `PRODUCT_CONSUMER_GROUP` and
  `DOCK_DOOR_CONSUMER_GROUP` unset → boot error.
- `PRODUCT_MODE` / `DOCK_DOOR_MODE` = `permissive` or `off` → boot error
  (`<NAME>=permissive is not supported: this context runs on real Kafka`);
  an unknown value → boot error.
- `EVENT_PUBLISHER=log` → boot error; an unknown value → boot error.

`GET /readyz` is 200 only while the drain gate is open, Postgres answers a ping
and a Kafka broker answers a topic-less metadata request; a failed dependency is
a `503 dependency-unavailable` problem naming it (verdict cached 3 s, one round
bounded to 2 s). It never requires topics: the broker auto-creates the output
topics on first write. `/healthz` stays liveness only.

Kafka is dialled lazily by the consumers (inside `Run`) and the relay sink (on
its first send), so an unreachable broker never blocks boot: the pod is simply
not ready until the broker answers. Postgres is not lazy: see
[boot retry](#boot-retry) below.

Fixed (not configurable) values in `cmd/api`: HTTP read-header timeout 5 s,
graceful HTTP shutdown 10 s, worker (consumer/relay) drain 10 s, pgx pool
`MaxConns = 10` with `statement_timeout = 5s` on every connection
(`internal/adapters/outbound/postgres/pool.go`).

## `cmd/mcp`

The MCP binary is read-only: it never starts the outbox relay or the
consumers and never reads `EVENT_PUBLISHER`, `KAFKA_BROKERS` or the consumer
group variables. It reads the same Postgres as `cmd/api`, so `DATABASE_URL` is
mandatory here too.

| Variable | Default | Required? | Meaning | Source |
|---|---|---|---|---|
| `MCP_ADDR` | `:8090` | no | Listen address of the MCP Streamable HTTP server (mounted at `/` and `/mcp`, plus `GET /healthz`). | `cmd/mcp/main.go` |
| `DATABASE_URL` | unset | **yes** | OLTP Postgres DSN, the same database as `cmd/api`. Missing = boot error (`DATABASE_URL is required`); there is no in-memory mode. The embedded migrations run first (so the MCP server can boot before `cmd/api` on a fresh database). | `cmd/mcp/main.go` |
| `MIGRATIONS_DATABASE_URL` | value of `DATABASE_URL` | no | Direct DSN for the boot migrations only (same PgBouncer reason as `cmd/api`). | `cmd/mcp/main.go` |
| `DOCK_DOOR_MODE` | `kafka` | no | Only selects the mode the `list_docks` tool reports (always `kafka`), so it matches `cmd/api`. No consumer runs here. `permissive`, `off` and unknown values are boot errors. | `cmd/mcp/main.go` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | no | OTLP/gRPC collector endpoint. | `cmd/mcp/main.go` |
| `OTEL_SERVICE_NAME` | the binary's own name | no | Overrides `service.name`; the chart sets it per component from `otel.serviceName`. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `SERVICE_VERSION` | `dev` | no | `service.version` resource attribute (service name `inbound-receiving-mcp`). | `cmd/mcp/main.go` |
| `ENVIRONMENT` | `local` | no | `deployment.environment.name` resource attribute. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`/`warning`, `error`. | `cmd/mcp/main.go` |

## `cmd/a2a`

The A2A binary ([ADR 0016](/docs/adr/0016-a2a-inbound-adapter)) is read-only
like `cmd/mcp`: it never starts the outbox relay or the consumers, writes no
outbox row and never reads `EVENT_PUBLISHER`, `KAFKA_BROKERS`, the consumer
group variables or `DOCK_DOOR_MODE`. It reads the same Postgres as `cmd/api`.
A missing mandatory variable is a boot error naming it, raised before
telemetry, any connection and the listener.

| Variable | Default | Required? | Meaning | Source |
|---|---|---|---|---|
| `A2A_ADDR` | `:8093` | no | Listen address. The JSON-RPC endpoint is mounted at `/` and `/a2a`, the Agent Card at `/.well-known/agent-card.json`; `GET /healthz` is the probe target. | `cmd/a2a/main.go` |
| `A2A_AGENT_URL` | unset | **yes** | Absolute `http(s)` URL of the JSON-RPC endpoint, advertised on the Agent Card. Unset or not absolute = boot error (`A2A_AGENT_URL is required`). The chart defaults it to `http://<release>-a2a.<ns>.svc.cluster.local:8093/` (`a2a.agentUrl` overrides). | `cmd/a2a/main.go` |
| `DATABASE_URL` | unset | **yes** | OLTP Postgres DSN, the same database as `cmd/api`. Missing = boot error (`DATABASE_URL is required`); there is no in-memory mode. The embedded migrations run first. | `cmd/a2a/main.go` |
| `MIGRATIONS_DATABASE_URL` | value of `DATABASE_URL` | no | Direct DSN for the boot migrations only (same PgBouncer reason as `cmd/api`). | `cmd/a2a/main.go` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | no | OTLP/gRPC collector endpoint. | `cmd/a2a/main.go` |
| `OTEL_SERVICE_NAME` | the binary's own name | no | Overrides `service.name`; the chart sets it per component from `otel.serviceName`. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `SERVICE_VERSION` | `dev` | no | `service.version` resource attribute (service name `inbound-receiving-a2a`) and the Agent Card version. | `cmd/a2a/main.go` |
| `ENVIRONMENT` | `local` | no | `deployment.environment.name` resource attribute. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`/`warning`, `error`. | `cmd/a2a/main.go` |

## `cmd/inbound-projector`

The projector is the only writer of the **analytical** database (ADR 0006).
It never opens the OLTP database. Since gap fix D21 it sets up OpenTelemetry
like the other binaries ([ADR 0008](/docs/adr/0008-projector-telemetry-and-environment)):
service name `inbound-receiving-projector`, Go runtime metrics and the W3C
propagator; it opens no spans of its own and serves no `/metrics`.

| Variable | Default | Required? | Meaning | Source |
|---|---|---|---|---|
| `ANALYTICS_DATABASE_URL` | unset | **yes** | Analytical Postgres DSN, **direct** (not PgBouncer): the embedded analytics migrations (`analytics/migrations`) run over it at boot, then the writer pool (`MaxConns = 5`, `statement_timeout = 10s`) is opened. Missing = boot error. | `cmd/inbound-projector/main.go` |
| `KAFKA_BROKERS` | unset | **yes** | Comma-separated brokers; blanks are trimmed and empty entries dropped. Missing = boot error. | `cmd/inbound-projector/main.go` |
| `ANALYTICS_CONSUMER_GROUP` | `inbound-receiving-analytics` | no | Consumer group on `warehouse.inbound-receiving.analytics`. The chart always sets it. | `cmd/inbound-projector/main.go` |
| `HOUSEKEEPING_INTERVAL` | `1h` | no | Interval of the analytics sweeper ([ADR 0010](/docs/adr/0010-housekeeping-sweeper)). `0` disables it. | `cmd/inbound-projector/main.go`, `internal/adapters/outbound/analyticsstore/sweeper.go` |
| `PROCESSED_EVENTS_RETENTION` | `720h` | no | `analytics_processed_events` marks with an event time older than this are deleted, except the newest one (it is the projection's freshness). `0` keeps every mark. | `internal/adapters/outbound/analyticsstore/sweeper.go` |
| `ADMIN_ADDR` | `:8091` | no | Admin listener serving only `GET /healthz` (liveness) and `GET /readyz` (200 only while the analytical database answers a ping and a Kafka broker answers a metadata request; 503 `{"status":"not_ready","failing":[...]}` otherwise). | `cmd/inbound-projector/main.go` |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`/`warning`, `error`. | `cmd/inbound-projector/main.go` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | no | OTLP/gRPC collector endpoint. A missing collector never blocks boot. | `cmd/inbound-projector/main.go` |
| `OTEL_SERVICE_NAME` | the binary's own name | no | Overrides `service.name`; the chart sets it per component from `otel.serviceName`. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `SERVICE_VERSION` | `dev` | no | `service.version` resource attribute (service name `inbound-receiving-projector`). | `cmd/inbound-projector/main.go` |
| `ENVIRONMENT` | `local` | no | `deployment.environment.name` resource attribute. | `internal/adapters/outbound/telemetry/telemetry.go` |

## `cmd/inbound-reports`

The reports binary is read-only: it never opens the OLTP database or Kafka.

| Variable | Default | Required? | Meaning | Source |
|---|---|---|---|---|
| `ANALYTICS_DATABASE_URL` | unset | **yes** | Analytical Postgres DSN, ideally a read-only role. The pool also forces `default_transaction_read_only = on`, `MaxConns = 5` and `statement_timeout = 15s`. No migrations run here. Missing = boot error. The chart feeds it from the analytics Secret key `ANALYTICS_READER_DATABASE_URL` (falls back to the projector URL). | `cmd/inbound-reports/main.go`, `internal/adapters/outbound/analyticsstore/pool.go` |
| `HTTP_ADDR` | `:8092` | no | Listen address for `GET /healthz`, `GET /reports/receiving-performance` and `GET /reports/freshness`. | `cmd/inbound-reports/main.go` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | no | OTLP/gRPC collector endpoint. | `cmd/inbound-reports/main.go` |
| `OTEL_SERVICE_NAME` | the binary's own name | no | Overrides `service.name`; the chart sets it per component from `otel.serviceName`. | `internal/adapters/outbound/telemetry/telemetry.go` |
| `SERVICE_VERSION` | `dev` | no | `service.version` resource attribute (service name `inbound-receiving-reports`). | `cmd/inbound-reports/main.go` |
| `ENVIRONMENT` | `local` | no | `deployment.environment.name` resource attribute. The chart's reports Deployment sets it from `environment` (gap fix D21). | `internal/adapters/outbound/telemetry/telemetry.go` |
| `LOG_LEVEL` | `info` | no | `debug`, `info`, `warn`/`warning`, `error`. | `cmd/inbound-reports/main.go` |

## Boot retry

Every first Postgres dial is wrapped in `internal/bootretry.Retry`: the
migrations (`cmd/api`, `cmd/mcp`, `cmd/inbound-projector`) and the first pool
ping (all four binaries). It exists because the first outbound TCP dial of an
Istio-injected pod is reset shortly after start.

The budget is **5 attempts** with exponential backoff starting at 1 s. The
helper sleeps only *between* attempts, so the total wait is
1 + 2 + 4 + 8 = **15 s** before the last error is returned and the process
exits non-zero (the package comment in `internal/bootretry/bootretry.go` and
the chart's `values.yaml` say the same). None of this is configurable.

## Helm chart mapping

The chart `charts/inbound-receiving` renders these variables per Deployment:

| Deployment template | Variables set |
|---|---|
| `deployment.yaml` (`cmd/api`; the chart refuses to render without `database.url`/`database.existingSecret`, `kafka.brokers`, both consumer groups, and with any mode or publisher other than `kafka`) | `HTTP_ADDR`, `LOG_LEVEL`, `EVENT_PUBLISHER`, `OUTBOX_RELAY_INTERVAL`, `OUTBOX_MAX_ATTEMPTS`, the housekeeping knobs (through the ConfigMap only), `PRODUCT_MODE`, `PRODUCT_CONSUMER_GROUP`, `DOCK_DOOR_MODE`, `DOCK_DOOR_CONSUMER_GROUP`, `CARTON_MAX_GROSS_WEIGHT_G`, `CARTON_MAX_LONGEST_SIDE_MM`, `SHUTDOWN_DRAIN_DELAY`, `CORS_ALLOWED_ORIGINS`, `ENVIRONMENT`, `SERVICE_VERSION`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `DATABASE_URL`, `MIGRATIONS_DATABASE_URL`, `KAFKA_BROKERS` |
| `mcp-deployment.yaml` | `MCP_ADDR`, `LOG_LEVEL`, `DOCK_DOOR_MODE`, `ENVIRONMENT`, `SERVICE_VERSION`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `DATABASE_URL`, `MIGRATIONS_DATABASE_URL` |
| `a2a-deployment.yaml` | `A2A_ADDR`, `A2A_AGENT_URL`, `LOG_LEVEL`, `ENVIRONMENT`, `SERVICE_VERSION`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `DATABASE_URL`, `MIGRATIONS_DATABASE_URL` |
| `projector-deployment.yaml` | `ADMIN_ADDR`, `KAFKA_BROKERS`, `ANALYTICS_CONSUMER_GROUP`, `LOG_LEVEL`, `HOUSEKEEPING_INTERVAL`, `PROCESSED_EVENTS_RETENTION`, `ENVIRONMENT`, `SERVICE_VERSION`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `ANALYTICS_DATABASE_URL` |
| `reports-deployment.yaml` | `HTTP_ADDR`, `LOG_LEVEL`, `ENVIRONMENT`, `SERVICE_VERSION`, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `ANALYTICS_DATABASE_URL` |

The chart ConfigMap (`templates/configmap.yaml`, named `<release>`) holds the
non-secret `cmd/api` variables (`HTTP_ADDR`, `LOG_LEVEL`, `EVENT_PUBLISHER`,
the modes and groups, `OUTBOX_RELAY_INTERVAL`, `OUTBOX_MAX_ATTEMPTS`, the
housekeeping knobs `HOUSEKEEPING_INTERVAL`, `IDEMPOTENCY_KEY_TTL`,
`OUTBOX_RETENTION`, `PROCESSED_EVENTS_RETENTION`, `RECEIVING_ADVICE_SLA`,
`RECEIVING_SITE_GLNS`, `RECEIVER_GS1_COMPANY_PREFIX`,
`SHUTDOWN_DRAIN_DELAY`, `CORS_ALLOWED_ORIGINS`, `ENVIRONMENT`,
`OTEL_EXPORTER_OTLP_ENDPOINT`, `KAFKA_BROKERS`). The api Deployment mounts it
with `envFrom` (gap fix D14), so every `config.*` value really reaches the
process; its explicit `env` entries carry the same values and win for the same
key. Only the api Deployment mounts it: the MCP, A2A, projector and reports
Deployments read their own explicit env (the ConfigMap's `HTTP_ADDR` would
otherwise move the reports listener). `charts/inbound-receiving/tests/render_test.sh`
(CI job `chart-tests`) asserts the mount.

See the [runbook](./runbook.md) for deployment, probes and routine
procedures.
