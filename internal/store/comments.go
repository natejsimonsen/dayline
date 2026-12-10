package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/natejsimonsen/dayline/internal/viewer"
)

const commentFields = `c.id, c.item_id, c.user_id, u.name, c.text, c.created, COALESCE(c.parent_id, 0), c.quote, c.block`

func scanComment(r *sql.Rows, c *Comment) error {
	return r.Scan(&c.ID, &c.ItemID, &c.UserID, &c.Name, &c.Text, &c.At, &c.ParentID, &c.Quote, &c.Block)
}

// Comments returns an article's latest comments, oldest first, and marks them seen.
func (s *Store) Comments(ctx context.Context, itemID int64) ([]Comment, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT * FROM (SELECT `+commentFields+` FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.item_id = ? ORDER BY c.id DESC LIMIT 500) ORDER BY 1`, itemID)
	comments, err := collect(rows, err, scanComment)
	if err != nil || len(comments) == 0 {
		return comments, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO seen (user_id, thread, comment_id) VALUES (?, ?, ?)`,
		viewer.ID(ctx), itemID, comments[len(comments)-1].ID)
	return comments, err
}

// AddComment saves the viewer's comment. A reply to a reply joins its thread,
// so threads stay one level deep. The error is sql.ErrNoRows if the parent
// isn't on the same article.
func (s *Store) AddComment(ctx context.Context, c Comment) (Comment, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	if c.ParentID != 0 {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(parent_id, id) FROM comments WHERE id = ? AND item_id = ?`, c.ParentID, c.ItemID).Scan(&c.ParentID)
		if err != nil {
			return c, err
		}
	}
	c.UserID, c.At = viewer.ID(ctx), time.Now().Unix()
	err = tx.QueryRowContext(ctx, `
		INSERT INTO comments (item_id, user_id, text, created, parent_id, quote, block) VALUES (?, ?, ?, ?, NULLIF(?, 0), ?, ?)
		RETURNING id, (SELECT name FROM users WHERE id = ?)`,
		c.ItemID, c.UserID, c.Text, c.At, c.ParentID, c.Quote, c.Block, c.UserID).Scan(&c.ID, &c.Name)
	if err != nil {
		return c, err
	}
	return c, tx.Commit()
}

// DeleteComment deletes the viewer's own comment, or, for the owner, anyone's.
// Replies to it go too.
func (s *Store) DeleteComment(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM comments WHERE id = ? AND (user_id = ? OR ? = ?)`, id, viewer.ID(ctx), viewer.ID(ctx), viewer.Owner)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Inbox lists the latest comments other people left, and how many the viewer hasn't seen.
func (s *Store) Inbox(ctx context.Context, limit int) (Inbox, error) {
	me := viewer.ID(ctx)
	const unseen = `c.id > COALESCE((SELECT comment_id FROM seen WHERE user_id = ? AND thread = c.item_id), 0)`
	in := Inbox{}
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments c WHERE c.item_id IS NOT NULL AND c.user_id <> ? AND `+unseen, me, me).Scan(&in.Unread)
	if err != nil {
		return in, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+commentFields+`, i.title, `+unseen+`,
		       EXISTS (SELECT 1 FROM comments mine WHERE mine.user_id = ? AND mine.item_id = c.item_id AND mine.id < c.id
		               AND (mine.id = c.parent_id OR mine.parent_id IS NULL OR mine.parent_id = c.parent_id))
		FROM comments c JOIN users u ON u.id = c.user_id JOIN items i ON i.id = c.item_id
		WHERE c.user_id <> ? ORDER BY c.id DESC LIMIT ?`, me, me, me, limit)
	in.Entries, err = collect(rows, err, func(r *sql.Rows, e *InboxEntry) error {
		c := &e.Comment
		err := r.Scan(&c.ID, &c.ItemID, &c.UserID, &c.Name, &c.Text, &c.At, &c.ParentID, &c.Quote, &c.Block, &e.Title, &e.Unread, &e.ToMe)
		e.ItemID = c.ItemID
		return err
	})
	return in, err
}

// SeeAll marks every comment seen.
func (s *Store) SeeAll(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO seen (user_id, thread, comment_id)
		SELECT ?, item_id, MAX(id) FROM comments WHERE item_id IS NOT NULL GROUP BY item_id`, viewer.ID(ctx))
	return err
}
