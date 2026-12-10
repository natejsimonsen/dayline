// Dayline is a small self-hosted feed reader.
//
//	cmd/dayline         startup and configuration (this file)
//	internal/store      SQLite: every query lives here
//	internal/feeds      fetching, parsing and discovering feeds
//	internal/ai         questions for a local AI model, and the nightly jobs
//	internal/audio      reading articles aloud
//	internal/auth       invitations, sessions, Google and GitHub
//	internal/server     HTTP routes, and the view-only copy for strangers
//	internal/telemetry  metrics, traces and logs
//	internal/viewer     who a request is for
//	web/                the interface (plain HTML, CSS and JS, embedded in the binary)
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // the container has no time zones of its own

	"github.com/natejsimonsen/dayline/internal/ai"
	"github.com/natejsimonsen/dayline/internal/audio"
	"github.com/natejsimonsen/dayline/internal/auth"
	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/server"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/telemetry"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

// config is everything Dayline reads from its environment. See README.md.
type config struct {
	addr, frontDoorAddr string
	dbPath, audioDir    string
	refreshEvery        time.Duration
	allowPrivate        bool
	ollamaURL, model    string
	nightlyAt           string
	ownerName           string
	ownerLogin          string
	publicURL           string
	googleID, googleKey string
	ttsURL, ttsKey      string
	ttsModel, ttsVoice  string
	keepAudio           time.Duration
}

func loadConfig() (config, error) {
	env := os.Getenv
	c := config{
		addr: cmp.Or(env("ADDR"), ":8090"), frontDoorAddr: env("FRONT_DOOR_ADDR"),
		dbPath: cmp.Or(env("DB_PATH"), "dayline.db"), allowPrivate: env("ALLOW_PRIVATE_FEEDS") == "1",
		ollamaURL: env("OLLAMA_URL"), model: cmp.Or(env("OLLAMA_MODEL"), "gemma4:12b"), nightlyAt: env("NIGHTLY_AT"),
		ownerName: env("OWNER_NAME"), ownerLogin: env("OWNER_LOGIN"), publicURL: env("PUBLIC_URL"),
		googleID: env("GOOGLE_CLIENT_ID"), googleKey: env("GOOGLE_CLIENT_SECRET"),
		ttsURL: env("TTS_URL"), ttsKey: env("TTS_API_KEY"),
		ttsModel: cmp.Or(env("TTS_MODEL"), "kokoro"), ttsVoice: cmp.Or(env("TTS_VOICE"), "af_heart"),
	}
	if c.ttsURL == "off" {
		c.ttsURL = ""
	}
	c.audioDir = cmp.Or(env("AUDIO_DIR"), filepath.Join(filepath.Dir(c.dbPath), "audio"))
	var err error
	if c.refreshEvery, err = time.ParseDuration(cmp.Or(env("REFRESH_EVERY"), "30m")); err != nil || c.refreshEvery < time.Minute {
		return c, errors.New("REFRESH_EVERY must be a duration of at least 1m, such as 30m or 2h")
	}
	days, err := strconv.Atoi(cmp.Or(env("KEEP_AUDIO_DAYS"), "14"))
	if err != nil || days < 1 {
		return c, errors.New("KEEP_AUDIO_DAYS must be a whole number of days, such as 14")
	}
	c.keepAudio = time.Duration(days) * 24 * time.Hour
	return c, nil
}

func main() {
	// The container image has no shell or curl, so the binary checks itself.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(cmp.Or(os.Getenv("ADDR"), ":8090")))
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func healthcheck(addr string) int {
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://127.0.0.1" + addr + "/healthz")
	if err == nil {
		res.Body.Close()
	}
	if err != nil || res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	return 0
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	flush, err := telemetry.Start(context.Background())
	if err != nil {
		return err
	}
	defer func() {
		wait, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		flush(wait)
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	owner := viewer.As(ctx, viewer.Owner)

	if cfg.ownerName != "" {
		if err := db.Rename(ctx, viewer.Owner, cfg.ownerName); err != nil {
			return err
		}
	}
	fetch := feeds.New(db, cfg.allowPrivate)
	model := ai.New(db, fetch, cfg.ollamaURL, cfg.model)
	nightly := ai.NewNightly(db, fetch, model)
	maker, err := audio.NewMaker(db, fetch, audio.NewTTS(cfg.ttsURL, cfg.ttsKey, cfg.ttsModel, cfg.ttsVoice), cfg.audioDir, cfg.keepAudio)
	if err != nil {
		return err
	}
	login, err := auth.NewLogin(ctx, db, auth.Config{
		Address: cfg.publicURL, OwnerEmail: cfg.ownerLogin, GoogleClientID: cfg.googleID, GoogleSecret: cfg.googleKey,
	})
	if err != nil {
		return err
	}

	// Background work: feeds, then whatever new articles need.
	go func() {
		for {
			fetch.RefreshAll(ctx)
			maker.Wake()
			go nightly.SortIntoGroups(owner, 20) // new arrivals; the rest wait for night
			if err := db.Tidy(ctx); err != nil && ctx.Err() == nil {
				slog.Error("tidying sessions", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(cfg.refreshEvery):
			}
		}
	}()
	if maker.On() {
		go maker.Run(ctx)
	}
	if cfg.nightlyAt != "" && model.On() {
		if err := nightly.Run(owner, cfg.nightlyAt, 4*time.Hour); err != nil {
			return err
		}
	}

	s := &server.Server{Store: db, Feeds: fetch, AI: model, Nightly: nightly, Login: login, Audio: maker, PublicURL: cfg.publicURL}
	app := s.Routes()
	servers := []*http.Server{newServer(cfg.addr, server.AsOwner(app))}
	if cfg.frontDoorAddr != "" { // see server.FrontDoor
		servers = append(servers, newServer(cfg.frontDoorAddr, server.FrontDoor(db, app, s.PublicRoutes(), cfg.ownerLogin)))
	}
	failed := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}
	slog.Info("started", "address", cfg.addr, "refresh_every", cfg.refreshEvery.String(), "version", telemetry.Version,
		"ai", model.On(), "read_aloud", maker.On())
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		srv.Shutdown(shut)
	}
	return err
}

// newServer has timeouts that keep slow or idle visitors from tying it up.
// There's no write timeout: recordings can take a while to download.
func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
}
