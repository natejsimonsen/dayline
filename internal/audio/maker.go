package audio

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/attribute"
)

const (
	minWords   = 40    // fewer isn't worth listening to
	maxWords   = 20000 // about two hours
	queueRoom  = 30    // articles people can ask for at once
	retryAfter = 30 * time.Minute
)

var (
	made = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dayline_audio_made_total", Help: "Articles read aloud. result is ok, skipped or error.",
	}, []string{"result"})
	spoken = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_audio_spoken_seconds_total", Help: "Length of the recordings made.",
	})
	renderSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "dayline_audio_render_duration_seconds", Help: "Time to read one article aloud.",
		Buckets: []float64{10, 30, 60, 120, 300, 600, 1200, 2400},
	})
)

// Maker reads today's articles aloud as they arrive, one at a time, and any
// older one somebody asks for. Recordings are files in dir, deleted once
// nobody has touched the article for keep.
type Maker struct {
	store *store.Store
	feeds *feeds.Feeds
	tts   *TTS
	dir   string
	keep  time.Duration
	wake  chan struct{}
}

// NewMaker returns nil if tts is nil.
func NewMaker(db *store.Store, f *feeds.Feeds, tts *TTS, dir string, keep time.Duration) (*Maker, error) {
	if tts == nil {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &Maker{db, f, tts, dir, keep, make(chan struct{}, 1)}, nil
}

// On reports whether reading aloud is set up.
func (m *Maker) On() bool { return m != nil }

// Path is where an article's recording is kept.
func (m *Maker) Path(itemID int64) string {
	return filepath.Join(m.dir, strconv.FormatInt(itemID, 10)+".mp3")
}

// Wake tells the maker there may be new articles.
func (m *Maker) Wake() {
	if m == nil {
		return
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Want asks for an article to be read aloud soon. It returns false when too
// many are already waiting.
func (m *Maker) Want(ctx context.Context, itemID int64) (bool, error) {
	ok, err := m.store.WantAudio(ctx, itemID, queueRoom)
	if ok && err == nil {
		m.Wake()
	}
	return ok, err
}

// Run works through the line until ctx ends.
func (m *Maker) Run(ctx context.Context) {
	if err := m.store.ResumeAudio(ctx); err != nil {
		slog.Error("audio", "error", err)
	}
	tidied := time.Time{}
	for ctx.Err() == nil {
		if time.Since(tidied) > 6*time.Hour {
			m.tidy(ctx)
			tidied = time.Now()
		}
		now := time.Now()
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		id, err := m.store.NextAudio(ctx, today, retryAfter)
		wait := time.Duration(0)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			wait = 15 * time.Minute
		case err != nil:
			slog.Error("audio", "error", err)
			wait = 5 * time.Minute
		default:
			if err := m.make(ctx, id); isEngine(err) {
				wait = 5 * time.Minute // give the voice model a moment
			}
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
			case <-m.wake:
			case <-time.After(wait):
			}
		}
	}
}

func (m *Maker) make(ctx context.Context, id int64) (err error) {
	ctx, done := telemetry.Step(ctx, "read aloud", attribute.Int64("item.id", id))
	start := time.Now()
	defer func() { done(err) }()

	it, err := m.store.AnyItem(ctx, id)
	if err != nil {
		return err // deleted meanwhile
	}
	skip := func(why string) error {
		made.WithLabelValues("skipped").Inc()
		return m.store.AudioFailed(ctx, id, why, false)
	}
	if it.AudioURL != "" || strings.Contains(it.URL, "youtube.com/") {
		return skip("it has its own sound")
	}
	// Feeds that send only a teaser need their page fetched first.
	if it.Full == "" && it.URL != "" && feeds.IsTeaser(it) {
		if full, err := m.feeds.FullText(ctx, it); err == nil {
			it.Full = full
		}
	}
	segments := Segments(it.Title, it.Author, it.FeedTitle, feeds.Body(it))
	switch words := Words(segments); {
	case words < minWords:
		return skip("too short")
	case words > maxWords:
		return skip("too long")
	}

	var j Joiner
	for i := range segments {
		sound, err := m.tts.Speak(ctx, segments[i].Text)
		if err == nil {
			segments[i].Start, err = j.Add(sound)
		}
		if err != nil {
			made.WithLabelValues("error").Inc()
			slog.WarnContext(ctx, "reading aloud failed", "item", id, "error", err)
			if isEngine(err) || ctx.Err() != nil {
				// Not the article's fault: it goes back to the front of the line.
				return errors.Join(err, m.store.AudioLater(context.WithoutCancel(ctx), id))
			}
			return errors.Join(err, m.store.AudioFailed(ctx, id, err.Error(), true))
		}
	}
	if err := writeFile(m.Path(id), j.Bytes()); err != nil {
		return err
	}
	seconds := j.Seconds()
	made.WithLabelValues("ok").Inc()
	spoken.Add(seconds)
	renderSeconds.Observe(time.Since(start).Seconds())
	slog.InfoContext(ctx, "read aloud", "item", id, "minutes", int(seconds/60), "took_s", int(time.Since(start).Seconds()))
	return m.store.AudioMade(ctx, store.Audio{ItemID: id, Voice: m.tts.voice, Seconds: seconds, Segments: segments})
}

// writeFile writes a whole file or nothing, so a crash leaves no half recording.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".making-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// tidy deletes recordings nobody has used for a while, and files whose
// articles are gone.
func (m *Maker) tidy(ctx context.Context) {
	old, err := m.store.OldAudio(ctx, time.Now().Add(-m.keep))
	if err != nil {
		slog.Error("tidying audio", "error", err)
		return
	}
	for _, id := range old {
		if err := os.Remove(m.Path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("tidying audio", "error", err)
			continue
		}
		m.store.ForgetAudio(ctx, id)
	}
	files, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, f := range files {
		name := f.Name()
		if strings.HasPrefix(name, ".making-") {
			if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				os.Remove(filepath.Join(m.dir, name))
			}
			continue
		}
		id, err := strconv.ParseInt(strings.TrimSuffix(name, ".mp3"), 10, 64)
		if err != nil {
			continue
		}
		if known, err := m.store.HasAudio(ctx, id); err == nil && !known {
			os.Remove(filepath.Join(m.dir, name))
		}
	}
}
