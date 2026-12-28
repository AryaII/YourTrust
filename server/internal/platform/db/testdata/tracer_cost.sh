#!/usr/bin/env bash
# CI-O-007: what the statement tracer costs on a loaded route (docs/conventions.md §15, kind route).
# Sends the S1 read mix with the Go baseline driver (perf/README.md) to the API server built from BEFORE (a commit
# without the tracer) and to the one built from AFTER, alternating, RUNS times each, at QPS for SECS seconds (the
# driver adds a 5 s warm-up that is not measured). Both builds log at info level into files, so the two new log
# fields are part of the cost. Runs in the agent sandbox against the namespace of YT_TEST_*; dev only.
# Never prints a variable's value. Work files and logs go to $D (default /tmp/ytperf); delete it afterwards.
#
#   BEFORE=<sha> AFTER=<sha> [QPS=1000] [SECS=60] [RUNS=3] server/internal/platform/db/testdata/tracer_cost.sh
set -u
: "${BEFORE:?commit without the tracer}" "${AFTER:?commit with the tracer}"
D=${D:-/tmp/ytperf}
REPO=$(git rev-parse --show-toplevel)
umask 077
mkdir -p "$D"
for b in before after; do
  sha=$BEFORE; [ $b = after ] && sha=$AFTER
  if [ ! -x "$D/api-$b" ]; then
    mkdir -p "$D/src-$b" && git -C "$REPO" archive "$sha" server | tar -x -C "$D/src-$b" &&
      (cd "$D/src-$b/server" && GOTOOLCHAIN=local go build -o "$D/api-$b" ./cmd/api) || exit 1
  fi
done
[ -x "$D/worker" ] || (cd "$REPO/server" && GOTOOLCHAIN=local go build -o "$D/worker" ./cmd/worker) || exit 1
[ -f "$D/jwt" ] || head -c 48 /dev/urandom | base64 | tr -d '\n' > "$D/jwt"
[ -f "$D/gw" ] || head -c 48 /dev/urandom | base64 | tr -d '\n' > "$D/gw"

SRVENV=(YT_ENV=dev YT_LOG_LEVEL=info YT_HTTP_ADDR=127.0.0.1:18080
  "YT_PG_DSN=$YT_TEST_PG_DSN" "YT_REDIS_ADDR=$YT_TEST_REDIS_ADDR"
  "YT_KAFKA_BROKERS=$YT_TEST_KAFKA_BROKERS" "YT_ES_URL=$YT_TEST_ES_URL" "YT_MINIO_ENDPOINT=$YT_TEST_MINIO_ENDPOINT"
  "YT_JWT_SECRET=$(cat "$D/jwt")" "YT_GATEWAY_SECRET=$(cat "$D/gw")" "YT_MIGRATIONS_DIR=$REPO/db/migrations")
srvenv() { env "${SRVENV[@]}" "$@"; }

start() { # $1 binary, $2 log file
  if curl -fs -o /dev/null http://127.0.0.1:18080/healthz; then echo "127.0.0.1:18080 is busy"; exit 1; fi
  (exec env "${SRVENV[@]}" "$1" serve) > "$2" 2>&1 & # exec: $! is the server itself, so stop reaches it
  PID=$!
  for _ in $(seq 1 150); do
    curl -fs -o /dev/null http://127.0.0.1:18080/healthz && return 0
    sleep 0.2
  done
  echo "server did not start"; kill "$PID"; exit 1
}
stop() { kill "$PID"; wait "$PID" 2>/dev/null; }

cd "$REPO/server" || exit 1
if [ ! -f "$D/seed.json" ]; then
  start "$D/api-after" "$D/seed-server.log"
  srvenv "$D/worker" seed-perf -api http://127.0.0.1:18080 -config "$REPO/perf/config.json" -out "$D/seed.json" 2>&1 | tail -1
  stop
fi

for i in $(seq 1 "${RUNS:-3}"); do
  for b in before after; do
    srvenv "$D/worker" seed-perf -tokens-only -out "$D/seed.json" > /dev/null 2>&1 || { echo "tokens failed"; exit 1; }
    start "$D/api-$b" "$D/server-$b-$i.log"
    echo "=== run $i $b"
    YT_PERF_BASE_URL=http://127.0.0.1:18080 YT_PERF_SCENARIO=s1_read YT_PERF_QPS="${QPS:-1000}" YT_PERF_SECONDS="${SECS:-60}" \
      YT_PERF_SEED="$D/seed.json" GOTOOLCHAIN=local go test -tags integration -count=1 -v -run '^TestNfrPerf_Baseline' ./cmd/worker/ \
      > "$D/driver-$b-$i.txt" 2>&1
    grep -E 'NFR-PERF baseline|route|ms|--- ' "$D/driver-$b-$i.txt" | sed 's/^ *//' | head -20
    stop
  done
done
