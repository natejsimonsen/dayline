// Package server is Dayline over HTTP: the full app for the owner and friends,
// and a view-only copy for everyone else.
package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/natejsimonsen/dayline/internal/ai"
	"github.com/natejsimonsen/dayline/internal/audio"
	"github.com/natejsimonsen/dayline/internal/auth"
	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

const (
	pageSize = 60
	maxBody  = 15 << 20 // the largest request body; the owner's OPML files can be big
)

// Server holds what the routes need.
type Server struct {
	Store   *store.Store
	Feeds   *feeds.Feeds
	AI      *ai.AI
	Nightly *ai.Nightly
	Login   *auth.Login
	Audio   *audio.Maker // nil when reading aloud is off
	// PublicURL is where invitations point.
	PublicURL string
}

// Routes is the full app, for whoever the request's context says is viewing (see viewer.As).
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	r := router{mux}
	s.itemRoutes(r)
	s.feedRoutes(r)
	s.peopleRoutes(r)
	s.commentRoutes(r)
	s.audioRoutes(r)
	s.aiRoutes(r)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.Handle("GET /setup/github", ownerOnly(http.HandlerFunc(s.Login.SetUp)))
	r.api("POST /api/browser-error", browserError)
	mux.Handle("GET /metrics", ownerOnly(metricsHandler(s.Store)))
	serveWeb(mux)

	// Refuse writes that other websites try to make through someone's browser.
	app := http.NewCrossOriginProtection().Handler(mux)
	return telemetry.Observe(secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if viewer.ID(r.Context()) < viewer.Owner { // nobody said who this is
			forbidden(w)
			return
		}
		app.ServeHTTP(w, r)
	})))
}

// router adds routes. api is open to the owner and friends; owner only to the owner.
type router struct{ mux *http.ServeMux }

type apiFunc func(r *http.Request) (any, error)

func (rt router) api(pattern string, fn apiFunc)   { rt.mux.HandleFunc(pattern, serveJSON(fn)) }
func (rt router) owner(pattern string, fn apiFunc) { rt.mux.Handle(pattern, ownerOnly(serveJSON(fn))) }

func ownerOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !viewer.IsOwner(r.Context()) {
			forbidden(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// userError is a failure worth showing to the person, as opposed to a bug.
type userError struct{ error }

func say(msg string) error { return userError{errors.New(msg)} }

// serveJSON turns a function's result, or its error, into a JSON response.
func serveJSON(fn apiFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		out, err := fn(r)
		status := http.StatusOK
		var ue userError
		switch {
		case errors.As(err, &ue):
			status, out = http.StatusUnprocessableEntity, map[string]string{"error": err.Error()}
		case errors.Is(err, sql.ErrNoRows):
			status, out = http.StatusNotFound, map[string]string{"error": "That no longer exists"}
		case err != nil:
			slog.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
			status, out = http.StatusInternalServerError, map[string]string{"error": "Something broke on the server"}
		case out == nil:
			out = map[string]bool{"ok": true}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(out)
	}
}

func forbidden(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	io.WriteString(w, `{"error":"You can't do that here"}`)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return say("that request isn't valid JSON")
	}
	return nil
}

// secure adds headers that limit what a page can do, should anything slip
// through sanitizing.
func secure(next http.Handler) http.Handler {
	const csp = "default-src 'self'; img-src * data:; media-src *; frame-src https://www.youtube-nocookie.com; " +
		"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		next.ServeHTTP(w, r)
	})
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
	who := viewer.ID(r.Context())
	if who == viewer.Owner {
		return nil
	}
	pace.Lock()
	defer pace.Unlock()
	if now := time.Now().Unix() / 60; now != pace.minute {
		pace.minute = now
		clear(pace.counts)
	}
	key := what + " " + strconv.FormatInt(who, 10)
	if pace.counts[key]++; pace.counts[key] > perMinute {
		return say("that's a lot at once. Try again in a minute")
	}
	return nil
}
