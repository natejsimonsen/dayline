package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- who is viewing

const (
	ownerID  = 1  // friends are numbered from 2
	stranger = -1 // anyone not signed in; sees a limited version of what the owner sees

	friendFeeds = 100                  // how many feeds a friend can follow
	linkLasts   = 7 * 24 * time.Hour   // how long an invitation works
	stayIn      = 365 * 24 * time.Hour // how long a browser stays signed in
	cookieName  = "__Host-dayline"     // __Host- makes browsers insist on HTTPS
)

type viewerKey struct{}

// as says who a request, or other work, is for.
func as(ctx context.Context, user int64) context.Context {
	return context.WithValue(ctx, viewerKey{}, user)
}

// viewer is who this is for, or 0, who can't see anything, if nobody said.
func viewer(ctx context.Context) int64 {
	user, _ := ctx.Value(viewerKey{}).(int64)
	return user
}

// reader is whose feeds to show the viewer.
func reader(ctx context.Context) int64 {
	if v := viewer(ctx); v != stranger {
		return v
	}
	return ownerID
}

// ---- signing in

// newSecret returns a random secret and the hash of it that gets stored.
func newSecret() (secret, hash string) {
	b := make([]byte, 32)
	rand.Read(b)
	secret = base64.RawURLEncoding.EncodeToString(b)
	return secret, hashOf(secret)
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// signedIn returns the friend a request's cookie belongs to, or 0.
func signedIn(store *Store, r *http.Request) int64 {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return 0
	}
	user, err := store.SessionUser(r.Context(), hashOf(cookie.Value))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.ErrorContext(r.Context(), "checking sign-in", "error", err)
	}
	return user
}

func setCookie(w http.ResponseWriter, value string, lasts time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: int(lasts.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// join turns an invitation into a signed-in browser.
func join(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveJSON(func(r *http.Request) (any, error) {
			if err := slowDown(r, "join", 30); err != nil {
				return nil, err
			}
			r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
			var in struct{ Token, Name string }
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			secret, hash := newSecret()
			err := store.Join(r.Context(), hashOf(in.Token), hash, personName(in.Name))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, userError{errors.New("that invitation was already used or has expired. Ask for a new one")}
			}
			if err != nil {
				return nil, err
			}
			setCookie(w, secret, stayIn)
			return nil, nil
		})(w, r)
	}
}

func personName(s string) string {
	name := []rune(strings.Join(strings.Fields(s), " "))
	return string(name[:min(len(name), 40)])
}

// ---- limits

var pace = struct {
	sync.Mutex
	minute int64
	counts map[string]int
}{counts: map[string]int{}}

// slowDown limits how often each friend, and strangers all together, can do
// something each minute. The owner isn't limited.
func slowDown(r *http.Request, what string, perMinute int) error {
	who := viewer(r.Context())
	if who == ownerID {
		return nil
	}
	pace.Lock()
	defer pace.Unlock()
	if now := time.Now().Unix() / 60; now != pace.minute {
		pace.minute = now
		clear(pace.counts)
	}
	key := what + strconv.FormatInt(who, 10)
	if pace.counts[key]++; pace.counts[key] > perMinute {
		return userError{errors.New("that's a lot at once. Try again in a minute")}
	}
	return nil
}

// ---- routes

