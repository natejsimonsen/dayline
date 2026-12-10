package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/natejsimonsen/dayline/internal/auth"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

func (s *Server) peopleRoutes(r router) {
	r.api("GET /api/me", func(r *http.Request) (any, error) {
		people, err := s.Store.People(r.Context())
		return map[string]any{
			"id": viewer.ID(r.Context()), "owner": viewer.IsOwner(r.Context()), "people": people,
			"ways":    s.Login.Ways(), // of signing in
			"address": s.PublicURL,    // where invitations point
			"listen":  s.Audio.On(),   // whether articles can be read aloud
		}, err
	})

	r.api("PATCH /api/me", func(r *http.Request) (any, error) {
		var in struct{ Name string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		name := personName(in.Name)
		if name == "" {
			return nil, say("a name can't be empty")
		}
		return nil, s.Store.Rename(r.Context(), viewer.ID(r.Context()), name)
	})

	// A link that signs in another of your own devices.
	r.api("POST /api/me/link", func(r *http.Request) (any, error) {
		if viewer.IsOwner(r.Context()) {
			return nil, say("you're signed in wherever Tailscale is")
		}
		if len(s.Login.Ways()) > 0 {
			return nil, say("sign in the same way on your other device")
		}
		if err := slowDown(r, "link", 5); err != nil {
			return nil, err
		}
		return newLink(r.Context(), s.Store, viewer.ID(r.Context()))
	})

	r.mux.HandleFunc("POST /api/leave", func(w http.ResponseWriter, r *http.Request) { auth.SignOut(s.Store, w, r) })

	r.owner("POST /api/people", func(r *http.Request) (any, error) {
		var in struct{ Name string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		name := personName(in.Name)
		if name == "" {
			return nil, say("give them a name")
		}
		id, err := s.Store.AddPerson(r.Context(), name)
		if err != nil {
			return nil, err
		}
		return newLink(r.Context(), s.Store, id)
	})

	r.owner("POST /api/people/{id}/link", func(r *http.Request) (any, error) {
		if pathID(r) <= viewer.Owner {
			return nil, sql.ErrNoRows
		}
		return newLink(r.Context(), s.Store, pathID(r))
	})

	r.owner("DELETE /api/people/{id}", func(r *http.Request) (any, error) {
		if pathID(r) <= viewer.Owner {
			return nil, sql.ErrNoRows
		}
		return nil, s.Store.RemovePerson(r.Context(), pathID(r))
	})

	// The owner can look through anyone's feeds. Friends can look through the
	// owner's, which strangers can already see.
	maySee := func(r *http.Request, person int64) bool {
		return viewer.IsOwner(r.Context()) || person == viewer.Owner
	}

	r.api("GET /api/people/{id}/feeds", func(r *http.Request) (any, error) {
		if !maySee(r, pathID(r)) {
			return nil, sql.ErrNoRows
		}
		return s.Store.PersonFeeds(r.Context(), pathID(r))
	})

	r.api("POST /api/people/{id}/feeds/{feed}", func(r *http.Request) (any, error) {
		person := pathID(r)
		if !maySee(r, person) {
			return nil, sql.ErrNoRows
		}
		feed, _ := strconv.ParseInt(r.PathValue("feed"), 10, 64)
		theirs, err := s.Store.PersonFeeds(r.Context(), person)
		if err != nil {
			return nil, err
		}
		for _, f := range theirs {
			if f.ID == feed {
				_, err := s.Store.Follow(r.Context(), feed, person)
				return nil, err
			}
		}
		return nil, sql.ErrNoRows
	})
}

// join turns an invitation into a signed-in browser.
func join(db *store.Store) http.HandlerFunc {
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
			secret, hash := auth.NewSecret()
			err := db.Join(r.Context(), auth.Hash(in.Token), hash, personName(in.Name))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, say("that invitation was already used or has expired. Ask for a new one")
			}
			if err != nil {
				return nil, err
			}
			auth.SetSession(w, secret, store.SessionLasts)
			return nil, nil
		})(w, r)
	}
}

func newLink(ctx context.Context, db *store.Store, person int64) (any, error) {
	secret, hash := auth.NewSecret()
	if err := db.AddLink(ctx, hash, person, time.Now().Add(auth.LinkLasts)); err != nil {
		return nil, err
	}
	return map[string]string{"token": secret}, nil
}

// personName tidies a name and keeps it short.
func personName(s string) string {
	name := []rune(strings.Join(strings.Fields(s), " "))
	return string(name[:min(len(name), 40)])
}
