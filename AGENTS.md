# Dayline

A self-hosted feed reader. Go server, plain-JS interface, SQLite. See README.md for features and settings.

## Commands

    go run ./cmd/dayline          # http://localhost:8090, no login on this port
    go vet ./... && go test ./... # run both before every commit
    ./deploy.sh                   # tests, copies to the server, rebuilds (needs .deploy.env)

## Layout

- `cmd/dayline`: startup. All environment variables are read here and nowhere else.
- `internal/store`: every SQL query. Schema changes go at the end of `migrations` in `store.go`. Never edit a step that has shipped.
- `internal/server`: HTTP routes. Use `r.api` for the owner and friends, `r.owner` for the owner only. Strangers only reach `public.go`.
- `internal/viewer`: who a request is for. Queries take it from `ctx`.
- `internal/feeds`, `internal/ai`, `internal/audio`, `internal/auth`, `internal/telemetry`.
- `web/`: ES modules in `web/js`, with no build step. `web/web.go` embeds the files.

## Rules

- A new file type or folder in `web/` must be added to the `//go:embed` line in `web/web.go`. Each new module also goes in `FILES` in `web/sw.js`.
- `BLOCKS` in `web/js/place.js` and `blocks` in `internal/audio/segment.go` must list the same elements. Saved places, highlights and audio sync count paragraphs by them.
- Show errors to people with `say("...")`. Any other error is logged and reported as a server error.
- Feeds are fetched with the client in `feeds.New`, which refuses private addresses. Don't fetch user-supplied URLs any other way.
- Article HTML is sanitized on the server. In `web/`, never use `innerHTML` with anything else.
- Keep comments and docs short and plain.
