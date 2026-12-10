package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

// SaveItems stores a feed's items and returns how many are new. Known items get
// their text updated but keep their date.
func (s *Store) SaveItems(ctx context.Context, feedID int64, items []Item) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	added, quiet := 0, telemetry.Untraced(ctx)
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
		LEFT JOIN item_groups g ON g.item_id = i.id
		LEFT JOIN audio a ON a.item_id = i.id`, "{user}", strconv.FormatInt(user, 10))
}

const (
	// Articles from a feed someone doesn't follow count as read.
	itemRead  = `COALESCE(st.read, i.published < s.fresh_from, 1)`
	feedTitle = `COALESCE(NULLIF(s.title, ''), f.title)`
	following = `s.user_id IS NOT NULL`
	listen    = `CASE a.state WHEN 'ready' THEN 'ready' WHEN 'wanted' THEN 'making' WHEN 'making' THEN 'making' ELSE '' END`
)

// Items lists articles from the feeds the viewer follows.
func (s *Store) Items(ctx context.Context, q ItemQuery) ([]Item, error) {
	where, args := []string{following}, []any{LabelAbove}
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
	case "listen":
		where = append(where, "a.state = 'ready'")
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
		       (SELECT COUNT(*) FROM comments WHERE item_id = i.id), `+listen+`
		`+itemSource(viewer.Reader(ctx))+`
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+order+` LIMIT ?`, append(args, q.Limit)...)
	return collect(rows, err, func(r *sql.Rows, it *Item) error {
		var p Progress
		err := r.Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Published, &it.Read, &it.Saved, &it.ReadAt,
			&it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group, &it.Comments, &it.Listen)
		if p.At > 0 {
			it.Progress = &p
		}
		return err
	})
}

// Item returns one article, if the viewer may see it: they follow its feed, or,
// unless they're a stranger, people have talked about it.
func (s *Store) Item(ctx context.Context, id int64) (Item, error) {
	allowed := following
	if viewer.ID(ctx) != viewer.Stranger {
		allowed = `(` + following + ` OR EXISTS (SELECT 1 FROM comments WHERE item_id = i.id))`
	}
	return s.item(ctx, id, viewer.Reader(ctx), allowed)
}

// AnyItem returns an article whoever follows it, for work done in the background.
func (s *Store) AnyItem(ctx context.Context, id int64) (Item, error) {
	return s.item(ctx, id, viewer.Owner, "true")
}

func (s *Store) item(ctx context.Context, id, user int64, allowed string) (it Item, err error) {
	var p Progress
	err = s.db.QueryRowContext(ctx, `
		SELECT i.id, i.feed_id, `+feedTitle+`, i.url, i.title, i.author, i.content, i.full_content, i.audio_url, i.published,
		       `+itemRead+`, COALESCE(st.saved, 0), COALESCE(c.score, 0) > ?,
		       COALESCE(p.block, 0), COALESCE(p.percent, 0), COALESCE(p.at, 0), COALESCE(g.grp, ''),
		       (SELECT COUNT(*) FROM comments WHERE item_id = i.id), `+listen+`
		`+itemSource(user)+`
		WHERE i.id = ? AND `+allowed, LabelAbove, id).
		Scan(&it.ID, &it.FeedID, &it.FeedTitle, &it.URL, &it.Title, &it.Author, &it.Content, &it.Full, &it.AudioURL, &it.Published,
			&it.Read, &it.Saved, &it.LooksAI, &p.Block, &p.Percent, &p.At, &it.Group, &it.Comments, &it.Listen)
	if p.At > 0 {
		it.Progress = &p
	}
	return it, err
}

func (s *Store) SetFull(ctx context.Context, id int64, html string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE items SET full_content = ? WHERE id = ?`, html, id)
	return err
}

func (s *Store) Stats(ctx context.Context) (st Stats, err error) {
	me := viewer.ID(ctx)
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
		viewer.ID(ctx), read, saved, openedAt, string(list), saved)
	return err
}

// SetProgress saves your place in an article, unless a later one is already
// saved, as when an offline phone catches up.
func (s *Store) SetProgress(ctx context.Context, id int64, p Progress) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO places (user_id, item_id, block, percent, at)
		SELECT ?, id, ?, ?, ? FROM items WHERE id = ?
		ON CONFLICT (user_id, item_id) DO UPDATE SET block = excluded.block, percent = excluded.percent, at = excluded.at
		WHERE excluded.at > places.at`, viewer.ID(ctx), max(0, p.Block), max(0, min(100, p.Percent)), min(p.At, time.Now().Add(time.Minute).UnixMilli()), id)
	return err
}

// MarkAllRead marks matching unread items up to a given id as read, and returns
// their ids so the action can be undone. The id limit protects articles that
// arrived after the list on screen was loaded.
func (s *Store) MarkAllRead(ctx context.Context, feedID, upToID, since int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id `+itemSource(viewer.ID(ctx))+`
		WHERE `+following+` AND NOT `+itemRead+` AND i.id <= ? AND i.published >= ? AND (? = 0 OR i.feed_id = ?)`, upToID, since, feedID, feedID)
	ids, err := collect(rows, err, scanID)
	if err != nil {
		return nil, err
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO item_state (user_id, item_id, read) SELECT ?, value, 1 FROM json_each(?) WHERE true
		ON CONFLICT (user_id, item_id) DO UPDATE SET read = 1`, viewer.ID(ctx), string(list))
	return ids, err
}

// NewestID is the highest item id so far; the list hands it back to MarkAllRead.
func (s *Store) NewestID(ctx context.Context) (id int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM items`).Scan(&id)
	return id, err
}
