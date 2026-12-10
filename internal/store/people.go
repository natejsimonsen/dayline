package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
)

func (s *Store) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, seen, (SELECT COUNT(*) FROM subscriptions WHERE user_id = u.id) FROM users u ORDER BY id`)
	return collect(rows, err, func(r *sql.Rows, p *Person) error { return r.Scan(&p.ID, &p.Name, &p.Seen, &p.Feeds) })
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
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ? AND id <> ?`, id, viewer.Owner); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, deleteUnfollowed)
	return err
}

// ---- invitations and sessions. Only hashes of their secrets are stored.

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
	now := time.Now()
	err = tx.QueryRowContext(ctx, `DELETE FROM links WHERE hash = ? AND expires > ? RETURNING user_id`, linkHash, now.Unix()).Scan(&person)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET name = CASE WHEN seen = 0 AND ? <> '' THEN ? ELSE name END, seen = ? WHERE id = ?`, name, name, now.Unix(), person); err != nil {
		return err
	}
	if err := startSession(ctx, tx, sessionHash, person, now); err != nil {
		return err
	}
	return tx.Commit()
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func startSession(ctx context.Context, db execer, hash string, person int64, now time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO sessions (hash, user_id, expires) VALUES (?, ?, ?)`, hash, person, now.Add(SessionLasts).Unix())
	return err
}

func (s *Store) StartSession(ctx context.Context, hash string, person int64) error {
	return startSession(ctx, s.db, hash, person, time.Now())
}

// SessionUser returns who a session belongs to, noting that they're here. Each
// visit keeps the session going for another SessionLasts.
func (s *Store) SessionUser(ctx context.Context, hash string) (id int64, err error) {
	var seen int64
	now := time.Now()
	err = s.db.QueryRowContext(ctx, `
		SELECT u.id, u.seen FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.hash = ? AND s.expires > ?`, hash, now.Unix()).Scan(&id, &seen)
	if err == nil && now.Unix()-seen > 300 {
		s.db.ExecContext(ctx, `UPDATE users SET seen = ? WHERE id = ?`, now.Unix(), id)
		s.db.ExecContext(ctx, `UPDATE sessions SET expires = ? WHERE hash = ?`, now.Add(SessionLasts).Unix(), hash)
	}
	return id, err
}

func (s *Store) EndSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = ?`, hash)
	return err
}

// Tidy deletes expired invitations and sessions.
func (s *Store) Tidy(ctx context.Context) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `DELETE FROM links WHERE expires <= ?`, now)
	_, err2 := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, now)
	return errors.Join(err, err2)
}

// AccountSession starts a session for whoever an outside account belongs to. If
// it's new here, an unused invitation connects it to the person invited.
func (s *Store) AccountSession(ctx context.Context, way, account, inviteHash, sessionHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	var person int64
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM accounts WHERE way = ? AND account = ?`, way, account).Scan(&person)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.QueryRowContext(ctx, `DELETE FROM links WHERE hash = ? AND expires > ? RETURNING user_id`, inviteHash, now.Unix()).Scan(&person); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO accounts (way, account, user_id) VALUES (?, ?, ?)`, way, account, person)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET seen = ? WHERE id = ?`, now.Unix(), person); err != nil {
		return err
	}
	if err := startSession(ctx, tx, sessionHash, person, now); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- settings, such as the GitHub app

func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	type setting struct{ name, value string }
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM settings`)
	list, err := collect(rows, err, func(r *sql.Rows, s *setting) error { return r.Scan(&s.name, &s.value) })
	out := map[string]string{}
	for _, s := range list {
		out[s.name] = s.value
	}
	return out, err
}

func (s *Store) SaveSettings(ctx context.Context, settings map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for name, value := range settings {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings (name, value) VALUES (?, ?)`, name, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}
