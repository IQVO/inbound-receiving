// Package http is the REST inbound adapter: every route of apis/openapi.yaml
// on a chi router, RFC 7807 problem documents for every error, the
// Idempotency-Key middleware on the resource-creating POSTs, and the
// liveness/readiness/metrics endpoints. It has no auth middleware (fleet
// decision 2026-09-11; internal/architecture's TestNoAuthMiddlewareReintroduced).
package http

import (
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/riandyrn/otelchi"
	otelchimetric "github.com/riandyrn/otelchi/metric"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/application/usecases"
)

// DefaultServiceName labels this service for telemetry.
const DefaultServiceName = "inbound-receiving"

// defaultCORSAllowedOrigins is the local-dev default for
// CORS_ALLOWED_ORIGINS (comma-separated).
const defaultCORSAllowedOrigins = "http://localhost:5173"

// Server holds the use cases the handlers call.
type Server struct {
	RegisterAsn      *usecases.RegisterAsn
	CancelAsn        *usecases.CancelAsn
	GetAsn           *usecases.GetAsn
	GetAsnCartons    *usecases.GetAsnCartons
	GetCartonLabel   *usecases.GetCartonLabel
	ListAsns         *usecases.ListAsns
	GetAppointment   *usecases.GetAppointment
	ListAppointments *usecases.ListAppointments
	OpenReceipt      *usecases.OpenReceipt
	ReceiveLine      *usecases.ReceiveLine
	ReceiveScan      *usecases.ReceiveScan
	AssignSscc       *usecases.AssignSscc
	CloseReceipt     *usecases.CloseReceipt
	GetReceipt       *usecases.GetReceipt
	ListReceipts     *usecases.ListReceipts
	ListDocks        *usecases.ListDocks
	// DeclareReceivingPolicy and GetReceivingPolicy back the declarative
	// admin surface of ADR 0026.
	DeclareReceivingPolicy *usecases.DeclareReceivingPolicy
	GetReceivingPolicy     *usecases.GetReceivingPolicy

	// Idempotency backs the Idempotency-Key middleware.
	Idempotency ports.IdempotencyStore
	// Readiness backs GET /readyz: the drain gate plus the Postgres and Kafka
	// checks (NewReadiness, ADR 0011). The shipped binary always builds it
	// with NewReadiness; nil (handler unit tests) means always ready.
	Readiness *Readiness
	// Metrics backs GET /metrics (a Prometheus handler built by cmd/);
	// nil leaves the route unregistered.
	Metrics http.Handler
}

// healthzPath is the kubelet's liveness probe path. The routers below exclude
// it from otelchi spans and the otelchimetric RED histogram: probes fire every
// few seconds per pod and would otherwise dominate traces and dashboards.
const healthzPath = "/healthz"

// NewRouter builds the chi router for every endpoint in
// .claude/rules/rest-api.md. otelchi runs first so every handler runs inside
// a span labelled with the route pattern (e.g. "/asns/{asnNumber}").
func NewRouter(s *Server) http.Handler {
	r := chi.NewRouter()
	// Probe endpoints (/healthz) fire every few seconds per pod; excluding them
	// from otelchi spans and the otelchimetric RED histogram keeps dashboards and
	// traces free of health-check noise.
	r.Use(otelchi.Middleware(DefaultServiceName, otelchi.WithChiRoutes(r),
		otelchi.WithFilter(func(r *http.Request) bool { return r.URL.Path != healthzPath })))
	requestDuration := otelchimetric.NewServerRequestDuration(otelchimetric.NewBaseConfig(DefaultServiceName))
	r.Use(func(next http.Handler) http.Handler {
		instrumented := requestDuration(next)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == healthzPath {
				next.ServeHTTP(w, req)
				return
			}
			instrumented.ServeHTTP(w, req)
		})
	})
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   corsAllowedOrigins(),
		AllowedMethods:   []string{http.MethodGet, http.MethodPost},
		AllowedHeaders:   []string{"Accept", "Content-Type", "Idempotency-Key", "If-Match"},
		ExposedHeaders:   []string{"ETag", "Location"},
		AllowCredentials: false,
	}))
	// A NUL (U+0000) in the path or a body is a uniform client error, never a
	// Postgres 22021 -> 500 (ADR 0011, defence in depth); it runs before the
	// route-scoped idempotency middleware so a rejected request never records
	// its key.
	r.Use(rejectNUL)

	r.Get("/healthz", handleHealthz)
	r.Get("/readyz", s.handleReadyz)
	if s.Metrics != nil {
		r.Method(http.MethodGet, "/metrics", s.Metrics)
	}

	// Every POST requires an Idempotency-Key (fleet REST API guideline).
	keyed := r.With(RequireIdempotencyKey(s.Idempotency))

	keyed.Post("/asns", s.handleRegisterAsn)
	r.Get("/asns", s.handleListAsns)
	r.Get("/asns/{asnNumber}", s.handleGetAsn)
	r.Get("/asns/{asnNumber}/cartons", s.handleGetAsnCartons)
	keyed.Post("/asns/{asnNumber}/cancellations", s.handleCancelAsn)

	// Appointments moved to dock-scheduling (ADR 0019): the three former write
	// routes answer 410 appointment-moved whatever the request (so they sit
	// outside the Idempotency-Key middleware: a client is told where to go, not
	// asked for a key first). The two reads stay, deprecated, over the local copy.
	r.Post("/appointments", appointmentWriteMoved(moveBook))
	r.Get("/appointments", s.handleListAppointments)
	r.Get("/appointments/{appointmentId}", s.handleGetAppointment)
	r.Post("/appointments/{appointmentId}/check-ins", appointmentWriteMoved(moveCheckIn))
	r.Post("/appointments/{appointmentId}/cancellations", appointmentWriteMoved(moveCancel))

	keyed.Post("/receipts", s.handleOpenReceipt)
	r.Get("/receipts", s.handleListReceipts)
	r.Get("/receipts/{receiptId}", s.handleGetReceipt)
	r.Get("/receipts/{receiptId}/cartons/{lpn}/label", s.handleGetCartonLabel)
	keyed.Post("/receipts/{receiptId}/lines", s.handleReceiveLine)
	keyed.Post("/receipts/{receiptId}/scans", s.handleReceiveScan)
	keyed.Post("/receipts/{receiptId}/closures", s.handleCloseReceipt)
	keyed.Post("/receipts/{receiptId}/sscc-assignments", s.handleAssignSscc)

	// The receiving tolerance policy's declarative admin surface (ADR 0026).
	keyed.Post("/receiving-policies", s.handleDeclareReceivingPolicy)
	r.Get("/receiving-policies/{supplierRef}", s.handleGetReceivingPolicy)

	r.Get("/docks", s.handleListDocks)
	return r
}

func corsAllowedOrigins() []string {
	raw := os.Getenv("CORS_ALLOWED_ORIGINS")
	if raw == "" {
		raw = defaultCORSAllowedOrigins
	}
	parts := strings.Split(raw, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, statusBody{Status: "ok"})
}
