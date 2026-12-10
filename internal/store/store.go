// Package store keeps everything in SQLite. Every query lives in this package.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"github.com/XSAM/otelsql"
	"github.com/natejsimonsen/dayline/internal/viewer"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	_ "modernc.org/sqlite"
)

const (
	// FreshFor is how far back a newly followed feed's articles count as unread.
	FreshFor = 30 * 24 * time.Hour
	// LabelAbove is the AI-writing score above which an article gets a label.
	LabelAbove = 75
	// SessionLasts is how long a browser stays signed in without visiting.
	SessionLasts = 365 * 24 * time.Hour
)

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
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
		return nil, fmt.Errorf("upgrading the database: %w", err)
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Bytes is the size of the database.
func (s *Store) Bytes(ctx context.Context) (n int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&n)
	return n, err
}

// collect reads every row with scan.
func collect[T any](rows *sql.Rows, err error, scan func(*sql.Rows, *T) error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanID(rows *sql.Rows, id *int64) error { return rows.Scan(id) }

// ---- schema

// schema is the database as of version 1. Later changes are steps in migrations.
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
	audio_url    TEXT NOT NULL DEFAULT '', -- a podcast's own audio
	published    INTEGER NOT NULL,         -- unix seconds
	read         INTEGER NOT NULL DEFAULT 0, -- from before there were people; see item_state
	saved        INTEGER NOT NULL DEFAULT 0, -- likewise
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
-- From before there were people; copied into places. See migrations.
CREATE TABLE IF NOT EXISTS progress (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	block   REAL NOT NULL,
	percent INTEGER NOT NULL,
	at      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS item_groups (
	item_id INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
	grp     TEXT NOT NULL -- a group id from the ai package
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
	item_id INTEGER REFERENCES items(id) ON DELETE CASCADE, -- NULL: the old chat, no longer shown
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	text    TEXT NOT NULL,
	created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS comments_by_item ON comments (item_id);
CREATE INDEX IF NOT EXISTS items_by_feed ON items (feed_id);
CREATE TABLE IF NOT EXISTS seen ( -- the newest comment each person has seen on each article
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	thread     INTEGER NOT NULL, -- an article's id
	comment_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, thread)
);
CREATE INDEX IF NOT EXISTS items_by_date ON items (published DESC, id DESC);
`

// migrations upgrade the database one version at a time. Add new steps to the
// end; never change one that has shipped.
var migrations = []func(tx *sql.Tx) error{
	// 1: people. Moves a database from before there were people over to its owner.
	func(tx *sql.Tx) error {
		now := time.Now().Unix()
		fresh := now - int64(FreshFor.Seconds())
		return run(tx,
			step{`INSERT INTO users (id, name) VALUES (?, 'Me')`, []any{viewer.Owner}},
			step{`INSERT INTO subscriptions (user_id, feed_id, fresh_from) SELECT ?, id, ? FROM feeds`, []any{viewer.Owner, fresh}},
			step{`INSERT INTO places SELECT ?, item_id, block, percent, at FROM progress`, []any{viewer.Owner}},
			// When articles were read wasn't recorded. Recent ones were likely opened, so
			// list those as read around when they came out.
			step{`INSERT INTO item_state (user_id, item_id, read, saved, read_at)
				SELECT ?, i.id, i.read, i.saved, CASE WHEN i.read = 0 THEN 0 ELSE COALESCE(p.at / 1000, IIF(i.published >= ?, i.published, 0)) END
				FROM items i LEFT JOIN progress p ON p.item_id = i.id`, []any{viewer.Owner, fresh}},
		)
	},
	// 2: comments on highlights, replies, sessions that expire, and audio.
	func(tx *sql.Tx) error {
		return run(tx,
			// Earlier versions stored date-only posts at midnight UTC; see feeds.convert.
			step{`UPDATE items SET published = published + 43200 WHERE published % 86400 = 0`, nil},
			step{`DROP INDEX IF EXISTS items_unread`, nil}, // on the old read column
			step{`ALTER TABLE comments ADD COLUMN parent_id INTEGER REFERENCES comments(id) ON DELETE CASCADE`, nil},
			step{`ALTER TABLE comments ADD COLUMN quote TEXT NOT NULL DEFAULT ''`, nil},    // the highlighted text
			step{`ALTER TABLE comments ADD COLUMN block INTEGER NOT NULL DEFAULT -1`, nil}, // which paragraph it's in
			step{`ALTER TABLE sessions ADD COLUMN expires INTEGER NOT NULL DEFAULT 0`, nil},
			step{`UPDATE sessions SET expires = ?`, []any{time.Now().Add(SessionLasts).Unix()}},
			step{`CREATE TABLE audio ( -- articles read aloud; the sound is a file named after the item
				item_id  INTEGER PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
				state    TEXT NOT NULL,               -- 'wanted', 'making', 'ready' or 'failed'
				voice    TEXT NOT NULL DEFAULT '',
				segments TEXT NOT NULL DEFAULT '[]',  -- JSON: what is said when
				seconds  REAL NOT NULL DEFAULT 0,
				at       INTEGER NOT NULL DEFAULT 0,  -- when it was asked for, made, or last failed
				tries    INTEGER NOT NULL DEFAULT 0,
				error    TEXT NOT NULL DEFAULT ''
			)`, nil},
		)
	},
}

type step struct {
	query string
	args  []any
}

func run(tx *sql.Tx, steps ...step) error {
	for _, s := range steps {
		if _, err := tx.Exec(s.query, s.args...); err != nil {
			return err
		}
	}
	return nil
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for ; version < len(migrations); version++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if err := migrations[version](tx); err != nil {
			tx.Rollback()
			return fmt.Errorf("step %d: %w", version+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
