package server

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/natejsimonsen/dayline/internal/store"
)

const (
	maxComment = 8000 // bytes
	maxQuote   = 1000 // characters of highlighted text
)

// commentRoutes are comments on articles, on passages highlighted in them, and
// replies, plus an inbox of what other people said. There is no general chat.
func (s *Server) commentRoutes(r router) {
	r.api("GET /api/items/{id}/comments", func(r *http.Request) (any, error) {
		if _, err := s.Store.Item(r.Context(), pathID(r)); err != nil { // only about articles they can see
			return nil, err
		}
		return s.Store.Comments(r.Context(), pathID(r))
	})

	r.api("POST /api/items/{id}/comments", func(r *http.Request) (any, error) {
		if err := slowDown(r, "comment", 30); err != nil {
			return nil, err
		}
		if _, err := s.Store.Item(r.Context(), pathID(r)); err != nil {
			return nil, err
		}
		var in struct {
			Text     string
			ParentID int64
			Quote    string
			Block    *int
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		c := store.Comment{ItemID: pathID(r), Text: strings.TrimSpace(in.Text), ParentID: in.ParentID,
			Quote: strings.Join(strings.Fields(in.Quote), " "), Block: -1}
		switch {
		case c.Text == "":
			return nil, say("write something first")
		case len(c.Text) > maxComment:
			return nil, say("that's too long")
		case utf8.RuneCountInString(c.Quote) > maxQuote:
			return nil, say("that highlight is too long. Pick a shorter passage")
		case c.ParentID < 0:
			return nil, say("that reply isn't valid")
		}
		if in.Block != nil && *in.Block >= 0 && c.Quote != "" {
			c.Block = *in.Block
		}
		return s.Store.AddComment(r.Context(), c)
	})

	r.api("DELETE /api/comments/{id}", func(r *http.Request) (any, error) {
		return nil, s.Store.DeleteComment(r.Context(), pathID(r))
	})

	r.api("GET /api/inbox", func(r *http.Request) (any, error) { return s.Store.Inbox(r.Context(), 100) })
	r.api("POST /api/inbox/seen", func(r *http.Request) (any, error) { return nil, s.Store.SeeAll(r.Context()) })
}
