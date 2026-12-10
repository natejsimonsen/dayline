// Package telemetry is how Dayline reports on itself:
//
//	metrics  GET /metrics, for Prometheus
//	logs     JSON on stdout, each line carrying its trace_id
//	traces   sent to OTEL_EXPORTER_OTLP_ENDPOINT, if that is set
//
// None of it records who visited, what they searched for, or full feed
// addresses, which can contain private keys.
package telemetry

import (
	"context"
	"log/slog"
	"os"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Version is set by the Dockerfile.
var Version = "dev"

func init() {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "dayline_build_info", Help: "The running version.", ConstLabels: prometheus.Labels{"version": Version},
	}, func() float64 { return 1 })
}

// ResultOf is a metric label for an outcome: "ok" or "error".
func ResultOf(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// ---- traces

var tracer = otel.Tracer("dayline")

// Step traces one piece of work. Call the returned function with its outcome.
func Step(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, func(error)) {
	ctx, span := tracer.Start(ctx, name, trace.WithAttributes(attrs...))
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}

// Untraced hides work from traces, for loops that would add thousands of steps.
func Untraced(ctx context.Context) context.Context {
	return trace.ContextWithSpanContext(ctx, trace.SpanContext{})
}

// Start sets up logs and traces, and returns a function that sends whatever is
// still waiting.
func Start(ctx context.Context) (func(context.Context) error, error) {
	slog.SetDefault(slog.New(tracedLogs{slog.NewJSONHandler(os.Stdout, nil)}).With("service", "dayline"))
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx) // reads the address itself
	if err != nil {
		return nil, err
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(resource.NewSchemaless(
		attribute.String("service.name", "dayline"), attribute.String("service.version", Version))))
	otel.SetTracerProvider(provider)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { slog.Warn("sending traces", "error", err) }))
	return provider.Shutdown, nil
}

// ---- logs

// tracedLogs adds the current trace to each line, so Grafana can jump between them.
type tracedLogs struct{ slog.Handler }

func (h tracedLogs) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h tracedLogs) WithAttrs(a []slog.Attr) slog.Handler { return tracedLogs{h.Handler.WithAttrs(a)} }
func (h tracedLogs) WithGroup(n string) slog.Handler      { return tracedLogs{h.Handler.WithGroup(n)} }
