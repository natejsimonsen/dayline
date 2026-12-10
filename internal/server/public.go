package server

import (
	"net/http"
	"strings"

	"github.com/natejsimonsen/dayline/internal/auth"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

// AsOwner treats every request as the owner's. It's for your own network.
func AsOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(viewer.As(r.Context(), viewer.Owner)))
	})
}

// FrontDoor is for the address Tailscale serves, which Tailscale Funnel can
// also open to the whole internet. It works out who is there:
//
//	the owner   signed in to Tailscale as ownerLogin, or with their own Google or GitHub account
//	a friend    has a sign-in cookie, from an invitation
//	a stranger  anyone else; they get a view-only copy
//
// Tailscale adds Tailscale-User-Login for people on your tailnet only, and
// removes it from anything a visitor sends. That holds only for requests that
// come through Tailscale, so this must never listen anywhere else can reach:
// compose.yaml publishes it on 127.0.0.1.
func FrontDoor(db *store.Store, app, public http.Handler, ownerLogin string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only reachable over HTTPS, so browsers may as well insist on it.
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		login := r.Header.Get("Tailscale-User-Login")
		if r.Header.Get("Tailscale-Funnel-Request") != "" {
			login = ""
		}
		if strings.HasPrefix(r.URL.Path, "/auth/") { // signing in works the same whoever you are
			public.ServeHTTP(w, r)
			return
		}
		if login != "" && (ownerLogin == "" || strings.EqualFold(login, ownerLogin)) {
			app.ServeHTTP(w, r.WithContext(viewer.As(r.Context(), viewer.Owner)))
			return
		}
		if person := auth.SignedIn(db, r); person >= viewer.Owner {
			app.ServeHTTP(w, r.WithContext(viewer.As(r.Context(), person)))
			return
		}
		public.ServeHTTP(w, r)
	})
}

// PublicRoutes lists the only things a stranger can do: read and listen to
// what the owner follows, or accept an invitation. It hides what the owner has
// read, feeds' addresses, which can contain private keys, and everything
// friends do.
func (s *Server) PublicRoutes() http.Handler {
	mux := http.NewServeMux()
	serveWeb(mux)
	mux.HandleFunc("GET /auth/{way}", s.Login.Start)
	mux.HandleFunc("GET /auth/{way}/callback", s.Login.Finish)
	mux.HandleFunc("GET /auth/github/created", s.Login.Created)
	invited := join(s.Store)
	mux.HandleFunc("POST /api/join", func(w http.ResponseWriter, r *http.Request) {
		if len(s.Login.Ways()) > 0 { // then an invitation isn't enough by itself
			forbidden(w)
			return
		}
		invited(w, r)
	})

	mux.HandleFunc("GET /api/feeds", serveJSON(func(r *http.Request) (any, error) {
		feeds, err := s.Store.Feeds(r.Context())
		out := []store.Feed{}
		for _, f := range feeds {
			out = append(out, store.Feed{ID: f.ID, Title: f.Title})
		}
		return out, err
	}))

	mux.HandleFunc("GET /api/groups", serveJSON(func(r *http.Request) (any, error) { return s.listGroups(r) }))

	mux.HandleFunc("GET /api/items", serveJSON(func(r *http.Request) (any, error) {
		view := r.URL.Query().Get("view")
		if view != "saved" && view != "listen" {
			view = "all"
		}
		page, err := s.listItems(r, view)
		for i := range page.Items {
			hidePrivate(&page.Items[i])
		}
		return page, err
	}))

	mux.HandleFunc("GET /api/items/{id}", serveJSON(func(r *http.Request) (any, error) {
		it, err := s.Store.Item(r.Context(), pathID(r))
		hidePrivate(&it)
		return it, err
	}))

	mux.HandleFunc("GET /api/items/{id}/audio", serveJSON(s.audioInfo))
	mux.HandleFunc("GET /api/items/{id}/audio.mp3", s.audioFile)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { forbidden(w) })

	handler := http.NewCrossOriginProtection().Handler(mux)
	public := telemetry.Observe(secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Dayline-Public", s.Login.PublicHeader()) // tells web/ to hide the controls
		w.Header().Set("X-Robots-Tag", "noindex")                  // these are other people's articles
		handler.ServeHTTP(w, r)
	})))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		public.ServeHTTP(w, r.WithContext(viewer.As(r.Context(), viewer.Stranger)))
	})
}

func hidePrivate(it *store.Item) {
	it.Read, it.ReadAt, it.Progress, it.LooksAI, it.Comments = false, 0, nil, false, 0
	if it.Listen != "ready" {
		it.Listen = ""
	}
}
