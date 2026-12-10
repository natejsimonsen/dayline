# Dayline

A minimal feed reader you host yourself. Articles run down one list beside a
strip of sky: each is colored by the hour it was published, and fades once read.

Add feeds by pasting links (to sites or feeds), or by uploading an OPML or text
file. Press `?` for the keyboard shortcuts.

## Run it

    go run ./cmd/dayline       # http://localhost:8090
    docker compose up -d       # the same, in a container, with a voice for reading aloud

| Variable | Default | |
|---|---|---|
| `ADDR` | `:8090` | Address to listen on |
| `DB_PATH` | `dayline.db` | SQLite file (`/data/dayline.db` in the container) |
| `REFRESH_EVERY` | `30m` | How often to check feeds |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | off | Where to send traces, such as `http://localhost:4318` |
| `OLLAMA_URL` | off | [Ollama](https://ollama.com) address, for the About panel |
| `NIGHTLY_AT` | off | When to check new articles for AI writing, such as `02:00` |
| `OLLAMA_MODEL` | `gemma4:12b` | Which model to ask |
| `ALLOW_PRIVATE_FEEDS` | off | `1` allows feeds hosted on your own network |
| `TTS_URL` | off | A `/v1/audio/speech` API that reads articles aloud. `compose.yaml` runs [Kokoro](https://github.com/remsky/Kokoro-FastAPI) for this |
| `TTS_VOICE` | `af_heart` | Which voice |
| `TTS_API_KEY` | none | Only for a hosted voice, such as OpenAI's |
| `KEEP_AUDIO_DAYS` | `14` | Recordings nobody has touched for this long are deleted |

## Deploy

Copy `.deploy.env.example` to `.deploy.env`, set your server, then:

    ./deploy.sh

It tests, copies the code over SSH, rebuilds the container and serves it over
HTTPS on your tailnet. The server needs Docker Compose, Tailscale and
passwordless sudo (for `tailscale serve`).

To let anyone view your reader, add `TAILSCALE_MODE=funnel` to `.deploy.env`. The same
address then works from anywhere through Tailscale Funnel: people on your tailnet get the
full app, and everyone else gets a view-only copy (`internal/server/public.go`).

## Listen

Every article published today is read aloud in the background, one at a time, as it
arrives. Older ones get a "Make audio" button. Press Listen (`l`) in an article: the page
follows the voice, scrolling moves the voice, and your place is saved either way, on every
device. `5` lists everything that's ready to hear. On the Beelink's CPU, making the audio
takes about as long as listening to it.

### Friends

Open Friends (`p`), type a name, and send the link. It works once, within a week, and signs
that browser in. Friends get their own feeds, favorites and reading place. Select text in
an article to comment on it, or comment at the end; replies and others' comments land in
the Inbox (`n`). There is no general chat. This needs `TAILSCALE_MODE=funnel`, `PUBLIC_URL` (the
address above) and `OWNER_LOGIN` (your Tailscale login) in `.deploy.env`.

To have friends sign in with GitHub, press "Let friends sign in with GitHub" in Friends.

For Google, create an OAuth client (Web application) at
[console.cloud.google.com](https://console.cloud.google.com/auth/clients) with the redirect
address `<PUBLIC_URL>/auth/google/callback`, and put its ID and secret in `.deploy.env`.

With either, friends still need an invitation the first time, and your own account gets
full control without Tailscale.

**Your own network has no login.** Anyone on your LAN or tailnet can use it, so don't forward
port 8090 to the internet. To limit it to Tailscale, change that port in
`compose.yaml` to `127.0.0.1:8090:8090`.

## Homepage

`GET /api/stats` returns `{"feeds", "unread", "favorites"}` and
`GET /api/items?view=saved` lists favorites, for a [Homepage](https://gethomepage.dev)
`customapi` widget.

## Install it as an app

Open the HTTPS address and choose Install (Android and desktop Chrome) or
Share, then Add to Home Screen (iPhone). It keeps recent articles for reading
offline; likes and reads made offline are sent later. Browsers only allow this over HTTPS.

## Maintain

There is no frontend build step: edit `web/` and restart.

| Where | What's in it |
|---|---|
| `cmd/dayline` | Startup and configuration |
| `internal/store` | Database schema, upgrades and every query |
| `internal/feeds` | Fetching, parsing, finding feeds, OPML |
| `internal/ai` | The About panel, the nightly AI-writing check, and groups (`groups.go`: edit the list to change them) |
| `internal/audio` | Reading aloud: what's said, the voice, joining the pieces |
| `internal/auth` | Invitations, sessions, Google and GitHub |
| `internal/server` | HTTP routes, and the view-only copy for people outside your tailnet |
| `internal/telemetry` | Metrics (`/metrics`), traces and logs |
| `web/js` | The interface, one module per part. The sky colors are in `sky.js` |
| `web/sw.js` | Offline support |
| `web/app.css` | Styles. Theme colors are at the top |

Test with `go test ./...`.

Update dependencies: `go get -u . && go mod tidy && go test ./...`

Back up the database (from the server; stops it for a moment so the copy is clean):

    docker compose stop
    docker cp dayline:/data - > dayline-backup.tar
    docker compose start

Articles are kept forever. Once nobody follows a feed its articles are deleted, saved ones
included, unless people have commented on them. Recordings are in `/data/audio`.

## Font

[Figtree](https://github.com/erikdkennedy/figtree), under the SIL Open Font License.
