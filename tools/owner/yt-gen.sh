#!/usr/bin/env bash
# yt-gen.sh - run `make gen` for the owner clone inside containers (the host needs only Docker and venv-tools).
# Use it after every change to api/openapi.yaml or to the sqlc queries: generated files are never written by hand.
# It changes only generated files in the working tree; it does not commit or push.
# It prints one line before each step, so a slow step can be told from a stuck one. Go modules are taken from the
# offline cache volume `yt-deps` first (filled by infra/deps/warm.sh) and from the network only when missing there.
set -euo pipefail
W="$HOME/yourtrust-work"
R="${1:-$W/owner/repo}"                                    # the clone to generate in (default: the owner clone)
PY="$W/venv-tools/bin/python"
[ -x "$PY" ] || { echo "missing $PY (the venv used for make contract-check)"; exit 1; }
cd "$R"
mkdir -p "$W/.cache/go"                                    # Go module and build cache, kept between runs
T=$(mktemp -d)                                             # the OpenAPI 3.0 copy that oapi-codegen reads
echo "[1/4] $(date +%T) OpenAPI 3.1 -> 3.0 copy (a second)"
"$PY" server/tools/openapi30/downgrade.py api/openapi.yaml "$T/openapi30.yaml"
vol=(); proxy="https://proxy.golang.org,direct"
if docker volume inspect yt-deps >/dev/null 2>&1; then
  vol=(-v yt-deps:/deps:ro); proxy="file:///deps/mod/cache/download,$proxy"
fi
go_in() {                                                  # run one Go generator in the golang image
  docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e GOTOOLCHAIN=local -e GOFLAGS=-buildvcs=false \
    -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -e "GOPROXY=$proxy" \
    -v "$W/.cache/go":/cache "${vol[@]}" -v "$R":/w -v "$T":/gen:ro -w /w/server golang:1.23 "$@"
}
echo "[2/4] $(date +%T) Go types with oapi-codegen (first run downloads and compiles it: several minutes)"
go_in go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.4.1 -config internal/platform/oapi/oapi-codegen.yaml /gen/openapi30.yaml
echo "[3/4] $(date +%T) sqlc generate (first run compiles sqlc: several minutes)"
go_in go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.27.0 generate
echo "[4/4] $(date +%T) TypeScript types (npm ci only if web/node_modules is missing)"
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$R":/w -w /w/web node:22 bash -c '
    [ -d node_modules ] || npm ci --no-audit --no-fund; npm run gen:api'
echo "=== $(date +%T) files changed by the generators (empty = everything was already up to date)"
git status --short
