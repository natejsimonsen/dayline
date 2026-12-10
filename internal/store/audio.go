package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Audio returns an article's recording, once it's ready.
func (s *Store) Audio(ctx context.Context, itemID int64) (a Audio, err error) {
	var segments string
	err = s.db.QueryRowContext(ctx, `SELECT item_id, voice, segments, seconds, at FROM audio WHERE item_id = ? AND state = 'ready'`, itemID).
		Scan(&a.ItemID, &a.Voice, &segments, &a.Seconds, &a.At)
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal([]byte(segments), &a.Segments)
}

// WantAudio puts an article at the front of the line to be read aloud. It
// returns false if there's no room in the line.
func (s *Store) WantAudio(ctx context.Context, itemID int64, room int) (bool, error) {
	var waiting int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audio WHERE state = 'wanted'`).Scan(&waiting); err != nil {
		return false, err
	}
	if waiting >= room {
		return false, nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audio (item_id, state, at) VALUES (?, 'wanted', ?)
		ON CONFLICT (item_id) DO UPDATE SET state = 'wanted', at = excluded.at, tries = 0 WHERE state = 'failed'`, itemID, time.Now().Unix())
	return true, err
}

// NextAudio picks the next article to read aloud: one somebody asked for, or
// else the newest one published since a time that has no recording yet. It
// marks it as being made. The error is sql.ErrNoRows if there's nothing to do.
func (s *Store) NextAudio(ctx context.Context, since time.Time, retryAfter time.Duration) (id int64, err error) {
	now := time.Now()
	err = s.db.QueryRowContext(ctx, `
		SELECT i.id FROM items i LEFT JOIN audio a ON a.item_id = i.id
		WHERE a.state = 'wanted'
		   OR (i.published >= ? AND i.feed_id IN (SELECT feed_id FROM subscriptions)
		       AND (a.item_id IS NULL OR (a.state = 'failed' AND a.tries < 3 AND a.at < ?)))
		ORDER BY a.state = 'wanted' DESC, a.at, i.published DESC LIMIT 1`, since.Unix(), now.Add(-retryAfter).Unix()).Scan(&id)
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO audio (item_id, state, at) VALUES (?, 'making', ?)
		ON CONFLICT (item_id) DO UPDATE SET state = 'making', at = excluded.at`, id, now.Unix())
	return id, err
}

// AudioMade records a finished recording.
func (s *Store) AudioMade(ctx context.Context, a Audio) error {
	segments, err := json.Marshal(a.Segments)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE audio SET state = 'ready', voice = ?, segments = ?, seconds = ?, at = ?, error = '' WHERE item_id = ?`,
		a.Voice, string(segments), a.Seconds, time.Now().Unix(), a.ItemID)
	return err
}

// AudioFailed records a failure. With retry false it won't be tried again
// unless someone asks.
func (s *Store) AudioFailed(ctx context.Context, itemID int64, reason string, retry bool) error {
	tries := "tries + 1"
	if !retry {
		tries = "99"
	}
	_, err := s.db.ExecContext(ctx, `UPDATE audio SET state = 'failed', error = ?, at = ?, tries = `+tries+` WHERE item_id = ?`,
		reason, time.Now().Unix(), itemID)
	return err
}

// AudioLater puts an article back at the front of the line, after trouble that
// wasn't its fault.
func (s *Store) AudioLater(ctx context.Context, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE audio SET state = 'wanted' WHERE item_id = ?`, itemID)
	return err
}

// ResumeAudio puts recordings that were cut off, as by a restart, back in line.
func (s *Store) ResumeAudio(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE audio SET state = 'wanted' WHERE state = 'making'`)
	return err
}

// OldAudio lists recordings made before a time that nobody has listened to or
// read since then, for deleting.
func (s *Store) OldAudio(ctx context.Context, before time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT item_id FROM audio WHERE state = 'ready' AND at < ?
		AND item_id NOT IN (SELECT item_id FROM places WHERE at >= ?)`, before.Unix(), before.UnixMilli())
	return collect(rows, err, scanID)
}

// ForgetAudio deletes the record of a recording.
func (s *Store) ForgetAudio(ctx context.Context, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM audio WHERE item_id = ?`, itemID)
	return err
}

// HasAudio reports whether the database still knows of a recording, so files
// left behind by deleted articles can go.
func (s *Store) HasAudio(ctx context.Context, itemID int64) (bool, error) {
	var state string
	err := s.db.QueryRowContext(ctx, `SELECT state FROM audio WHERE item_id = ?`, itemID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
