package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"strconv"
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
-- From before there were people: this, items.read and items.saved. See migrate.
CREATE TABLE IF NOT EXISTS progress (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	block   REAL NOT NULL,
	percent INTEGER NOT NULL,
	at      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS item_groups (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	grp     TEXT NOT NULL -- an id from groups.go
);
-- People. Person 1 is the owner. "seen" is when they were last here.
CREATE TABLE IF NOT EXISTS users (
	id   INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	seen INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS sessions ( -- signed-in browsers; only a hash of the cookie is kept
	hash    TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS links ( -- unused sign-in links, likewise hashed
	hash    TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS accounts ( -- Google and GitHub accounts that people sign in with
	way     TEXT NOT NULL, -- 'google' or 'github'
	account TEXT NOT NULL, -- their id there
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	PRIMARY KEY (way, account)
);
CREATE TABLE IF NOT EXISTS settings (
	name  TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS subscriptions (
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
	title      TEXT NOT NULL DEFAULT '',   -- their own name for it
	via        INTEGER NOT NULL DEFAULT 0, -- whose feed list it came from, or 0
	fresh_from INTEGER NOT NULL,           -- articles older than this count as read
	PRIMARY KEY (user_id, feed_id)
);
CREATE TABLE IF NOT EXISTS item_state (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	read    INTEGER,                    -- NULL: not decided, so go by fresh_from
	saved   INTEGER NOT NULL DEFAULT 0,
	read_at INTEGER NOT NULL DEFAULT 0, -- when they opened it; 0 if marked read in bulk
	PRIMARY KEY (user_id, item_id)
);
CREATE TABLE IF NOT EXISTS places ( -- how far into an article they've read
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	block   REAL NOT NULL,
	percent INTEGER NOT NULL,
	at      INTEGER NOT NULL,
	PRIMARY KEY (user_id, item_id)
);
CREATE TABLE IF NOT EXISTS comments (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	item_id INTEGER REFERENCES items(id) ON DELETE CASCADE, -- NULL: the chat
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	text    TEXT NOT NULL,
	created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS comments_by_item ON comments (item_id);
CREATE INDEX IF NOT EXISTS items_by_feed ON items (feed_id);
CREATE TABLE IF NOT EXISTS seen ( -- the newest comment each person has seen in each thread
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	thread     INTEGER NOT NULL, -- an article's id, or 0 for the chat
	comment_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, thread)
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
	ReadAt    int64     `json:"readAt,omitempty"`
	Comments  int       `json:"comments,omitempty"`
	Group     string    `json:"group,omitempty"` // an id from groups.go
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
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

// migrate moves a database from before there were people over to its owner.
func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version >= 1 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	fresh := now - int64(freshFor.Seconds())
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, name) VALUES (?, 'Me')`, []any{ownerID}},
		{`INSERT INTO subscriptions (user_id, feed_id, fresh_from) SELECT ?, id, ? FROM feeds`, []any{ownerID, fresh}},
		{`INSERT INTO places SELECT ?, item_id, block, percent, at FROM progress`, []any{ownerID}},
		// When articles were read wasn't recorded. Recent ones were likely opened, so
		// list those as read around when they came out.
		{`INSERT INTO item_state (user_id, item_id, read, saved, read_at)
			SELECT ?, i.id, i.read, i.saved, CASE WHEN i.read = 0 THEN 0 ELSE COALESCE(p.at / 1000, IIF(i.published >= ?, i.published, 0)) END
			FROM items i LEFT JOIN progress p ON p.item_id = i.id`, []any{ownerID, fresh}},
		{`PRAGMA user_version = 1`, nil},
	} {
		if _, err := tx.Exec(step.query, step.args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

// ---- feeds

// Feeds lists the feeds the viewer follows.
func (s *Store) Feeds(ctx context.Context) ([]Feed, error) {
	me := reader(ctx)
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, CASE WHEN s.via = 0 THEN f.url ELSE '' END, COALESCE(NULLIF(s.title, ''), f.title) AS name, f.site_url, f.error,
		       (SELECT COUNT(*) FROM items i LEFT JOIN item_state st ON st.item_id = i.id AND st.user_id = s.user_id
		        WHERE i.feed_id = f.id AND NOT COALESCE(st.read, i.published < s.fresh_from))
		FROM subscriptions s JOIN feeds f ON f.id = s.feed_id
		WHERE s.user_id = ? ORDER BY name COLLATE NOCASE`, me)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	feeds := []Feed{}
	for rows.Next() {
		var f Feed
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.Error, &f.Unread); err != nil {
			return nil, err
		}
		feeds = append(feeds, f)
	}
	return feeds, rows.Err()
}

// FollowedFeeds lists every feed that anyone follows, for refreshing.
func (s *Store) FollowedFeeds(ctx context.Context) ([]Feed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, url, title, site_url, etag, last_modified FROM feeds
		WHERE id IN (SELECT feed_id FROM subscriptions)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var feeds []Feed
	for rows.Next() {
		var f Feed
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL, &f.ETag, &f.LastModified); err != nil {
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

// Unchecked lists the owner's articles published since a date that haven't been checked for
// AI writing, newest first.
func (s *Store) Unchecked(ctx context.Context, since time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE published >= ? AND id NOT IN (SELECT item_id FROM ai_checks)
			AND feed_id IN (SELECT feed_id FROM subscriptions WHERE user_id = ?)
		ORDER BY published DESC`, since.Unix(), ownerID)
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

// Ungrouped lists the owner's articles that aren't in one of today's groups, newest first.
func (s *Store) Ungrouped(ctx context.Context) ([]int64, error) {
	known, err := json.Marshal(groupIDs())
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM items WHERE id NOT IN
			(SELECT item_id FROM item_groups WHERE grp IN (SELECT value FROM json_each(?)))
			AND feed_id IN (SELECT feed_id FROM subscriptions WHERE user_id = ?)
		ORDER BY published DESC`, string(known), ownerID)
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

// GroupSizes counts the viewer's articles in each group.
func (s *Store) GroupSizes(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT g.grp, COUNT(*) FROM item_groups g JOIN items i ON i.id = g.item_id
		JOIN subscriptions s ON s.feed_id = i.feed_id AND s.user_id = ? GROUP BY g.grp`, reader(ctx))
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
		viewer(ctx), feedID, via, time.Now().Add(-freshFor).Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) RenameFeed(ctx context.Context, id int64, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE subscriptions SET title = ? WHERE feed_id = ? AND user_id = ?`, title, id, viewer(ctx))
	return err
}

// DeleteFeed stops following a feed. Once nobody follows it, its articles go
// too, unless people have talked about them.
func (s *Store) DeleteFeed(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM subscriptions WHERE feed_id = ? AND user_id = ?`, id, viewer(ctx)); err != nil {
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

// ---- items

// SaveItems stores a feed's items and returns how many are new. Known items get
// their text updated but keep their date.
func (s *Store) SaveItems(ctx context.Context, feedID int64, items []Item) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added, quiet := 0, untraced(ctx)
	for _, it := range items {
		res, err := tx.ExecContext(quiet, `
			INSERT INTO items (feed_id, guid, url, title, author, content, audio_url, published)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			feedID, it.GUID, it.URL, it.Title, it.Author, it.Content, it.AudioURL, it.Published)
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
	View   string // "unread", "read", "saved", "reading" (started but not finished), or anything else for all
	FeedID int64  // 0 for every feed
	Group  string // "" for every group
	Search string
	Since  int64 // unix seconds; 0 for no limit
	// Cursor: the last item of the previous page. Zero values start at the top.
	BeforeTime, BeforeID int64
	Limit                int
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// itemSource joins articles with everything known about them, including the
// given person's own state.
func itemSource(user int64) string {
	return strings.ReplaceAll(`
		FROM items i JOIN feeds f ON f.id = i.feed_id
		LEFT JOIN subscriptions s ON s.feed_id = i.feed_id AND s.user_id = {user}
		LEFT JOIN item_state st ON st.item_id = i.id AND st.user_id = {user}
		LEFT JOIN places p ON p.item_id = i.id AND p.user_id = {user}
		LEFT JOIN ai_checks c ON c.item_id = i.id
		LEFT JOIN item_groups g ON g.item_id = i.id`, "{user}", strconv.FormatInt(user, 10))
}

const (
	// Articles from a feed someone doesn't follow count as read.
	itemRead  = `COALESCE(st.read, i.published < s.fresh_from, 1)`
	feedTitle = `COALESCE(NULLIF(s.title, ''), f.title)`
	following = `s.user_id IS NOT NULL`
)

// Items lists articles from the feeds the viewer follows.
func (s *Store) Items(ctx context.Context, q ItemQuery) ([]Item, error) {
	where, args := []string{following}, []any{labelAbove}
	order := "i.published DESC, i.id DESC"
	switch q.View {
	case "reading":
		where = append(where, "p.percent BETWEEN 2 AND 97")
		order = "p.at DESC"
	case "unread":
		where = append(where, "NOT "+itemRead)
	case "read":
		where = append(where, "st.read = 1 AND st.read_at > 0")
		order = "st.read_at DESC"
	case "saved":
		where = append(where, "st.saved = 1")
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
		SELECT i.id, i.feed_id, `+feedTitle+`, i.url, i.title, i.published, `+itemRead+`, COALESCE(st.saved, 0), COALESCE(st.read_at, 0),
		       COALESCE(c.score, 0) > ?, COALESCE(p.block, 0), COALESCE(p.percent, 0), COALESCE(p.at, 0), COALESCE(g.grp, ''),
		       (SELECT COUNT(*) FROM comments WHERE item_id = i.id)
		`+itemSource(reader(ctx))+`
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
		if err := rows.Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Published, &it.Read, &it.Saved, &it.ReadAt, &it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group, &it.Comments); err != nil {
			return nil, err
		}
		if p.At > 0 {
			it.Progress = &p
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// Item returns one article, if the viewer may see it: they follow its feed, or,
// unless they're a stranger, people have talked about it.
func (s *Store) Item(ctx context.Context, id int64) (it Item, err error) {
	allowed := following
	if viewer(ctx) != stranger {
		allowed = `(` + following + ` OR EXISTS (SELECT 1 FROM comments WHERE item_id = i.id))`
	}
	var p Progress
	err = s.db.QueryRowContext(ctx, `
		SELECT i.id, i.feed_id, `+feedTitle+`, i.url, i.title, i.author, i.content, i.full_content, i.audio_url, i.published,
		       `+itemRead+`, COALESCE(st.saved, 0), COALESCE(c.score, 0) > ?,
		       COALESCE(p.block, 0), COALESCE(p.percent, 0), COALESCE(p.at, 0), COALESCE(g.grp, '')
		`+itemSource(reader(ctx))+`
		WHERE i.id = ? AND `+allowed, labelAbove, id).
		Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Author, &it.Content, &it.Full, &it.AudioURL, &it.Published,
			&it.Read, &it.Saved, &it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group)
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
		SELECT f.id, f.title, f.error, COUNT(i.id),
		       COALESCE(SUM(NOT COALESCE(st.read, i.published < s.fresh_from, 1)), 0), COALESCE(MAX(i.published), 0)
		FROM feeds f LEFT JOIN items i ON i.feed_id = f.id
		LEFT JOIN subscriptions s ON s.feed_id = f.id AND s.user_id = ?
		LEFT JOIN item_state st ON st.item_id = i.id AND st.user_id = ?
		WHERE f.id IN (SELECT feed_id FROM subscriptions) GROUP BY f.id`, ownerID, ownerID)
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
	me := viewer(ctx)
	err = s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM subscriptions WHERE user_id = ?),
		(SELECT COUNT(*) `+itemSource(me)+` WHERE `+following+` AND NOT `+itemRead+`),
		(SELECT COUNT(*) FROM item_state WHERE user_id = ? AND saved = 1)`, me, me).Scan(&st.Feeds, &st.Unread, &st.Favorites)
	return st, err
}

// SetState changes read and/or saved on items. A nil field is left alone.
func (s *Store) SetState(ctx context.Context, ids []int64, read, saved *bool) error {
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	// One article at a time means someone opened it, so it belongs in what they've read.
	openedAt := int64(0)
	if read != nil && *read && len(ids) == 1 {
		openedAt = time.Now().Unix()
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO item_state (user_id, item_id, read, saved, read_at)
		SELECT ?, id, ?, COALESCE(?, 0), ? FROM items WHERE id IN (SELECT value FROM json_each(?))
		ON CONFLICT (user_id, item_id) DO UPDATE SET
			read = COALESCE(excluded.read, read),
			saved = COALESCE(?, saved),
			read_at = CASE WHEN excluded.read IS NULL OR (excluded.read AND excluded.read_at = 0) THEN read_at ELSE excluded.read_at END`,
		viewer(ctx), read, saved, openedAt, string(list), saved)
	return err
}

// SetProgress saves your place in an article, unless a later one is already
// saved, as when an offline phone catches up.
func (s *Store) SetProgress(ctx context.Context, id int64, p Progress) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO places (user_id, item_id, block, percent, at)
		SELECT ?, id, ?, ?, ? FROM items WHERE id = ?
		ON CONFLICT (user_id, item_id) DO UPDATE SET block = excluded.block, percent = excluded.percent, at = excluded.at
		WHERE excluded.at > places.at`, viewer(ctx), max(0, p.Block), max(0, min(100, p.Percent)), min(p.At, time.Now().Add(time.Minute).UnixMilli()), id)
	return err
}

// MarkAllRead marks matching unread items up to a given id as read, and returns
// their ids so the action can be undone. The id limit protects articles that
// arrived after the list on screen was loaded.
func (s *Store) MarkAllRead(ctx context.Context, feedID, upToID, since int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id `+itemSource(viewer(ctx))+`
		WHERE `+following+` AND NOT `+itemRead+` AND i.id <= ? AND i.published >= ? AND (? = 0 OR i.feed_id = ?)`, upToID, since, feedID, feedID)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO item_state (user_id, item_id, read) SELECT ?, value, 1 FROM json_each(?) WHERE true
		ON CONFLICT (user_id, item_id) DO UPDATE SET read = 1`, viewer(ctx), string(list))
	return ids, err
}

// NewestID is the highest item id so far; the list hands it back to MarkAllRead.
func (s *Store) NewestID(ctx context.Context) (id int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM items`).Scan(&id)
	return id, err
}