func peopleRoutes(mux *http.ServeMux, store *Store, login *Login, api, ownerAPI func(string, apiFunc)) {
	api("GET /api/me", func(r *http.Request) (any, error) {
		people, err := store.People(r.Context())
		return map[string]any{
			"id": viewer(r.Context()), "owner": viewer(r.Context()) == ownerID, "people": people, "ways": login.ways(), // of signing in
			"address": os.Getenv("PUBLIC_URL"), // where invitations point
		}, err
	})

	api("PATCH /api/me", func(r *http.Request) (any, error) {
		var in struct{ Name string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		name := personName(in.Name)
		if name == "" {
			return nil, userError{errors.New("a name can't be empty")}
		}
		return nil, store.Rename(r.Context(), viewer(r.Context()), name)
	})

	// A link that signs in another of your own devices.
	api("POST /api/me/link", func(r *http.Request) (any, error) {
		if viewer(r.Context()) == ownerID {
			return nil, userError{errors.New("you're signed in wherever Tailscale is")}
		}
		if len(login.ways()) > 0 {
			return nil, userError{errors.New("sign in the same way on your other device")}
		}
		if err := slowDown(r, "link", 5); err != nil {
			return nil, err
		}
		return newLink(r.Context(), store, viewer(r.Context()))
	})

	mux.HandleFunc("POST /api/leave", func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(cookieName); err == nil {
			store.EndSession(r.Context(), hashOf(cookie.Value))
		}
		setCookie(w, "", -time.Second)
	})

	ownerAPI("POST /api/people", func(r *http.Request) (any, error) {
		var in struct{ Name string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		name := personName(in.Name)
		if name == "" {
			return nil, userError{errors.New("give them a name")}
		}
		id, err := store.AddPerson(r.Context(), name)
		if err != nil {
			return nil, err
		}
		return newLink(r.Context(), store, id)
	})

	ownerAPI("POST /api/people/{id}/link", func(r *http.Request) (any, error) {
		if pathID(r) <= ownerID {
			return nil, sql.ErrNoRows
		}
		return newLink(r.Context(), store, pathID(r))
	})

	ownerAPI("DELETE /api/people/{id}", func(r *http.Request) (any, error) {
		if pathID(r) <= ownerID {
			return nil, sql.ErrNoRows
		}
		return nil, store.RemovePerson(r.Context(), pathID(r))
	})

	// The owner can look through anyone's feeds. Friends can look through the
	// owner's, which strangers can already see.
	maySee := func(r *http.Request, person int64) bool {
		return viewer(r.Context()) == ownerID || person == ownerID
	}

	api("GET /api/people/{id}/feeds", func(r *http.Request) (any, error) {
		if !maySee(r, pathID(r)) {
			return nil, sql.ErrNoRows
		}
		return store.PersonFeeds(r.Context(), pathID(r))
	})

	api("POST /api/people/{id}/feeds/{feed}", func(r *http.Request) (any, error) {
		person := pathID(r)
		feed, _ := strconv.ParseInt(r.PathValue("feed"), 10, 64)
		theirs, err := store.PersonFeeds(r.Context(), person)
		if err != nil || !maySee(r, person) {
			return nil, errors.Join(err, sql.ErrNoRows)
		}
		for _, f := range theirs {
			if f.ID == feed {
				_, err := store.Follow(r.Context(), feed, person)
				return nil, err
			}
		}
		return nil, sql.ErrNoRows
	})

	// A thread is an article's id, or 0 for the chat.
	api("GET /api/threads", func(r *http.Request) (any, error) { return store.Threads(r.Context()) })

	canTalk := func(r *http.Request) error {
		if pathID(r) == 0 {
			return nil
		}
		_, err := store.Item(r.Context(), pathID(r)) // only about articles they can see
		return err
	}

	api("GET /api/threads/{id}", func(r *http.Request) (any, error) {
		if err := canTalk(r); err != nil {
			return nil, err
		}
		return store.Comments(r.Context(), pathID(r))
	})

	api("POST /api/threads/{id}", func(r *http.Request) (any, error) {
		if err := slowDown(r, "comment", 30); err != nil {
			return nil, err
		}
		if err := canTalk(r); err != nil {
			return nil, err
		}
		var in struct{ Text string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		text := strings.TrimSpace(in.Text)
		if text == "" {
			return nil, userError{errors.New("write something first")}
		}
		if len(text) > 8000 {
			return nil, userError{errors.New("that's too long")}
		}
		return nil, store.AddComment(r.Context(), pathID(r), text)
	})

	api("DELETE /api/comments/{id}", func(r *http.Request) (any, error) {
		return nil, store.DeleteComment(r.Context(), pathID(r))
	})
}

func newLink(ctx context.Context, store *Store, person int64) (any, error) {
	secret, hash := newSecret()
	if err := store.AddLink(ctx, hash, person, time.Now().Add(linkLasts)); err != nil {
		return nil, err
	}
	return map[string]string{"token": secret}, nil
}

// ---- storage

type Person struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Seen  int64  `json:"seen"`
	Feeds int    `json:"feeds"`
}

func (s *Store) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, seen, (SELECT COUNT(*) FROM subscriptions WHERE user_id = u.id) FROM users u ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	people := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Seen, &p.Feeds); err != nil {
			return nil, err
		}
		people = append(people, p)
	}
	return people, rows.Err()
}

func (s *Store) AddPerson(ctx context.Context, name string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO users (name) VALUES (?)`, name)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Rename(ctx context.Context, person int64, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET name = ? WHERE id = ?`, name, person)
	return err
}

// RemovePerson signs someone out everywhere and deletes everything of theirs,
// comments included.
func (s *Store) RemovePerson(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND id <> ?`, id, ownerID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, deleteUnfollowed)
	return err
}

func (s *Store) AddLink(ctx context.Context, hash string, person int64, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO links (hash, user_id, expires) SELECT ?, id, ? FROM users WHERE id = ?`, hash, expires.Unix(), person)
	return err
}

// Join uses up a link and starts a session for the person it was for. A name is
// only taken the first time, so a later link can't rename anyone.
func (s *Store) Join(ctx context.Context, linkHash, sessionHash, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var person int64
	now := time.Now().Unix()
	err = tx.QueryRowContext(ctx, `DELETE FROM links WHERE hash = ? AND expires > ? RETURNING user_id`, linkHash, now).Scan(&person)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET name = CASE WHEN seen = 0 AND ? <> '' THEN ? ELSE name END, seen = ? WHERE id = ?`, name, name, now, person); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (hash, user_id) VALUES (?, ?)`, sessionHash, person); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionUser returns who a session belongs to, noting that they're here.
