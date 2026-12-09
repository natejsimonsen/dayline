package main

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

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
	ID        int64  `json:"id"`
	FeedID    int64  `json:"feedId"`
	FeedTitle string `json:"feedTitle"`
	GUID      string `json:"-"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Author    string `json:"author,omitempty"`
	Content   string `json:"content,omitempty"`
	Full      string `json:"full,omitempty"`
	AudioURL  string `json:"audioUrl,omitempty"`
	Published int64  `json:"published"`
	Read      bool   `json:"read"`
	Saved     bool   `json:"saved"`
}

type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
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

func (s *Store) Feeds() ([]Feed, error) {
	rows, err := s.db.Query(`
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

func (s *Store) Feed(id int64) (f Feed, err error) {
	err = s.db.QueryRow(`SELECT id, url, title, site_url FROM feeds WHERE id = ?`, id).
		Scan(&f.ID, &f.URL, &f.Title, &f.SiteURL)
	return f, err
}

func (s *Store) Writer(feedID int64) (w Writer, err error) {
	err = s.db.QueryRow(`SELECT bio, source FROM writers WHERE feed_id = ?`, feedID).Scan(&w.Bio, &w.Source)
	return w, err
}

func (s *Store) SetWriter(feedID int64, w Writer) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO writers (feed_id, bio, source) VALUES (?, ?, ?)`, feedID, w.Bio, w.Source)
	return err
}

func (s *Store) AICheck(itemID int64) (c AICheck, err error) {
	var reasons string
	err = s.db.QueryRow(`SELECT score, reasons, words FROM ai_checks WHERE item_id = ?`, itemID).Scan(&c.Score, &reasons, &c.Words)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(reasons), &c.Reasons)
}

func (s *Store) SetAICheck(itemID int64, c AICheck) error {
	reasons, err := json.Marshal(c.Reasons)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR REPLACE INTO ai_checks (item_id, score, reasons, words) VALUES (?, ?, ?, ?)`, itemID, c.Score, string(reasons), c.Words)
	return err
}

// AddFeed returns the feed's id and whether it is new.
func (s *Store) AddFeed(url, title, siteURL string) (id int64, added bool, err error) {
	res, err := s.db.Exec(`INSERT INTO feeds (url, title, site_url) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, url, title, siteURL)
	if err != nil {
		return 0, false, err
	}
	n, _ := res.RowsAffected()
	err = s.db.QueryRow(`SELECT id FROM feeds WHERE url = ?`, url).Scan(&id)
	return id, n > 0, err
}

func (s *Store) RenameFeed(id int64, title string) error {
	_, err := s.db.Exec(`UPDATE feeds SET title = ? WHERE id = ?`, title, id)
	return err
}

func (s *Store) DeleteFeed(id int64) error {
	_, err := s.db.Exec(`DELETE FROM feeds WHERE id = ?`, id)
	return err
}

// FeedFetched records a successful fetch. It never replaces a title you chose.
func (s *Store) FeedFetched(id int64, title, siteURL, etag, lastModified string) error {
	_, err := s.db.Exec(`
		UPDATE feeds SET error = '', etag = ?, last_modified = ?, site_url = ?,
		       title = CASE WHEN title = '' THEN ? ELSE title END
		WHERE id = ?`, etag, lastModified, siteURL, title, id)
	return err
}

func (s *Store) FeedError(id int64, msg string) error {
	_, err := s.db.Exec(`UPDATE feeds SET error = ? WHERE id = ?`, msg, id)
	return err
}

// ---- items

// SaveItems stores a feed's items and returns how many are new. Known items get
// their text updated but keep their date, read and saved state. New items
// published before readBefore arrive already read.
func (s *Store) SaveItems(feedID int64, items []Item, readBefore time.Time) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added := 0
	for _, it := range items {
		res, err := tx.Exec(`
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
		if _, err := tx.Exec(`
			UPDATE items SET url = ?, title = ?, author = ?, content = ?, audio_url = ?
			WHERE feed_id = ? AND guid = ?`,
			it.URL, it.Title, it.Author, it.Content, it.AudioURL, feedID, it.GUID); err != nil {
			return 0, err
		}
	}
	return added, tx.Commit()
}

type ItemQuery struct {
	View   string // "unread", "saved", or anything else for all
	FeedID int64  // 0 for every feed
	Search string
	Since  int64 // unix seconds; 0 for no limit
	// Cursor: the last item of the previous page. Zero values start at the top.
	BeforeTime, BeforeID int64
	Limit                int
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (s *Store) Items(q ItemQuery) ([]Item, error) {
	where, args := []string{"1"}, []any{}
	switch q.View {
	case "unread":
		where = append(where, "i.read = 0")
	case "saved":
		where = append(where, "i.saved = 1")
	}
	if q.FeedID != 0 {
		where, args = append(where, "i.feed_id = ?"), append(args, q.FeedID)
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
	rows, err := s.db.Query(`
		SELECT i.id, i.feed_id, f.title, i.url, i.title, i.published, i.read, i.saved
		FROM items i JOIN feeds f ON f.id = i.feed_id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY i.published DESC, i.id DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Published, &it.Read, &it.Saved); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (s *Store) Item(id int64) (it Item, err error) {
	err = s.db.QueryRow(`
		SELECT i.id, i.feed_id, f.title, i.url, i.title, i.author, i.content, i.full_content,
		       i.audio_url, i.published, i.read, i.saved
		FROM items i JOIN feeds f ON f.id = i.feed_id WHERE i.id = ?`, id).
		Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Author, &it.Content, &it.Full,
			&it.AudioURL, &it.Published, &it.Read, &it.Saved)
	return it, err
}

func (s *Store) SetFull(id int64, html string) error {
	_, err := s.db.Exec(`UPDATE items SET full_content = ? WHERE id = ?`, html, id)
	return err
}

type Stats struct {
	Feeds     int `json:"feeds"`
	Unread    int `json:"unread"`
	Favorites int `json:"favorites"`
}

func (s *Store) Stats() (st Stats, err error) {
	err = s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM feeds),
		(SELECT COUNT(*) FROM items WHERE read = 0),
		(SELECT COUNT(*) FROM items WHERE saved = 1)`).Scan(&st.Feeds, &st.Unread, &st.Favorites)
	return st, err
}

// SetState changes read and/or saved on items. A nil field is left alone.
func (s *Store) SetState(ids []int64, read, saved *bool) error {
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
		UPDATE items SET read = COALESCE(?, read), saved = COALESCE(?, saved)
		WHERE id IN (SELECT value FROM json_each(?))`, read, saved, string(list))
	return err
}

// MarkAllRead marks matching unread items up to a given id as read, and returns
// their ids so the action can be undone. The id limit protects articles that
// arrived after the list on screen was loaded.
func (s *Store) MarkAllRead(feedID, upToID, since int64) ([]int64, error) {
	rows, err := s.db.Query(`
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
func (s *Store) NewestID() (id int64, err error) {
	err = s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM items`).Scan(&id)
	return id, err
}
