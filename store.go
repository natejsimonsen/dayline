package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"time"

	"github.com/XSAM/otelsql"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS feeds (
	id            INTEGER PRIMARY KEY,
	url           TEXT NOT NULL UNIQUE,
	title         TEXT NOT NULL DEFAULT '',
	site_url      TEXT NOT NULL DEFAULT '',
	etag          TEXT NOT NULL DEFAULT '',
	last_modified TEXT NOT NULL DEFAULT '',
	error         TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS items (
	id           INTEGER PRIMARY KEY,
	feed_id      INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	guid         TEXT NOT NULL,
	url          TEXT NOT NULL DEFAULT '',
	title        TEXT NOT NULL DEFAULT '',
	author       TEXT NOT NULL DEFAULT '',
	content      TEXT NOT NULL DEFAULT '', -- sanitized HTML from the feed
	full_content TEXT NOT NULL DEFAULT '', -- sanitized HTML from the web page, once requested
	audio_url    TEXT NOT NULL DEFAULT '',
	published    INTEGER NOT NULL,         -- unix seconds
	read         INTEGER NOT NULL DEFAULT 0,
	saved        INTEGER NOT NULL DEFAULT 0,
	UNIQUE (feed_id, guid)
);
CREATE TABLE IF NOT EXISTS writers (
	feed_id INTEGER PRIMARY KEY REFERENCES feeds(id) ON DELETE CASCADE,
	bio     TEXT NOT NULL,
	source  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS ai_checks (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	score   INTEGER NOT NULL,
	reasons TEXT NOT NULL, -- JSON list
	words   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS progress ( -- how far into an article you've read
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	block   REAL NOT NULL,
	percent INTEGER NOT NULL,
	at      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS item_groups (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	grp     TEXT NOT NULL -- an id from groups.go
);
-- Earlier versions stored date-only posts at midnight UTC; see convert in feeds.go.
UPDATE items SET published = published + 43200 WHERE published % 86400 = 0;
CREATE INDEX IF NOT EXISTS items_by_date ON items (published DESC, id DESC);
CREATE INDEX IF NOT EXISTS items_unread  ON items (feed_id) WHERE read = 0;
`

type Feed struct {
	ID           int64  `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	SiteURL      string `json:"siteUrl"`
	Error        string `json:"error"`
	Unread       int    `json:"unread"`
	ETag         string `json:"-"`
	LastModified string `json:"-"`
}

type Item struct {
	ID        int64     `json:"id"`
	FeedID    int64     `json:"feedId"`
	FeedTitle string    `json:"feedTitle"`
	GUID      string    `json:"-"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Author    string    `json:"author,omitempty"`
	Content   string    `json:"content,omitempty"`
	Full      string    `json:"full,omitempty"`
	AudioURL  string    `json:"audioUrl,omitempty"`
	Published int64     `json:"published"`
	Read      bool      `json:"read"`
	Saved     bool      `json:"saved"`
	Progress  *Progress `json:"progress,omitempty"`
	LooksAI   bool      `json:"looksAI,omitempty"` // scored above labelAbove
	Group     string    `json:"group,omitempty"`   // an id from groups.go
}

// Progress is your place in an article.
type Progress struct {
	// The paragraph at the top of the screen, counting from 0, plus how far
	// through it. Unlike a scroll position, it's the same on every screen size.
	Block   float64 `json:"block"`
	Percent int     `json:"percent"`
	At      int64   `json:"at"` // when, in unix milliseconds
}

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	// Adds each query to the trace of the request that made it.
	db, err := otelsql.Open("sqlite", dsn, otelsql.WithAttributes(attribute.String("db.system.name", "sqlite")),
		otelsql.WithSpanNameFormatter(func(_ context.Context, method otelsql.Method, query string) string {
			if words := strings.Fields(query); len(words) > 0 {
				return "db " + strings.ToLower(words[0])
			}
			return "db " + string(method)
		}),
		otelsql.WithSpanOptions(otelsql.SpanOptions{
			OmitConnResetSession: true, OmitRows: true, OmitConnectorConnect: true, DisableErrSkip: true,
			SpanFilter: func(ctx context.Context, _ otelsql.Method, _ string, _ []driver.NamedValue) bool {
				return trace.SpanFromContext(ctx).IsRecording()
			},
		}))
	if err != nil {
		return nil, err
	}
	// One connection keeps SQLite simple: no lock contention. The cost is that
	// rows must be fully read before the next query starts.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---- feeds

func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.url, f.title, f.site_url, f.error, f.etag, f.last_modified,
		       (SELECT COUNT(*) FROM items WHERE feed_id = f.id AND read = 0)
		FROM feeds f ORDER BY f.title COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	feeds := []Feed{}
	for rows.Next() {
		var f Feed
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.Error, &f.ETag, &f.LastModified, &f.Unread); err != nil {
			return nil, err
		}
		feeds = append(feeds, f)
	}
	return feeds, rows.Err()
}

func (s *Store) Feed(ctx context.Context, id int64) (f Feed, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT id, url, title, site_url FROM feeds WHERE id = ?`, id).
		Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL)
	return f, err
}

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

// Unchecked lists articles published since a date that haven't been checked for
// AI writing, newest first.
func (s *Store) Unchecked(ctx context.Context, since time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE published >= ? AND id NOT IN (SELECT item_id FROM ai_checks)
		ORDER BY published DESC`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Ungrouped lists articles that aren't in one of today's groups, newest first.
func (s *Store) Ungrouped(ctx context.Context) ([]int64, error) {
	known, err := json.Marshal(groupIDs())
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE id NOT IN
			(SELECT item_id FROM item_groups WHERE grp IN (SELECT value FROM json_each(?)))
		ORDER BY published DESC`, string(known))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) SetGroup(ctx context.Context, itemID int64, group string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO item_groups (item_id, grp) VALUES (?, ?)`, itemID, group)
	return err
}

// GroupSizes counts the articles in each group.
func (s *Store) GroupSizes(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT grp, COUNT(*) FROM item_groups GROUP BY grp`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sizes := map[string]int{}
	for rows.Next() {
		var group string
		var n int
		if err := rows.Scan(&group, &n); err != nil {
			return nil, err
		}
		sizes[group] = n
	}
	return sizes, rows.Err()
}

