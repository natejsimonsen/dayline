package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
)

func (s *Store) Writer(ctx context.Context, feedID int64) (w Writer, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT bio, source FROM writers WHERE feed_id = ?`, feedID).Scan(&w.Bio, &w.Source)
	return w, err
}

func (s *Store) SetWriter(ctx context.Context, feedID int64, w Writer) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO writers (feed_id, bio, source) VALUES (?, ?, ?)`, feedID, w.Bio, w.Source)
	return err
}

func (s *Store) AICheck(ctx context.Context, itemID int64) (c AICheck, err error) {
	var reasons string
	err = s.db.QueryRowContext(ctx, `SELECT score, reasons, words FROM ai_checks WHERE item_id = ?`, itemID).Scan(&c.Score, &reasons, &c.Words)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(reasons), &c.Reasons)
}

func (s *Store) SetAICheck(ctx context.Context, itemID int64, c AICheck) error {
	reasons, err := json.Marshal(c.Reasons)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO ai_checks (item_id, score, reasons, words) VALUES (?, ?, ?, ?)`, itemID, c.Score, string(reasons), c.Words)
	return err
}

// Unchecked lists the owner's articles published since a date that haven't been checked for
// AI writing, newest first.
func (s *Store) Unchecked(ctx context.Context, since time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE published >= ? AND id NOT IN (SELECT item_id FROM ai_checks)
			AND feed_id IN (SELECT feed_id FROM subscriptions WHERE user_id = ?)
		ORDER BY published DESC`, since.Unix(), viewer.Owner)
	return collect(rows, err, scanID)
}

// Labeled counts articles with an AI label.
func (s *Store) Labeled(ctx context.Context) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_checks WHERE score > ?`, LabelAbove).Scan(&n)
	return n, err
}

// Ungrouped lists the owner's articles that aren't in one of the known groups, newest first.
func (s *Store) Ungrouped(ctx context.Context, known []string) ([]int64, error) {
	list, err := json.Marshal(known)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE id NOT IN
			(SELECT item_id FROM item_groups WHERE grp IN (SELECT value FROM json_each(?)))
			AND feed_id IN (SELECT feed_id FROM subscriptions WHERE user_id = ?)
		ORDER BY published DESC`, string(list), viewer.Owner)
	return collect(rows, err, scanID)
}

func (s *Store) SetGroup(ctx context.Context, itemID int64, group string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO item_groups (item_id, grp) VALUES (?, ?)`, itemID, group)
	return err
}

// GroupSizes counts the viewer's articles in each group.
func (s *Store) GroupSizes(ctx context.Context) (map[string]int, error) {
	type size struct {
		group string
		n     int
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT g.grp, COUNT(*) FROM item_groups g JOIN items i ON i.id = g.item_id
		JOIN subscriptions s ON s.feed_id = i.feed_id AND s.user_id = ? GROUP BY g.grp`, viewer.Reader(ctx))
	list, err := collect(rows, err, func(r *sql.Rows, s *size) error { return r.Scan(&s.group, &s.n) })
	sizes := map[string]int{}
	for _, s := range list {
		sizes[s.group] = s.n
	}
	return sizes, err
}
