package main

import (
	"bufio"
	"cmp"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// How Dayline reports on itself:
//
//	metrics  GET /metrics, for Prometheus
//	logs     JSON on stdout, each line carrying its trace_id
//	traces   sent to OTEL_EXPORTER_OTLP_ENDPOINT, if that is set
//
// None of it records who visited, what they searched for, or full feed
// addresses, which can contain private keys.

var version = "dev" // set by the Dockerfile

// ---- metrics

var (
	// Named and labeled the OpenTelemetry way, so dashboards and alerts made for
	// any service work for this one.
	httpSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_server_request_duration_seconds",
		Help:    "Time to answer a request. audience is owner, friend or public.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"service_name", "http_request_method", "http_route", "http_response_status_code", "audience"})

	fetchSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dayline_feed_fetch_duration_seconds",
		Help:    "Time to refresh one feed. result is ok, unchanged or error.",
		Buckets: []float64{.1, .25, .5, 1, 2, 5, 10, 25},
	}, []string{"result"})
	refreshSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "dayline_refresh_duration_seconds",
		Help:    "Time to refresh every feed.",
		Buckets: []float64{1, 2, 5, 10, 20, 40, 80, 160},
	})
	lastRefresh = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "dayline_last_refresh_timestamp_seconds",
		Help: "When feeds last finished refreshing, or when Dayline started.",
	})
	articlesAdded = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_articles_added_total", Help: "New articles found.",
	})
	articlesRead = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_articles_read_total", Help: "Articles opened or marked read one at a time.",
	})
	articlesLiked = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_articles_liked_total", Help: "Articles liked.",
	})
	fullTexts = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dayline_full_text_total", Help: "Attempts to load a whole article. result is ok or error.",
	}, []string{"result"})
	aiSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dayline_ai_duration_seconds",
		Help:    "Time for the AI model to answer, including waiting its turn. result is ok or error.",
		Buckets: []float64{1, 2.5, 5, 10, 20, 40, 80, 160, 240},
	}, []string{"question", "result"})
	aiTokens = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dayline_ai_tokens_total", Help: "Tokens the AI model read and wrote.",
	}, []string{"direction"})
	aiScores = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "dayline_ai_score", Help: "Scores given by the AI-writing check.",
		Buckets: []float64{10, 29, 50, labelAbove, 100},
	})
	lastNightly = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "dayline_last_nightly_timestamp_seconds",
		Help: "When the nightly AI-writing check last worked, or when Dayline started.",
	})
	browserErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_browser_errors_total", Help: "Errors in the interface, reported by browsers.",
	})
)

func init() {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "dayline_build_info", Help: "The running version.", ConstLabels: prometheus.Labels{"version": version},
	}, func() float64 { return 1 })
	lastRefresh.SetToCurrentTime()
	lastNightly.SetToCurrentTime()
	// Start at zero, so the first one counts as an increase.
	for _, r := range []string{"ok", "unchanged", "error"} {
		fetchSeconds.WithLabelValues(r)
	}
	for _, r := range []string{"ok", "error"} {
		fullTexts.WithLabelValues(r)
		aiSeconds.WithLabelValues("writer", r)
		aiSeconds.WithLabelValues("check", r)
		aiSeconds.WithLabelValues("group", r)
	}
}