func (s *Store) SessionUser(ctx context.Context, hash string) (id int64, err error) {
	var seen int64
	err = s.db.QueryRowContext(ctx, `SELECT u.id, u.seen FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.hash = ?`, hash).Scan(&id, &seen)
	if now := time.Now().Unix(); err == nil && now-seen > 300 {
		s.db.ExecContext(ctx, `UPDATE users SET seen = ? WHERE id = ?`, now, id)
	}
	return id, err
}

func (s *Store) EndSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = ?`, hash)
	return err
}

type PersonFeed struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Following bool   `json:"following"` // whether the viewer follows it too
}

func (s *Store) PersonFeeds(ctx context.Context, person int64) ([]PersonFeed, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.title, EXISTS (SELECT 1 FROM subscriptions mine WHERE mine.feed_id = f.id AND mine.user_id = ?)
		FROM subscriptions s JOIN feeds f ON f.id = s.feed_id WHERE s.user_id = ? ORDER BY f.title COLLATE NOCASE`, viewer(ctx), person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	feeds := []PersonFeed{}
	for rows.Next() {
		var f PersonFeed
		if err := rows.Scan(&f.ID, &f.Title, &f.Following); err != nil {
			return nil, err
		}
		feeds = append(feeds, f)
	}
	return feeds, rows.Err()
}

// Thread is a conversation about an article, or the chat, whose id is 0.
type Thread struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Count  int    `json:"count"`
	Unread int    `json:"unread"`
	Last   int64  `json:"last"` // the newest comment's id
	Name   string `json:"name"` // who wrote it
	Text   string `json:"text"`
	At     int64  `json:"at"`
}

func (s *Store) Threads(ctx context.Context) ([]Thread, error) {
	me := viewer(ctx)
	rows, err := s.db.QueryContext(ctx, `
		WITH t AS (SELECT COALESCE(item_id, 0) AS id, COUNT(*) AS n, MAX(id) AS last FROM comments GROUP BY 1)
		SELECT t.id, COALESCE(i.title, ''), t.n,
		       (SELECT COUNT(*) FROM comments x WHERE COALESCE(x.item_id, 0) = t.id AND x.user_id <> ? AND x.id >
		           COALESCE((SELECT comment_id FROM seen WHERE user_id = ? AND thread = t.id), 0)),
		       t.last, u.name, substr(c.text, 1, 200), c.created
		FROM t JOIN comments c ON c.id = t.last JOIN users u ON u.id = c.user_id LEFT JOIN items i ON i.id = t.id
		ORDER BY t.last DESC LIMIT 100`, me, me)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	threads := []Thread{}
	for rows.Next() {
		var t Thread
		if err := rows.Scan(&t.ID, &t.Title, &t.Count, &t.Unread, &t.Last, &t.Name, &t.Text, &t.At); err != nil {
			return nil, err
		}
		threads = append(threads, t)
	}
	return threads, rows.Err()
}

type Comment struct {
	ID     int64  `json:"id"`
	UserID int64  `json:"userId"`
	Name   string `json:"name"`
	Text   string `json:"text"`
	At     int64  `json:"at"`
}

// Comments returns a thread's latest comments, oldest first, and marks them seen.
func (s *Store) Comments(ctx context.Context, thread int64) ([]Comment, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT * FROM (SELECT c.id, c.user_id, u.name, c.text, c.created FROM comments c JOIN users u ON u.id = c.user_id
		WHERE COALESCE(c.item_id, 0) = ? ORDER BY c.id DESC LIMIT 300) ORDER BY 1`, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []Comment{}
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.UserID, &c.Name, &c.Text, &c.At); err != nil {
			return nil, err
		}
		comments = append(comments, c)
	}
	if err := rows.Err(); err != nil || len(comments) == 0 {
		return comments, err
	}
	rows.Close()
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO seen (user_id, thread, comment_id) VALUES (?, ?, ?)`,
		viewer(ctx), thread, comments[len(comments)-1].ID)
	return comments, err
}

func (s *Store) AddComment(ctx context.Context, thread int64, text string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO comments (item_id, user_id, text, created) VALUES (NULLIF(?, 0), ?, ?, ?)`,
		thread, viewer(ctx), text, time.Now().Unix())
	return err
}

// DeleteComment deletes the viewer's own comment, or, for the owner, anyone's.
func (s *Store) DeleteComment(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM comments WHERE id = ? AND (user_id = ? OR ? = ?)`, id, viewer(ctx), viewer(ctx), ownerID)
	return err
}
