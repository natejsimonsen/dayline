package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFiles embed.FS

const pageSize = 60

// userError is a failure worth showing to the person, as opposed to a bug.
type userError struct{ error }

// Routes is the full app, for whoever the request's context says is viewing (see as).
func Routes(store *Store, feeds *Feeds, ai *AI, nightly *Nightly, login *Login) http.Handler {
	mux := http.NewServeMux()

	// api is open to the owner and friends. ownerAPI is only for the owner.
	api := func(pattern string, fn apiFunc) { mux.HandleFunc(pattern, serveJSON(fn)) }
	ownerOnly := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if viewer(r.Context()) != ownerID {
				forbidden(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	ownerAPI := func(pattern string, fn apiFunc) { mux.Handle(pattern, ownerOnly(serveJSON(fn))) }
	peopleRoutes(mux, store, login, api, ownerAPI)

	api("GET /api/feeds", func(r *http.Request) (any, error) { return store.Feeds(r.Context()) })

	// For dashboards such as Homepage.
	ownerAPI("GET /api/stats", func(r *http.Request) (any, error) { return store.Stats(r.Context()) })

	// Body: links or OPML, as plain text.
	api("POST /api/feeds", func(r *http.Request) (any, error) {
		if err := slowDown(r, "feeds", 10); err != nil {
			return nil, err
		}
		if viewer(r.Context()) != ownerID {
			r.Body = http.MaxBytesReader(nil, r.Body, 512<<10)
		}
		text, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, userError{errors.New("that file is too large")}
		}
		results, err := feeds.Add(r.Context(), string(text))
		if err != nil {
			return nil, userError{err}
		}
		return results, nil
	})

	api("PATCH /api/feeds/{id}", func(r *http.Request) (any, error) {
		var in struct{ Title string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Title = strings.TrimSpace(in.Title); in.Title == "" {
			return nil, userError{errors.New("a feed needs a name")}
		}
		return nil, store.RenameFeed(r.Context(), pathID(r), in.Title)
	})

	api("DELETE /api/feeds/{id}", func(r *http.Request) (any, error) { return nil, store.DeleteFeed(r.Context(), pathID(r)) })

	api("GET /api/items", func(r *http.Request) (any, error) { return listItems(store, r, r.URL.Query().Get("view")) })

	api("GET /api/items/{id}", func(r *http.Request) (any, error) {
		it, err := store.Item(r.Context(), pathID(r))
		it.LooksAI = it.LooksAI && viewer(r.Context()) == ownerID
		return it, err
	})

	api("POST /api/items/{id}/full", func(r *http.Request) (any, error) {
		if err := slowDown(r, "full", 30); err != nil {
			return nil, err
		}
		it, err := store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		html, err := feeds.FullText(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return map[string]string{"full": html}, nil
	})

	ownerAPI("POST /api/items/{id}/writer", func(r *http.Request) (any, error) {
		it, err := store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		w, err := ai.Writer(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return w, nil
	})

	ownerAPI("POST /api/items/{id}/ai-check", func(r *http.Request) (any, error) {
		it, err := store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		c, err := ai.Check(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return c, nil
	})

	api("POST /api/items/state", func(r *http.Request) (any, error) {
		var in struct {
			IDs         []int64
			Read, Saved *bool
			Progress    *Progress
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := store.SetState(r.Context(), in.IDs, in.Read, in.Saved); err != nil {
			return nil, err
		}
		if in.Progress != nil && len(in.IDs) == 1 {
			if err := store.SetProgress(r.Context(), in.IDs[0], *in.Progress); err != nil {
				return nil, err
			}
		}
		if in.Read != nil && *in.Read {
			articlesRead.Add(float64(len(in.IDs)))
		}
		if in.Saved != nil && *in.Saved {
			articlesLiked.Add(float64(len(in.IDs)))
		}
		return nil, nil
	})

	api("POST /api/read-all", func(r *http.Request) (any, error) {
		var in struct{ Feed, UpToID, Since int64 }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ids, err := store.MarkAllRead(r.Context(), in.Feed, in.UpToID, in.Since)
		return map[string]any{"ids": ids}, err
	})

	ownerAPI("POST /api/refresh", func(r *http.Request) (any, error) {
		return map[string]int{"added": feeds.RefreshAll(r.Context())}, nil
	})

	mux.HandleFunc("GET /feeds.opml", func(w http.ResponseWriter, r *http.Request) {
		list, err := store.Feeds(r.Context())
		if err != nil {
			http.Error(w, "Something broke on the server", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/x-opml")
		w.Header().Set("Content-Disposition", `attachment; filename="dayline-feeds.opml"`)
		writeOPML(w, list)
	})

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })

	api("GET /api/groups", func(r *http.Request) (any, error) { return listGroups(store, r) })

	// Sorts articles into groups now: curl -X POST localhost:8090/api/groups?limit=50
	ownerAPI("POST /api/groups", func(r *http.Request) (any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Hour)
		go func() {
			defer cancel()
			nightly.SortIntoGroups(untraced(ctx), limit)
		}()
		return nil, nil
	})

	// Starts the nightly check now: curl -X POST localhost:8090/api/nightly?limit=5
	ownerAPI("POST /api/nightly", func(r *http.Request) (any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Hour)
		go func() {
			defer cancel()
			nightly.Check(untraced(ctx), limit)
		}()
		return nil, nil
	})

	mux.Handle("GET /setup/github", ownerOnly(http.HandlerFunc(login.setUp)))

	api("POST /api/browser-error", browserError)
	mux.Handle("GET /metrics", ownerOnly(metricsHandler(store)))
	serveWeb(mux)

	// Refuse writes that other websites try to make through someone's browser.
	app := http.NewCrossOriginProtection().Handler(mux)
	return observe(secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if viewer(r.Context()) < ownerID { // nobody said who this is
			forbidden(w)
			return
		}
		app.ServeHTTP(w, r)
	})))
}

type apiFunc func(r *http.Request) (any, error)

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

// listGroups returns the groups that have something in them.
func listGroups(store *Store, r *http.Request) ([]Group, error) {
	sizes, err := store.GroupSizes(r.Context())
	out := []Group{}
	for _, g := range groups {
		if sizes[g.ID] > 0 {
			out = append(out, g)
		}
	}
	return out, err
}

type itemPage struct {
	Items    []Item `json:"items"`
	NewestID int64  `json:"newestId"`
	More     bool   `json:"more"`
}

func listItems(store *Store, r *http.Request, view string) (itemPage, error) {
	q := r.URL.Query()
	num := func(key string) int64 { n, _ := strconv.ParseInt(q.Get(key), 10, 64); return n }
	newest, err := store.NewestID(r.Context())
	if err != nil {
		return itemPage{}, err
	}
	items, err := store.Items(r.Context(), ItemQuery{
		View: view, FeedID: num("feed"), Search: q.Get("q"), Since: num("since"), Group: q.Get("group"),
		BeforeTime: num("beforeTime"), BeforeID: num("beforeId"), Limit: pageSize,
	})
	for i := range items {
		// The AI label is a guess about someone's writing, so only the owner sees it.
		items[i].LooksAI = items[i].LooksAI && viewer(r.Context()) == ownerID
	}
	more := len(items) == pageSize && view != "read" && view != "reading" // these aren't in date order, so there's no next page
	return itemPage{items, newest, more}, err
}

// serveWeb adds the interface: everything in web/.
func serveWeb(mux *http.ServeMux) {
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	static := http.FileServerFS(web)

	// The service worker carries a fingerprint of web/, so a deploy updates the
	// installed app.
	worker, err := fs.ReadFile(web, "sw.js")
	if err != nil {
		panic(err)
	}
	worker = bytes.ReplaceAll(worker, []byte("__VERSION__"), []byte(fingerprint(web)))
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(worker)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		cache := "no-cache"
		if strings.HasPrefix(r.URL.Path, "/fonts/") {
			cache = "public, max-age=31536000, immutable"
		}
		w.Header().Set("Cache-Control", cache)
		static.ServeHTTP(w, r)
	})
}

func fingerprint(files fs.FS) string {
	hash := sha256.New()
	fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, path)
		fmt.Fprintln(hash, path)
		hash.Write(data)
		return err
	})
	return fmt.Sprintf("%x", hash.Sum(nil))[:12]
}

func secure(next http.Handler) http.Handler {
	const csp = "default-src 'self'; img-src * data:; media-src *; frame-src https://www.youtube-nocookie.com; " +
		"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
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
		return userError{errors.New("that request isn't valid JSON")}
	}
	return nil
}
