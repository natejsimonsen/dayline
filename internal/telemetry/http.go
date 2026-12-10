package telemetry

import (
	"cmp"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Named and labeled the OpenTelemetry way, so dashboards and alerts made for
// any service work for this one.
var httpSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_server_request_duration_seconds",
	Help:    "Time to answer a request. audience is owner, friend or public.",
	Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
}, []string{"service_name", "http_request_method", "http_route", "http_response_status_code", "audience"})

// quiet routes are asked every minute or so; they aren't worth a log line when they work.
var quiet = map[string]bool{"/api/inbox": true}

// Observe records a metric, a trace and a log line for each request.
func Observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		audience := "public"
		switch who := viewer.ID(r.Context()); {
		case who == viewer.Owner:
			audience = "owner"
		case who > viewer.Owner:
			audience = "friend"
		}
		ctx := r.Context()
		isAPI := strings.HasPrefix(r.URL.Path, "/api/")
		span := trace.SpanFromContext(ctx)
		if isAPI {
			ctx, span = tracer.Start(ctx, "request", trace.WithSpanKind(trace.SpanKindServer))
			defer span.End()
		}
		r = r.WithContext(ctx)
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		took := time.Since(start)

		method := r.Method
		switch method {
		case "GET", "HEAD", "POST", "PATCH", "PUT", "DELETE", "OPTIONS":
		default:
			method = "OTHER" // strangers can send anything; keep the label list short
		}
		// The matched pattern, such as "GET /api/items/{id}", which the router filled in.
		route := cmp.Or(strings.TrimPrefix(r.Pattern, method+" "), "unmatched")
		o := httpSeconds.WithLabelValues("dayline", method, route, strconv.Itoa(rec.status), audience)
		if span.SpanContext().IsSampled() { // lets a chart link to the trace behind a point
			o.(prometheus.ExemplarObserver).ObserveWithExemplar(took.Seconds(), prometheus.Labels{"trace_id": span.SpanContext().TraceID().String()})
		} else {
			o.Observe(took.Seconds())
		}
		if !isAPI || (quiet[route] && rec.status == http.StatusOK) {
			return
		}
		span.SetName(method + " " + route)
		span.SetAttributes(attribute.String("http.request.method", method), attribute.String("http.route", route),
			attribute.Int("http.response.status_code", rec.status), attribute.String("audience", audience))
		level := slog.LevelInfo
		if rec.status >= 500 {
			span.SetStatus(codes.Error, "")
			level = slog.LevelError
		}
		slog.Log(ctx, level, "request", "method", method, "route", route, "status", rec.status, "ms", took.Milliseconds(), "audience", audience)
	})
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
