package server

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/natejsimonsen/dayline/internal/ai"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/viewer"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var browserErrors = promauto.NewCounter(prometheus.CounterOpts{
	Name: "dayline_browser_errors_total", Help: "Errors in the interface, reported by browsers.",
})

// browserError logs a problem the interface ran into.
func browserError(r *http.Request) (any, error) {
	if err := slowDown(r, "browser-error", 20); err != nil {
		return nil, err
	}
	detail, _ := io.ReadAll(io.LimitReader(r.Body, 2000))
	browserErrors.Inc()
	slog.WarnContext(r.Context(), "browser error", "detail", string(detail))
	return nil, nil
}

func metricsHandler(db *store.Store) http.Handler {
	mine := prometheus.NewRegistry()
	mine.MustRegister(library{db})
	return promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, mine}, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

// library reports what's in the database, read fresh each time metrics are collected.
type library struct{ store *store.Store }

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
	ctx, cancel := context.WithTimeout(viewer.As(context.Background(), viewer.Owner), 5*time.Second)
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
	if ids, err := l.store.Unchecked(ctx, ai.ChatGPT); err == nil {
		gauge(descWaiting, float64(len(ids)))
	}
	if sizes, err := l.store.GroupSizes(ctx); err == nil {
		for _, g := range ai.Groups {
			gauge(descGroup, float64(sizes[g.ID]), g.Name)
		}
	}
	if n, err := l.store.Bytes(ctx); err == nil {
		gauge(descDBBytes, float64(n))
	}
}
