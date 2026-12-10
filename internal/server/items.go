package server

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/natejsimonsen/dayline/internal/ai"
	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/natejsimonsen/dayline/internal/viewer"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	articlesRead = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_articles_read_total", Help: "Articles opened or marked read one at a time.",
	})
	articlesLiked = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dayline_articles_liked_total", Help: "Articles liked.",
	})
)

func (s *Server) itemRoutes(r router) {
	r.api("GET /api/items", func(r *http.Request) (any, error) { return s.listItems(r, r.URL.Query().Get("view")) })

	r.api("GET /api/items/{id}", func(r *http.Request) (any, error) {
		it, err := s.Store.Item(r.Context(), pathID(r))
		it.LooksAI = it.LooksAI && viewer.IsOwner(r.Context())
		return it, err
	})

	r.api("POST /api/items/{id}/full", func(r *http.Request) (any, error) {
		if err := slowDown(r, "full", 30); err != nil {
			return nil, err
		}
		it, err := s.Store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		html, err := s.Feeds.FullText(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return map[string]string{"full": html}, nil
	})

	r.api("POST /api/items/state", func(r *http.Request) (any, error) {
		var in struct {
			IDs         []int64
			Read, Saved *bool
			Progress    *store.Progress
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if len(in.IDs) > 5000 {
			return nil, say("that's too many at once")
		}
		if err := s.Store.SetState(r.Context(), in.IDs, in.Read, in.Saved); err != nil {
			return nil, err
		}
		if in.Progress != nil && len(in.IDs) == 1 {
			if err := s.Store.SetProgress(r.Context(), in.IDs[0], *in.Progress); err != nil {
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

	r.api("POST /api/read-all", func(r *http.Request) (any, error) {
		var in struct{ Feed, UpToID, Since int64 }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ids, err := s.Store.MarkAllRead(r.Context(), in.Feed, in.UpToID, in.Since)
		return map[string]any{"ids": ids}, err
	})

	r.api("GET /api/groups", func(r *http.Request) (any, error) { return s.listGroups(r) })
}

type itemPage struct {
	Items    []store.Item `json:"items"`
	NewestID int64        `json:"newestId"`
	More     bool         `json:"more"`
}

func (s *Server) listItems(r *http.Request, view string) (itemPage, error) {
	q := r.URL.Query()
	num := func(key string) int64 { n, _ := strconv.ParseInt(q.Get(key), 10, 64); return n }
	newest, err := s.Store.NewestID(r.Context())
	if err != nil {
		return itemPage{}, err
	}
	items, err := s.Store.Items(r.Context(), store.ItemQuery{
		View: view, FeedID: num("feed"), Search: q.Get("q"), Since: num("since"), Group: q.Get("group"),
		BeforeTime: num("beforeTime"), BeforeID: num("beforeId"), Limit: pageSize,
	})
	for i := range items {
		// The AI label is a guess about someone's writing, so only the owner sees it.
		items[i].LooksAI = items[i].LooksAI && viewer.IsOwner(r.Context())
	}
	more := len(items) == pageSize && view != "read" && view != "reading" // these aren't in date order, so there's no next page
	return itemPage{items, newest, more}, err
}

// listGroups returns the groups that have something in them.
func (s *Server) listGroups(r *http.Request) ([]ai.Group, error) {
	sizes, err := s.Store.GroupSizes(r.Context())
	out := []ai.Group{}
	for _, g := range ai.Groups {
		if sizes[g.ID] > 0 {
			out = append(out, g)
		}
	}
	return out, err
}

func (s *Server) feedRoutes(r router) {
	r.api("GET /api/feeds", func(r *http.Request) (any, error) { return s.Store.Feeds(r.Context()) })

	// For dashboards such as Homepage.
	r.owner("GET /api/stats", func(r *http.Request) (any, error) { return s.Store.Stats(r.Context()) })

	// Body: links or OPML, as plain text.
	r.api("POST /api/feeds", func(r *http.Request) (any, error) {
		if err := slowDown(r, "feeds", 10); err != nil {
			return nil, err
		}
		if !viewer.IsOwner(r.Context()) {
			r.Body = http.MaxBytesReader(nil, r.Body, 512<<10)
		}
		text, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, say("that file is too large")
		}
		results, err := s.Feeds.Add(r.Context(), string(text))
		if err != nil {
			return nil, userError{err}
		}
		s.Audio.Wake()
		return results, nil
	})

	r.api("PATCH /api/feeds/{id}", func(r *http.Request) (any, error) {
		var in struct{ Title string }
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if in.Title = strings.TrimSpace(in.Title); in.Title == "" {
			return nil, say("a feed needs a name")
		}
		if len([]rune(in.Title)) > 200 {
			return nil, say("that name is too long")
		}
		return nil, s.Store.RenameFeed(r.Context(), pathID(r), in.Title)
	})

	r.api("DELETE /api/feeds/{id}", func(r *http.Request) (any, error) { return nil, s.Store.DeleteFeed(r.Context(), pathID(r)) })

	r.owner("POST /api/refresh", func(r *http.Request) (any, error) {
		added := s.Feeds.RefreshAll(r.Context())
		s.Audio.Wake()
		return map[string]int{"added": added}, nil
	})

	r.mux.HandleFunc("GET /feeds.opml", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.Store.Feeds(r.Context())
		if err != nil {
			http.Error(w, "Something broke on the server", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/x-opml")
		w.Header().Set("Content-Disposition", `attachment; filename="dayline-feeds.opml"`)
		feeds.WriteOPML(w, list)
	})
}

func (s *Server) aiRoutes(r router) {
	r.owner("POST /api/items/{id}/writer", func(r *http.Request) (any, error) {
		it, err := s.Store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		w, err := s.AI.Writer(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return w, nil
	})

	r.owner("POST /api/items/{id}/ai-check", func(r *http.Request) (any, error) {
		it, err := s.Store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		c, err := s.AI.Check(r.Context(), it)
		if err != nil {
			return nil, userError{err}
		}
		return c, nil
	})

	// Starts work in the background that would otherwise wait for the night:
	// curl -X POST localhost:8090/api/groups?limit=50
	// curl -X POST localhost:8090/api/nightly?limit=5
	later := func(work func(ctx context.Context, limit int)) apiFunc {
		return func(r *http.Request) (any, error) {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Hour)
			go func() {
				defer cancel()
				work(telemetry.Untraced(ctx), limit)
			}()
			return nil, nil
		}
	}
	r.owner("POST /api/groups", later(s.Nightly.SortIntoGroups))
	r.owner("POST /api/nightly", later(s.Nightly.Check))
}
