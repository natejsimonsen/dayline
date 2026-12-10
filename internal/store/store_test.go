package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
)

// oldDB makes a database as an earlier version of Dayline left it.
func oldDB(t *testing.T, version int, setup ...string) string {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for i := range version {
		tx, _ := db.Begin()
		if err := migrations[i](tx); err != nil {
			t.Fatal(err)
		}
		tx.Commit()
	}
	for _, q := range append(setup, fmt.Sprintf(`PRAGMA user_version = %d`, version)) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	return path
}

func me(t *testing.T) context.Context { return viewer.As(t.Context(), viewer.Owner) }

func TestUpgradeFromBeforePeople(t *testing.T) {
	now := time.Now().Unix()
	path := oldDB(t, 0,
		`INSERT INTO feeds (id, url, title) VALUES (1, 'https://example.com/f', 'F')`,
		fmt.Sprintf(`INSERT INTO items (id, feed_id, guid, title, published, read, saved) VALUES
			(1, 1, 'a', 'read and liked', %d, 1, 1), (2, 1, 'b', 'unread', %d, 0, 0), (3, 1, 'c', 'old', 1000001, 1, 0), (4, 1, 'd', 'old but unread', 1000001, 0, 0)`, now, now-5),
		`INSERT INTO progress VALUES (1, 12.5, 40, 5000)`,
	)
	var store *Store
	var err error
	for range 2 { // the second time, there must be nothing left to do
		if store, err = Open(path); err != nil {
			t.Fatal(err)
		}
		defer store.Close()
	}
	count := func(view string) int {
		items, err := store.Items(me(t), ItemQuery{View: view, Limit: 9})
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	if count("unread") != 2 || count("saved") != 1 || count("all") != 4 || count("read") != 1 || count("reading") != 1 {
		t.Fatal(count("unread"), count("saved"), count("all"), count("read"), count("reading"))
	}
	if it, _ := store.Item(me(t), 1); it.Progress == nil || it.Progress.Percent != 40 || !it.Read || !it.Saved {
		t.Fatalf("%+v", it)
	}
}

// Version 1 is what's running before comments on highlights and audio.
func TestUpgradeKeepsSessionsAndComments(t *testing.T) {
	path := oldDB(t, 1,
		`INSERT INTO users (id, name) VALUES (2, 'Sam')`,
		`INSERT INTO sessions (hash, user_id) VALUES ('h', 2)`,
		`INSERT INTO feeds (id, url, title) VALUES (1, 'https://example.com/f', 'F')`,
		`INSERT INTO items (id, feed_id, guid, title, published) VALUES (1, 1, 'a', 'A', 1000)`,
		`INSERT INTO comments (item_id, user_id, text, created) VALUES (1, 2, 'hi', 1), (NULL, 2, 'old chat', 2)`,
	)
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if who, err := store.SessionUser(t.Context(), "h"); err != nil || who != 2 {
		t.Fatal("signed out by the upgrade", who, err)
	}
	comments, err := store.Comments(me(t), 1)
	if err != nil || len(comments) != 1 || comments[0].Block != -1 || comments[0].ParentID != 0 {
		t.Fatalf("%+v %v", comments, err)
	}
	if in, err := store.Inbox(me(t), 10); err != nil || in.Unread != 0 || len(in.Entries) != 1 {
		t.Fatalf("the old chat shouldn't show: %+v %v", in, err)
	}
	if _, err := store.WantAudio(me(t), 1, 5); err != nil {
		t.Fatal(err)
	}
}

func TestSessionsExpire(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.StartSession(t.Context(), "h", viewer.Owner)
	store.db.Exec(`UPDATE sessions SET expires = 1`)
	if _, err := store.SessionUser(t.Context(), "h"); err != sql.ErrNoRows {
		t.Fatal("an expired session still works", err)
	}
	store.Tidy(t.Context())
	var n int
	store.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatal("expired sessions are kept")
	}
}
