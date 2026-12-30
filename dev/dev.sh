#!/usr/bin/env bash
# Local dev stack: fake OIDC issuer + image bucket + quizzotic server, seeded
# with test data.
# Usage: dev/dev.sh [all|issuer|bucket|server|reset]   (run from the repo root; see
# the `dev*` tasks in mise.toml). DEV ONLY: nothing here is for production.
#
# Environment:
#   QUIZZOTIC_DEV_PORT         server port (default 8089)
#   QUIZZOTIC_DEV_OTEL         when non-empty, export traces to the local stack
#                              from `mise run dev-otel` (OTLP HTTP on :4318)
#   QUIZZOTIC_DEV_ISSUER_PORT  fake issuer port (default 8099); the database is
#                              .dev/quizzotic-<issuer port>.db
#   QUIZZOTIC_DEV_ISSUER       which fake issuer: auto (default: docker when it
#                              is installed and running, else go), docker or go
#   QUIZZOTIC_DEV_BUCKET_PORT  image bucket port (default 8098)
#   QUIZZOTIC_DEV_BUCKET       which bucket: auto (default: docker when it is
#                              installed and running, else go), docker (Garage)
#                              or go (the stand-in, tools/devbucket)
# The issuer URL is http://localhost:<port>/dev either way. "docker" runs
# navikt/mock-oauth2-server (config in dev/mock-oauth2.json); "go" runs the
# stdlib-only tools/devissuer, which needs nothing but Go. Both sign in the
# same fixed user (dev@example.com) with aud and azp set to the client ID.
set -euo pipefail
cd "$(dirname "$0")/.."

PORT="${QUIZZOTIC_DEV_PORT:-8089}"
ISSUER_PORT="${QUIZZOTIC_DEV_ISSUER_PORT:-8099}"
BUCKET_PORT="${QUIZZOTIC_DEV_BUCKET_PORT:-8098}"
STATE=.dev
CONFIG=dev/quizzotic.dev.yaml
ISSUER_CONTAINER="quizzotic-dev-issuer-${ISSUER_PORT}"
# Pinned by tag and digest.
ISSUER_IMAGE="ghcr.io/navikt/mock-oauth2-server:2.1.10@sha256:65d4ed47ce094cc3849e41e03499bfb32372d69c726ec22b3d5a19eba9bc787e"

BUCKET_CONTAINER="quizzotic-dev-bucket-${BUCKET_PORT}"
# Pinned by tag and digest; the same image as deploy/docker-compose.yaml.
BUCKET_IMAGE="dxflrs/garage:v2.6.0@sha256:4b5a318fc9fe2fbec5d3af590eeafe05d83492e6411266fa0b9e215c20264013"
# Fake credentials, matching dev/quizzotic.dev.yaml.
BUCKET_NAME=quizzotic-dev
BUCKET_KEY_ID=GK00000000000000000000000000000000
BUCKET_SECRET=0000000000000000000000000000000000000000000000000000000000000000

mkdir -p "$STATE/bin"

# Opt-in trace export to `mise run dev-otel`; explicit OTEL_* values win.
if [ -n "${QUIZZOTIC_DEV_OTEL:-}" ]; then
	export OTEL_EXPORTER_OTLP_ENDPOINT="${OTEL_EXPORTER_OTLP_ENDPOINT:-http://localhost:4318}"
	export OTEL_EXPORTER_OTLP_PROTOCOL="${OTEL_EXPORTER_OTLP_PROTOCOL:-http/protobuf}"
	export OTEL_SERVICE_NAME="${OTEL_SERVICE_NAME:-quizzotic-dev}"
fi