// Labeled counts articles with an AI label.
func (s *Store) Labeled(ctx context.Context) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_checks WHERE score > ?`, labelAbove).Scan(&n)
	return n, err
}

// AddFeed returns the feed's id and whether it is new.
func (s *Store) AddFeed(ctx context.Context, url, title, siteURL string) (id int64, added bool, err error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO feeds (url, title, site_url) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, url, title, siteURL)
	if err != nil {
		return 0, false, err
	}
	n, _ := res.RowsAffected()
	err = s.db.QueryRowContext(ctx, `SELECT id FROM feeds WHERE url = ?`, url).Scan(&id)
	return id, n > 0, err
}

func (s *Store) RenameFeed(ctx context.Context, id int64, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE feeds SET title = ? WHERE id = ?`, title, id)
	return err
}

func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id)
	return err
}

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

// ---- items

// SaveItems stores a feed's items and returns how many are new. Known items get
// their text updated but keep their date, read and saved state. New items
// published before readBefore arrive already read.
func (s *Store) SaveItems(ctx context.Context, feedID int64, items []Item, readBefore time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added, quiet := 0, untraced(ctx)
	for _, it := range items {
		res, err := tx.ExecContext(quiet, `
			INSERT INTO items (feed_id, guid, url, title, author, content, audio_url, published, read)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			feedID, it.GUID, it.URL, it.Title, it.Author, it.Content, it.AudioURL, it.Published, it.Published < readBefore.Unix())
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
			continue
		}
		if _, err := tx.ExecContext(quiet, `
			UPDATE items SET url = ?, title = ?, author = ?, content = ?, audio_url = ?
			WHERE feed_id = ? AND guid = ?`,
			it.URL, it.Title, it.Author, it.Content, it.AudioURL, feedID, it.GUID); err != nil {
			return 0, err
		}
	}
	return added, tx.Commit()
}

type ItemQuery struct {
	View   string // "unread", "saved", "reading" (started but not finished), or anything else for all
	FeedID int64  // 0 for every feed
	Group  string // "" for every group
	Search string
	Since  int64 // unix seconds; 0 for no limit
	// Cursor: the last item of the previous page. Zero values start at the top.
	BeforeTime, BeforeID int64
	Limit                int
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (s *Store) Items(ctx context.Context, q ItemQuery) ([]Item, error) {
	where, args := []string{"1"}, []any{labelAbove}
	order := "i.published DESC, i.id DESC"
	switch q.View {
	case "reading":
		where = append(where, "p.percent BETWEEN 2 AND 97")
		order = "p.at DESC"
	case "unread":
		where = append(where, "i.read = 0")
	case "saved":
		where = append(where, "i.saved = 1")
	}
	if q.FeedID != 0 {
		where, args = append(where, "i.feed_id = ?"), append(args, q.FeedID)
	}
	if q.Group != "" {
		where, args = append(where, "g.grp = ?"), append(args, q.Group)
	}
	if q.Since != 0 {
		where, args = append(where, "i.published >= ?"), append(args, q.Since)
	}
	if q.Search != "" {
		like := "%" + likeEscaper.Replace(q.Search) + "%"
		where = append(where, `(i.title LIKE ? ESCAPE '\' OR i.content LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	if q.BeforeID != 0 {
		where = append(where, "(i.published, i.id) < (?, ?)")
		args = append(args, q.BeforeTime, q.BeforeID)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, i.feed_id, f.title, i.url, i.title, i.published, i.read, i.saved, COALESCE(c.score, 0) > ?,
		       COALESCE(p.block, 0), COALESCE(p.percent, 0), COALESCE(p.at, 0), COALESCE(g.grp, '')
		FROM items i JOIN feeds f ON f.id = i.feed_id LEFT JOIN ai_checks c ON c.item_id = i.id
		LEFT JOIN progress p ON p.item_id = i.id LEFT JOIN item_groups g ON g.item_id = i.id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+order+` LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		var p Progress
		if err := rows.Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Published, &it.Read, &it.Saved, &it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group); err != nil {
			return nil, err
		}
		if p.At > 0 {
			it.Progress = &p
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (s *Store) Item(ctx context.Context, id int64) (it Item, err error) {
	var p Progress
	err = s.db.QueryRowContext(ctx, `
		SELECT i.id, i.feed_id, f.title, i.url, i.title, i.author, i.content, i.full_content,
		       i.audio_url, i.published, i.read, i.saved, COALESCE(c.score, 0) > ?,
		       COALESCE(p.block, 0), COALESCE(p.percent, 0), COALESCE(p.at, 0), COALESCE(g.grp, '')
		FROM items i JOIN feeds f ON f.id = i.feed_id LEFT JOIN ai_checks c ON c.item_id = i.id
		LEFT JOIN progress p ON p.item_id = i.id LEFT JOIN item_groups g ON g.item_id = i.id
		WHERE i.id = ?`, labelAbove, id).
		Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Author, &it.Content, &it.Full,
			&it.AudioURL, &it.Published, &it.Read, &it.Saved, &it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group)
	if p.At > 0 {
		it.Progress = &p
	}
	return it, err
}

func (s *Store) SetFull(ctx context.Context, id int64, html string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE items SET full_content = ? WHERE id = ?`, html, id)
	return err
}

// FeedHealth is a feed with what metrics need to know about it.
type FeedHealth struct {
	ID               int64
	Title, Error     string
	Articles, Unread int
	Newest           int64 // unix seconds
}

func (s *Store) FeedHealth(ctx context.Context) ([]FeedHealth, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.title, f.error, COUNT(i.id), COALESCE(SUM(i.read = 0), 0), COALESCE(MAX(i.published), 0)
		FROM feeds f LEFT JOIN items i ON i.feed_id = f.id GROUP BY f.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FeedHealth
	for rows.Next() {
		var f FeedHealth
		if err := rows.Scan(&f.ID, &f.Title, &f.Error, &f.Articles, &f.Unread, &f.Newest); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Bytes is the size of the database.
func (s *Store) Bytes(ctx context.Context) (n int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&n)
	return n, err
}

type Stats struct {
	Feeds     int `json:"feeds"`
	Unread    int `json:"unread"`
	Favorites int `json:"favorites"`
}

func (s *Store) Stats(ctx context.Context) (st Stats, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM feeds),
		(SELECT COUNT(*) FROM items WHERE read = 0),
		(SELECT COUNT(*) FROM items WHERE saved = 1)`).Scan(&st.Feeds, &st.Unread, &st.Favorites)
	return st, err
}

// SetState changes read and/or saved on items. A nil field is left alone.
func (s *Store) SetState(ctx context.Context, ids []int64, read, saved *bool) error {
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE items SET read = COALESCE(?, read), saved = COALESCE(?, saved)
		WHERE id IN (SELECT value FROM json_each(?))`, read, saved, string(list))
	return err
}

// SetProgress saves your place in an article, unless a later one is already
// saved, as when an offline phone catches up.
func (s *Store) SetProgress(ctx context.Context, id int64, p Progress) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO progress (item_id, block, percent, at)
		SELECT id, ?, ?, ? FROM items WHERE id = ?
		ON CONFLICT (item_id) DO UPDATE SET block = excluded.block, percent = excluded.percent, at = excluded.at
		WHERE excluded.at > progress.at`, max(0, p.Block), max(0, min(100, p.Percent)), min(p.At, time.Now().Add(time.Minute).UnixMilli()), id)
	return err
}

// MarkAllRead marks matching unread items up to a given id as read, and returns
// their ids so the action can be undone. The id limit protects articles that
// arrived after the list on screen was loaded.
func (s *Store) MarkAllRead(ctx context.Context, feedID, upToID, since int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		UPDATE items SET read = 1
		WHERE read = 0 AND id <= ? AND published >= ? AND (? = 0 OR feed_id = ?) RETURNING id`, upToID, since, feedID, feedID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// NewestID is the highest item id so far; the list hands it back to MarkAllRead.
func (s *Store) NewestID(ctx context.Context) (id int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM items`).Scan(&id)
	return id, err
}
