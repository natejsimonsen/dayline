package main

import "net/http"

// FrontDoor is for the address Tailscale serves, which Tailscale Funnel can
// also open to the whole internet. People signed in to your tailnet get the
// full app; everyone else gets a view-only copy.
//
// Tailscale adds Tailscale-User-Login for tailnet users only, and removes it
// from anything a visitor sends. That holds only for requests that come through
// Tailscale, so this must never listen anywhere else can reach: compose.yaml
// publishes it on 127.0.0.1.
func FrontDoor(full, public http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Tailscale-User-Login") != "" && r.Header.Get("Tailscale-Funnel-Request") == "" {
			full.ServeHTTP(w, r)
			return
		}
		public.ServeHTTP(w, r)
	})
}

// PublicRoutes lists the only things a stranger can do: read. It hides what
// you've read, and the feeds' addresses, which can contain private keys.
func PublicRoutes(store *Store) http.Handler {
	mux := http.NewServeMux()
	serveWeb(mux)

	mux.HandleFunc("GET /api/feeds", serveJSON(func(r *http.Request) (any, error) {
		feeds, err := store.Feeds(r.Context())
		out := []Feed{}
		for _, f := range feeds {
			out = append(out, Feed{ID: f.ID, Title: f.Title})
		}
		return out, err
	}))

	mux.HandleFunc("GET /api/groups", serveJSON(func(r *http.Request) (any, error) { return listGroups(store, r) }))

	mux.HandleFunc("GET /api/items", serveJSON(func(r *http.Request) (any, error) {
		view := r.URL.Query().Get("view")
		if view != "saved" {
			view = "all"
		}
		page, err := listItems(store, r, view)
		for i := range page.Items {
			page.Items[i].Read, page.Items[i].Progress = false, nil
			page.Items[i].LooksAI = false // a guess; not something to say about people in public
		}
		return page, err
	}))

	mux.HandleFunc("GET /api/items/{id}", serveJSON(func(r *http.Request) (any, error) {
		it, err := store.Item(r.Context(), pathID(r))
		it.Read, it.LooksAI, it.Progress = false, false, nil
		return it, err
	}))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"This is a view-only copy"}`))
	})

	return observe("public", secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Dayline-Public", "1")   // tells web/app.js to hide the controls
		w.Header().Set("X-Robots-Tag", "noindex") // these are other people's articles
		mux.ServeHTTP(w, r)
	})))
}