# Port overrides for the committed dev config (env beats the file).
export QUIZZOTIC_SERVER_LISTEN="127.0.0.1:${PORT}"
export QUIZZOTIC_SERVER_PUBLIC_URL="http://localhost:${PORT}"
export QUIZZOTIC_AUTH_ISSUERS_0_ISSUER="http://localhost:${ISSUER_PORT}/dev"
# A user is keyed by (issuer, subject) and the issuer URL carries the port, so
# a database signed into under another issuer port would hold a second user and
# `admin seed` ("the only user") would refuse. Keep one database per issuer
# port: changing the port starts a fresh, correctly seeded database.
DB="$STATE/quizzotic-${ISSUER_PORT}.db"
export QUIZZOTIC_STORAGE_URL="sqlite://${DB}"
export QUIZZOTIC_IMAGES_ENDPOINT="http://127.0.0.1:${BUCKET_PORT}"
wait_for() { # url
	for _ in $(seq 1 100); do
		curl -fsS -o /dev/null "$1" 2>/dev/null && return 0
		sleep 0.2
	done
	echo "dev: timed out waiting for $1" >&2
	return 1
}

build() {
	go build -o "$STATE/bin/quizzotic" ./cmd/quizzotic
}

ISSUER_KIND="${QUIZZOTIC_DEV_ISSUER:-auto}"
if [ "$ISSUER_KIND" = auto ]; then
	if command -v docker >/dev/null && docker info >/dev/null 2>&1; then
		ISSUER_KIND=docker
	else
		ISSUER_KIND=go
	fi
fi
case "$ISSUER_KIND" in
docker | go) ;;
*)
	echo "dev: QUIZZOTIC_DEV_ISSUER must be auto, docker or go (got $ISSUER_KIND)" >&2
	exit 2
	;;
esac

BUCKET_KIND="${QUIZZOTIC_DEV_BUCKET:-auto}"
if [ "$BUCKET_KIND" = auto ]; then
	if command -v docker >/dev/null && docker info >/dev/null 2>&1; then
		BUCKET_KIND=docker
	else
		BUCKET_KIND=go
	fi
fi
case "$BUCKET_KIND" in
docker | go) ;;
*)
	echo "dev: QUIZZOTIC_DEV_BUCKET must be auto, docker or go (got $BUCKET_KIND)" >&2
	exit 2
	;;
esac

run_bucket() {
	if [ "$BUCKET_KIND" = go ]; then
		go build -o "$STATE/bin/devbucket" ./tools/devbucket
		DEVBUCKET_ACCESS_KEY_ID="$BUCKET_KEY_ID" DEVBUCKET_SECRET_ACCESS_KEY="$BUCKET_SECRET" \
			exec "$STATE/bin/devbucket" -listen "127.0.0.1:${BUCKET_PORT}" \
			-dir "$STATE/bucket" -bucket "$BUCKET_NAME" -region garage
	fi
	command -v docker >/dev/null || { echo "dev: Docker is required for QUIZZOTIC_DEV_BUCKET=docker" >&2; exit 1; }
	docker rm -f "$BUCKET_CONTAINER" >/dev/null 2>&1 || true
	mkdir -p "$STATE/garage"
	# As the current user, so that dev-reset can delete the files.
	GARAGE_RPC_SECRET="$BUCKET_SECRET" GARAGE_DEFAULT_ACCESS_KEY="$BUCKET_KEY_ID" \
		GARAGE_DEFAULT_SECRET_KEY="$BUCKET_SECRET" GARAGE_DEFAULT_BUCKET="$BUCKET_NAME" \
		exec docker run --rm --init --name "$BUCKET_CONTAINER" --user "$(id -u):$(id -g)" \
		-p "127.0.0.1:${BUCKET_PORT}:3900" \
		-e GARAGE_RPC_SECRET -e GARAGE_DEFAULT_ACCESS_KEY -e GARAGE_DEFAULT_SECRET_KEY -e GARAGE_DEFAULT_BUCKET \
		-v "$PWD/deploy/garage.toml:/etc/garage.toml:ro" \
		-v "$PWD/$STATE/garage:/var/lib/garage" \
		"$BUCKET_IMAGE" /garage server --single-node --default-bucket
}
stop_bucket() {
	[ "$BUCKET_KIND" = docker ] || return 0
	docker rm -f "$BUCKET_CONTAINER" >/dev/null 2>&1 || true
}
# The bucket refuses an unsigned request, so any answer means it is up.
wait_for_bucket() {
	for _ in $(seq 1 300); do
		curl -sS -o /dev/null "http://127.0.0.1:${BUCKET_PORT}/" 2>/dev/null && return 0
		sleep 0.2
	done
	echo "dev: timed out waiting for the bucket" >&2
	return 1
}

