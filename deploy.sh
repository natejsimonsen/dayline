#!/bin/sh
# Test, copy to the server, rebuild the container there, and wait until healthy.
# The server's address goes in .deploy.env (see .deploy.env.example).
set -eu
cd "$(dirname "$0")"
. ./.deploy.env
: "${HOST:?set HOST in .deploy.env}"

go test ./...
rsync -az --delete --exclude .git --exclude .deploy.env --exclude '*.db*' ./ "$HOST:dayline/"
# shellcheck disable=SC2029
ssh "$HOST" "cd dayline && VERSION='$(git rev-parse --short HEAD)' OTEL_EXPORTER_OTLP_ENDPOINT='${OTEL_EXPORTER_OTLP_ENDPOINT:-}' OLLAMA_URL='${OLLAMA_URL:-}' OWNER_NAME='${OWNER_NAME:-}' OWNER_LOGIN='${OWNER_LOGIN:-}' PUBLIC_URL='${PUBLIC_URL:-}' docker compose up -d --build --wait && sudo -n tailscale ${TAILSCALE_MODE:-serve} --bg --https=${TAILSCALE_PORT:-8443} http://127.0.0.1:8092"
