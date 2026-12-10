// Dayline is a small self-hosted feed reader.
//
//	main.go   startup and configuration
//	store.go  SQLite: every query lives here
//	feeds.go  fetching, parsing and discovering feeds
//	people.go friends: invitations, sign-in, comments and chat
//	login.go  signing in with Google or GitHub
//	public.go the view-only copy for people outside your tailnet
//	telemetry.go metrics, traces and logs
//	nightly.go checks new articles for AI writing while you sleep
//	groups.go the subjects articles are sorted into
//	ai.go     questions for a local AI model
//	api.go    HTTP routes
//	web/      the interface (plain HTML, CSS and JS, embedded in the binary)
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	addr := env("ADDR", ":8090")

	// The container image has no shell or curl, so the binary checks itself.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://127.0.0.1" + addr + "/healthz")
		if err != nil || res.StatusCode != http.StatusOK {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		return
	}

	interval, err := time.ParseDuration(env("REFRESH_EVERY", "30m"))
	if err != nil || interval < time.Minute {
		log.Fatal("REFRESH_EVERY must be a duration of at least 1m, such as 30m or 2h")
	}
	store, err := OpenStore(env("DB_PATH", "dayline.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()

	flush, err := startTelemetry(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		wait, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		flush(wait)
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	feeds := NewFeeds(store, os.Getenv("ALLOW_PRIVATE_FEEDS") == "1")
	ai := NewAI(store, feeds, os.Getenv("OLLAMA_URL"), env("OLLAMA_MODEL", "gemma4:12b"))
	nightly := &Nightly{store: store, feeds: feeds, ai: ai}
	go func() {
		for {
			feeds.RefreshAll(ctx)
			go nightly.SortIntoGroups(as(ctx, ownerID), 20) // new arrivals; the rest wait for night
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()

	if at := os.Getenv("NIGHTLY_AT"); at != "" && ai.url != "" {
		if err := nightly.Run(as(ctx, ownerID), at, 4*time.Hour); err != nil {
			log.Fatal(err)
		}
	}

	if name := os.Getenv("OWNER_NAME"); name != "" {
		if err := store.Rename(ctx, ownerID, name); err != nil {
			log.Fatal(err)
		}
	}
	login, err := NewLogin(ctx, store)
	if err != nil {
		log.Fatal(err)
	}
	app := Routes(store, feeds, ai, nightly, login)
	srv := &http.Server{Addr: addr, Handler: AsOwner(app), ReadHeaderTimeout: 10 * time.Second}
	if door := os.Getenv("FRONT_DOOR_ADDR"); door != "" { // see public.go
		front := &http.Server{Addr: door, Handler: FrontDoor(store, app, PublicRoutes(store, login), os.Getenv("OWNER_LOGIN")), ReadHeaderTimeout: 10 * time.Second}
		defer front.Close()
		go func() {
			if err := front.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				log.Fatal(err)
			}
		}()
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	slog.Info("started", "address", addr, "refresh_every", interval.String(), "version", version)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
