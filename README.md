# Dayline

A minimal feed reader you host yourself. Articles run down one list beside a
strip of sky: each is colored by the hour it was published, and fades once read.

Add feeds by pasting links (to sites or feeds), or by uploading an OPML or text
file. Press `?` for the keyboard shortcuts.

## Run it

    go run .                   # http://localhost:8090
    docker compose up -d       # the same, in a container

| Variable | Default | |
|---|---|---|
| `ADDR` | `:8090` | Address to listen on |
| `DB_PATH` | `dayline.db` | SQLite file (`/data/dayline.db` in the container) |
| `REFRESH_EVERY` | `30m` | How often to check feeds |
| `ALLOW_PRIVATE_FEEDS` | off | `1` allows feeds hosted on your own network |

## Deploy

Copy `.deploy.env.example` to `.deploy.env`, set your server, then:

    ./deploy.sh

It tests, copies the code over SSH, rebuilds the container and serves it over
HTTPS on your tailnet. The server needs Docker Compose, Tailscale and
passwordless sudo (for `tailscale serve`).

**There is no login.** Anyone on your LAN or tailnet can use it, so don't put it
on the public internet. To limit it to Tailscale, change the port in
`compose.yaml` to `127.0.0.1:8090:8090`.

## Homepage

`GET /api/stats` returns `{"feeds", "unread", "favorites"}` and
`GET /api/items?view=saved` lists favorites, for a [Homepage](https://gethomepage.dev)
`customapi` widget.

## Maintain

There is no frontend build step: edit `web/` and restart.

| File | What's in it |
|---|---|
| `main.go` | Startup and configuration |
| `store.go` | Database schema and every query |
| `feeds.go` | Fetching, parsing, finding feeds, OPML |
| `api.go` | HTTP routes |
| `web/app.js` | The interface. The sky colors are at the top |
| `web/app.css` | Styles. Theme colors are at the top |
| `dayline_test.go` | `go test ./...` |

Update dependencies: `go get -u . && go mod tidy && go test ./...`

Back up the database (from the server; stops it for a moment so the copy is clean):

    docker compose stop
    docker cp dayline:/data - > dayline-backup.tar
    docker compose start

Articles are kept forever. Removing a feed deletes its articles, saved ones included.

## Fonts

[Schibsted Grotesk](https://github.com/schibsted/schibsted-grotesk) for the interface,
[Bodoni Moda](https://github.com/indestructible-type/Bodoni) for article titles and
[Newsreader](https://github.com/productiontype/Newsreader) for reading. All are under the
SIL Open Font License.
