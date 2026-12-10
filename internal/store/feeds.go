package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
)

// Feeds lists the feeds the viewer follows.
func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, CASE WHEN s.via = 0 THEN f.url ELSE '' END, COALESCE(NULLIF(s.title, ''), f.title) AS name, f.site_url, f.error,
		       (SELECT COUNT(*) FROM items i LEFT JOIN item_state st ON st.item_id = i.id AND st.user_id = s.user_id
		        WHERE i.feed_id = f.id AND NOT COALESCE(st.read, i.published < s.fresh_from))
		FROM subscriptions s JOIN feeds f ON f.id = s.feed_id
		WHERE s.user_id = ? ORDER BY name COLLATE NOCASE`, viewer.Reader(ctx))
	return collect(rows, err, func(r *sql.Rows, f *Feed) error {
		return r.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.Error, &f.Unread)
	})
}

// FollowedFeeds lists every feed that anyone follows, for refreshing.
func (s *Store) FollowedFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, url, title, site_url, etag, last_modified FROM feeds
		WHERE id IN (SELECT feed_id FROM subscriptions)`)
	return collect(rows, err, func(r *sql.Rows, f *Feed) error {
		return r.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.ETag, &f.LastModified)
	})
}

func (s *Store) Feed(ctx context.Context, id int64) (f Feed, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT id, url, title, site_url FROM feeds WHERE id = ?`, id).
		Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL)
	return f, err
}

// AddFeed follows a feed, and returns its id and whether that's new to the viewer.
func (s *Store) AddFeed(ctx context.Context, url, title, siteURL string) (id int64, added bool, err error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO feeds (url, title, site_url) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, url, title, siteURL); err != nil {
		return 0, false, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM feeds WHERE url = ?`, url).Scan(&id); err != nil {
		return 0, false, err
	}
	added, err = s.Follow(ctx, id, 0)
	return id, added, err
}

// Follow adds an existing feed to the viewer's, from another person's list if
// via isn't 0. It returns whether that's new.
func (s *Store) Follow(ctx context.Context, feedID, via int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO subscriptions (user_id, feed_id, via, fresh_from) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		viewer.ID(ctx), feedID, via, time.Now().Add(-FreshFor).Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) RenameFeed(ctx context.Context, id int64, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE subscriptions SET title = ? WHERE feed_id = ? AND user_id = ?`, title, id, viewer.ID(ctx))
	return err
}

// DeleteFeed stops following a feed. Once nobody follows it, its articles go
// too, unless people have talked about them.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM subscriptions WHERE feed_id = ? AND user_id = ?`, id, viewer.ID(ctx)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, deleteUnfollowed)
	return err
}

const deleteUnfollowed = `
	DELETE FROM feeds WHERE id NOT IN (SELECT feed_id FROM subscriptions)
	AND id NOT IN (SELECT i.feed_id FROM comments c JOIN items i ON i.id = c.item_id)`

// FeedFetched records a successful fetch. It never replaces a title you chose.
func (s *Store) FeedFetched(ctx context.Context, id int64, title, siteURL, etag, lastModified string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE feeds SET error = '', etag = ?, last_modified = ?, site_url = ?,
		       title = CASE WHEN title = '' THEN ? ELSE title END
		WHERE id = ?`, etag, lastModified, siteURL, title, id)
	return err
}

func (s *Store) FeedError(ctx context.Context, id int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET error = ? WHERE id = ?`, msg, id)
	return err
}

func (s *Store) FeedHealth(ctx context.Context) ([]FeedHealth, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.title, f.error, COUNT(i.id),
		       COALESCE(SUM(NOT COALESCE(st.read, i.published < s.fresh_from, 1)), 0), COALESCE(MAX(i.published), 0)
		FROM feeds f LEFT JOIN items i ON i.feed_id = f.id
		LEFT JOIN subscriptions s ON s.feed_id = f.id AND s.user_id = ?
		LEFT JOIN item_state st ON st.item_id = i.id AND st.user_id = ?
		WHERE f.id IN (SELECT feed_id FROM subscriptions) GROUP BY f.id`, viewer.Owner, viewer.Owner)
	return collect(rows, err, func(r *sql.Rows, f *FeedHealth) error {
		return r.Scan(&f.ID, &f.Title, &f.Error, &f.Articles, &f.Unread, &f.Newest)
	})
}

// PersonFeeds lists what someone follows, and whether the viewer does too.
func (s *Store) PersonFeeds(ctx context.Context, person int64) ([]PersonFeed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.title, EXISTS (SELECT 1 FROM subscriptions mine WHERE mine.feed_id = f.id AND mine.user_id = ?)
		FROM subscriptions s JOIN feeds f ON f.id = s.feed_id WHERE s.user_id = ? ORDER BY f.title COLLATE NOCASE`, viewer.ID(ctx), person)
	return collect(rows, err, func(r *sql.Rows, f *PersonFeed) error { return r.Scan(&f.ID, &f.Title, &f.Following) })
}