run_issuer() {
	if [ "$ISSUER_KIND" = go ]; then
		go build -o "$STATE/bin/devissuer" ./tools/devissuer
		exec "$STATE/bin/devissuer" -listen "127.0.0.1:${ISSUER_PORT}" \
			-issuer "http://localhost:${ISSUER_PORT}/dev"
	fi
	command -v docker >/dev/null || { echo "dev: Docker is required for QUIZZOTIC_DEV_ISSUER=docker" >&2; exit 1; }
	docker rm -f "$ISSUER_CONTAINER" >/dev/null 2>&1 || true
	exec docker run --rm --init --name "$ISSUER_CONTAINER" \
		-p "127.0.0.1:${ISSUER_PORT}:8080" \
		-e SERVER_PORT=8080 -e JSON_CONFIG_PATH=/config/config.json \
		-v "$PWD/dev/mock-oauth2.json:/config/config.json:ro" \
		"$ISSUER_IMAGE"
}
stop_issuer() {
	[ "$ISSUER_KIND" = docker ] || return 0
	docker rm -f "$ISSUER_CONTAINER" >/dev/null 2>&1 || true
}
run_server() { exec "$STATE/bin/quizzotic" serve --config "$CONFIG"; }

# The first sign-in creates the user; seed files need a user to own them, so
# sign in once with curl (as the browser would), then apply the seeds.
bootstrap() {
	local jar
	jar="$(mktemp)"
	curl -fsS -L -c "$jar" -b "$jar" -o /dev/null "http://localhost:${PORT}/auth/login" ||
		echo "dev: bootstrap sign-in failed; sign in with a browser, then restart" >&2
	rm -f "$jar"
	for s in builtin:fsrs-basics builtin:art-architecture dev/seed.yaml; do
		"$STATE/bin/quizzotic" admin seed "$s" --config "$CONFIG" >/dev/null ||
			echo "dev: seeding $s failed" >&2
	done
}

case "${1:-all}" in
issuer)
	build
	run_issuer
	;;
bucket)
	run_bucket
	;;
server)
	build
	run_server
	;;
reset)
	rm -f "$STATE"/quizzotic*.db "$STATE"/quizzotic*.db-shm "$STATE"/quizzotic*.db-wal
	rm -rf "$STATE/bucket" "$STATE/garage"
	echo "dev: removed $STATE/quizzotic*.db and the bucket files"
	;;
all)
	build
	pids=()
	trap 'kill "${pids[@]}" 2>/dev/null || true; stop_issuer; stop_bucket; wait 2>/dev/null || true' EXIT
	trap 'exit 130' INT TERM
	(run_issuer) &
	pids+=($!)
	wait_for "http://localhost:${ISSUER_PORT}/dev/.well-known/openid-configuration"
	(run_bucket) &
	pids+=($!)
	wait_for_bucket
	(run_server) &
	pids+=($!)
	wait_for "http://localhost:${PORT}/healthz"
	bootstrap
	echo
	echo "dev: ready"
	echo "  web UI:  http://localhost:${PORT}/   (sign-in is automatic: fake issuer, user dev@example.com)"
	echo "  issuer:  http://localhost:${ISSUER_PORT}/dev/.well-known/openid-configuration (${ISSUER_KIND})"
	echo "  bucket:  http://127.0.0.1:${BUCKET_PORT} (${BUCKET_KIND})"
	echo "  state:   ${STATE}/ (reset with: mise run dev-reset)"
	wait "${pids[@]}"
	;;
*)
	echo "usage: $0 [all|issuer|bucket|server|reset]" >&2
	exit 2
	;;
esac