func resultOf(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// library reports what's in the database, read fresh each time metrics are collected.
type library struct{ store *Store }

var (
	feedLabels   = []string{"feed", "feed_id"}
	descFeedUp   = prometheus.NewDesc("dayline_feed_up", "1 if the feed's last refresh worked.", feedLabels, nil)
	descUnread   = prometheus.NewDesc("dayline_feed_unread", "Unread articles.", feedLabels, nil)
	descArticles = prometheus.NewDesc("dayline_feed_articles", "Articles stored.", feedLabels, nil)
	descNewest   = prometheus.NewDesc("dayline_feed_newest_timestamp_seconds", "When the feed's newest article was published.", feedLabels, nil)
	descLikes    = prometheus.NewDesc("dayline_favorites", "Liked articles.", nil, nil)
	descLabeled  = prometheus.NewDesc("dayline_ai_labeled", "Articles with an AI label.", nil, nil)
	descWaiting  = prometheus.NewDesc("dayline_ai_unchecked", "Articles not yet checked for AI writing.", nil, nil)
	descGroup    = prometheus.NewDesc("dayline_group_articles", "Articles in each group.", []string{"group"}, nil)
	descDBBytes  = prometheus.NewDesc("dayline_database_bytes", "Size of the database.", nil, nil)
)

func (l library) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descFeedUp, descUnread, descArticles, descNewest, descLikes, descLabeled, descWaiting, descGroup, descDBBytes} {
		ch <- d
	}
}

func (l library) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(as(context.Background(), ownerID), 5*time.Second)
	defer cancel()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	feeds, err := l.store.FeedHealth(ctx)
	if err != nil {
		slog.Error("metrics", "error", err)
		return
	}
	for _, f := range feeds {
		labels := []string{cmp.Or(f.Title, "feed "+strconv.FormatInt(f.ID, 10)), strconv.FormatInt(f.ID, 10)}
		up := 1.0
		if f.Error != "" {
			up = 0
		}
		gauge(descFeedUp, up, labels...)
		gauge(descUnread, float64(f.Unread), labels...)
		gauge(descArticles, float64(f.Articles), labels...)
		if f.Newest > 0 {
			gauge(descNewest, float64(f.Newest), labels...)
		}
	}
	if st, err := l.store.Stats(ctx); err == nil {
		gauge(descLikes, float64(st.Favorites))
	}
	if n, err := l.store.Labeled(ctx); err == nil {
		gauge(descLabeled, float64(n))
	}
	if ids, err := l.store.Unchecked(ctx, chatGPT); err == nil {
		gauge(descWaiting, float64(len(ids)))
	}
	if sizes, err := l.store.GroupSizes(ctx); err == nil {
		for _, g := range groups {
			gauge(descGroup, float64(sizes[g.ID]), g.Name)
		}
	}
	if n, err := l.store.Bytes(ctx); err == nil {
		gauge(descDBBytes, float64(n))
	}
}

func metricsHandler(store *Store) http.Handler {
	mine := prometheus.NewRegistry()
	mine.MustRegister(library{store})
	return promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, mine}, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

// observe records a metric, a trace and a log line for each request.
func observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		audience := "public"
		switch who := viewer(r.Context()); {
		case who == ownerID:
			audience = "owner"
		case who > ownerID:
			audience = "friend"
		}
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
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
		if !isAPI {
			return
		}
		if route == "/api/threads" && rec.status == http.StatusOK { // asked every few seconds; not worth a line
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

// browserError logs a problem the interface ran into.
func browserError(r *http.Request) (any, error) {
	detail, _ := io.ReadAll(bufio.NewReader(io.LimitReader(r.Body, 2000)))
	browserErrors.Inc()
	slog.WarnContext(r.Context(), "browser error", "detail", string(detail))
	return nil, nil
}

// ---- traces

var tracer = otel.Tracer("dayline")

// step traces one piece of work. Call the returned function with its outcome.
func step(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, func(error)) {
	ctx, span := tracer.Start(ctx, name, trace.WithAttributes(attrs...))
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}

// untraced hides work from traces, for loops that would add thousands of steps.
func untraced(ctx context.Context) context.Context {
	return trace.ContextWithSpanContext(ctx, trace.SpanContext{})
}

// startTelemetry sets up logs and traces, and returns a function that sends
// whatever is still waiting.
func startTelemetry(ctx context.Context) (func(context.Context) error, error) {
	slog.SetDefault(slog.New(tracedLogs{slog.NewJSONHandler(os.Stdout, nil)}).With("service", "dayline"))
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx) // reads the address itself
	if err != nil {
		return nil, err
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(resource.NewSchemaless(
		attribute.String("service.name", "dayline"), attribute.String("service.version", version))))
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
