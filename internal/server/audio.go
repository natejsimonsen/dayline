package server

import (
	"net/http"
	"os"
	"strconv"

	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

func (s *Server) audioRoutes(r router) {
	r.api("GET /api/items/{id}/audio", s.audioInfo)
	r.mux.HandleFunc("GET /api/items/{id}/audio.mp3", s.audioFile)

	// Asks for an older article to be read aloud; today's are done anyway.
	r.api("POST /api/items/{id}/audio", func(r *http.Request) (any, error) {
		if !s.Audio.On() {
			return nil, say("reading aloud isn't set up. Set TTS_URL to turn it on")
		}
		if err := slowDown(r, "audio", 10); err != nil {
			return nil, err
		}
		it, err := s.Store.Item(r.Context(), pathID(r))
		if err != nil {
			return nil, err
		}
		if it.Listen != "" {
			return map[string]string{"listen": it.Listen}, nil
		}
		ok, err := s.Audio.Want(r.Context(), it.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, say("lots of articles are waiting to be read aloud. Try again later")
		}
		return map[string]string{"listen": "making"}, nil
	})
}

// audioInfo says what's read when, so the interface can follow along.
func (s *Server) audioInfo(r *http.Request) (any, error) {
	if !s.Audio.On() {
		return nil, say("reading aloud isn't set up")
	}
	if _, err := s.Store.Item(r.Context(), pathID(r)); err != nil {
		return nil, err
	}
	a, err := s.Store.Audio(r.Context(), pathID(r))
	if err != nil {
		return nil, err
	}
	return struct {
		URL string `json:"url"`
		store.Audio
	}{"/api/items/" + strconv.FormatInt(a.ItemID, 10) + "/audio.mp3?v=" + strconv.FormatInt(a.At, 10), a}, nil
}

// audioFile sends the recording, in pieces if the player asks, so it can seek.
func (s *Server) audioFile(w http.ResponseWriter, r *http.Request) {
	if !s.Audio.On() {
		http.NotFound(w, r)
		return
	}
	id := pathID(r)
	if _, err := s.Store.Item(r.Context(), id); err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.Audio.Path(id))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "Something broke on the server", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	cache := "private, max-age=604800" // the address changes when the recording does
	if viewer.ID(r.Context()) == viewer.Stranger {
		cache = "public, max-age=604800"
	}
	w.Header().Set("Cache-Control", cache)
	http.ServeContent(w, r, "", info.ModTime(), f)
}
