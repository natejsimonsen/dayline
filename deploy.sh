#!/bin/sh
# Test, copy to the server, rebuild the container there, and wait until healthy.
# The server's address and settings go in .deploy.env (see .deploy.env.example).
set -eu
cd "$(dirname "$0")"
. ./.deploy.env
: "${HOST:?set HOST in .deploy.env}"

go test ./...
rsync -az --delete --exclude .git --exclude .env --exclude .deploy.env --exclude '*.db*' ./ "$HOST:dayline/"

# Settings, some secret, go to a file only you can read. Compose reads it.
VERSION=$(git rev-parse --short HEAD)
for name in VERSION OTEL_EXPORTER_OTLP_ENDPOINT OLLAMA_URL OWNER_NAME OWNER_LOGIN PUBLIC_URL GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET TTS_URL TTS_VOICE TTS_API_KEY; do
	eval "value=\${$name:-}"
	printf '%s=%s\n' "$name" "$value"
done | ssh "$HOST" 'umask 077; cat > dayline/.env; chmod 600 dayline/.env'

# shellcheck disable=SC2029
ssh "$HOST" "cd dayline && docker compose up -d --build --wait && sudo -n tailscale ${TAILSCALE_MODE:-serve} --bg --https=${TAILSCALE_PORT:-8443} http://127.0.0.1:8092"
