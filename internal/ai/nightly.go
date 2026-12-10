package ai

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// Nightly checks every article it hasn't seen yet for AI writing. It runs while
// you sleep because each article keeps the model busy for about 20 seconds.
type Nightly struct {
	store   *store.Store
	feeds   *feeds.Feeds
	ai      *AI
	running sync.Mutex // Check
	sorting sync.Mutex // SortIntoGroups
}

func NewNightly(db *store.Store, f *feeds.Feeds, a *AI) *Nightly {
	return &Nightly{store: db, feeds: f, ai: a}
}

// Run starts a check at the same time every day, such as "02:00", and stops it
// after lasting. Whatever is left waits for the next night.
func (n *Nightly) Run(ctx context.Context, at string, lasting time.Duration) error {
	clock, err := time.Parse("15:04", at)
	if err != nil {
		return errors.New("NIGHTLY_AT must be a time such as 02:00")
	}
	go func() {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, time.Local)
			if !next.After(now) {
				next = next.AddDate(0, 0, 1)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(next)):
			}
			night, cancel := context.WithTimeout(ctx, lasting)
			n.SortIntoGroups(night, 0)
			n.Check(night, 0)
			cancel()
		}
	}()
	return nil
}

// Check goes through unchecked articles, newest first, until it runs out, ctx
// ends, or it has done limit of them (0 for no limit).
func (n *Nightly) Check(ctx context.Context, limit int) {
	if !n.running.TryLock() {
		return
	}
	defer n.running.Unlock()
	start, checked, labeled, failures := time.Now(), 0, 0, 0
	slog.Info("nightly check started")
	items, err := n.store.Unchecked(ctx, ChatGPT)
	for _, id := range items {
		if ctx.Err() != nil || (limit > 0 && checked >= limit) {
			break
		}
		var score int
		score, err = n.checkOne(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				err = nil // out of time, which is not a failure
				break
			}
			slog.Warn("nightly check failed", "item", id, "error", err)
			if failures++; failures >= 3 { // in a row: the model is probably unreachable
				break
			}
			continue
		}
		failures = 0
		checked++
		if score > store.LabelAbove {
			labeled++
		}
	}
	// One bad article is fine. Not reaching the model at all isn't.
	if err == nil || checked > 0 {
		lastNightly.SetToCurrentTime()
	}
	slog.Info("nightly check finished", "checked", checked, "labeled", labeled, "left", len(items)-checked, "minutes", int(time.Since(start).Minutes()))
}

func (n *Nightly) checkOne(ctx context.Context, id int64) (score int, err error) {
	ctx, done := telemetry.Step(ctx, "nightly check", attribute.Int64("item.id", id))
	defer func() { done(err) }()
	it, err := n.store.Item(ctx, id)
	if err != nil {
		return 0, err
	}
	// Feeds that send only a teaser need their page fetched before there's enough to judge.
	if it.Full == "" && it.URL != "" && len(strings.Fields(feeds.Plain(it.Content))) < minWords {
		if full, err := n.feeds.FullText(ctx, it); err == nil {
			it.Full = full
		}
	}
	c, err := n.ai.Check(ctx, it)
	if err != nil {
		return 0, err
	}
	if c.Score < 0 { // remember there was too little to go on, so it isn't tried every night
		err = n.store.SetAICheck(ctx, id, c)
	}
	return c.Score, err
}
