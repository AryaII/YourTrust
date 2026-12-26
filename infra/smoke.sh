#!/usr/bin/env bash
# make smoke — health of the running compose stack (owner's host or CI; needs Docker):
#   every service healthy, /healthz through Nginx (also after recreating server and web alone), /yt-materials/ through Nginx answered by MinIO, 45 tables + default telemetry partition + seed rows (config, system ledger accounts),
#   7 Kafka topics + .dlq, Kafka produce/consume round trip, MinIO bucket, Elasticsearch green.
set -euo pipefail
cd "$(dirname "$0")/.."
C=(docker compose)
HTTPS_PORT="${NGINX_HTTPS_PORT:-443}"
fails=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

# 1. containers: long-running ones healthy, one-shot jobs exited 0. The MinIO image has no shell or curl, so it has no
#    healthcheck (CI-037): "running" is enough here, readiness is proved by the minio-ready job and by check 5.
NO_HEALTHCHECK=" minio "
while read -r svc state health exitcode; do
  case "$state" in
    running)
      if [ "$health" = healthy ]; then pass "container $svc healthy"
      elif [ "$health" = - ] && [[ "$NO_HEALTHCHECK" == *" $svc "* ]]; then pass "container $svc running (no healthcheck by design)"
      else fail "container $svc is $state/${health:-no-healthcheck}"; fi ;;
    exited)  [ "$exitcode" = 0 ] && pass "job $svc completed" || fail "job $svc exited $exitcode" ;;
    *)       fail "container $svc is $state" ;;
  esac
done < <("${C[@]}" ps -a --format '{{.Service}} {{.State}} {{.Health}} {{.ExitCode}}' | awk '{ if (NF==3) print $1, $2, "-", $3; else print }')

# 2. HTTP through Nginx
code=$(curl -ks -o /dev/null -w '%{http_code}' "https://localhost:${HTTPS_PORT}/healthz" || true)
if [ "$code" = 200 ]; then
  pass "https://localhost:${HTTPS_PORT}/healthz 200"
elif [ "$code" = 000 ]; then
  fail "https://localhost:${HTTPS_PORT}/healthz -> 000 (no connection: the Nginx gateway is started by \`make up\`; \`make infra-up\` does not include it)"
else
  fail "https://localhost:${HTTPS_PORT}/healthz -> $code"
fi

# 2b. gateway behaviour (NFR-GW; the config itself is checked by TestNfrGw_* in server/internal/platform/gateway)
GW="https://localhost:${HTTPS_PORT}"
# port 80 is published as 127.0.0.1:80 in docker-compose.override.yml
loc=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' "http://localhost:80/healthz" || true)
[[ "$loc" == "301 https://localhost/healthz" ]] && pass "nginx: http -> https redirect" || fail "nginx: http redirect got '$loc'"
# exactly one X-Request-ID, the one sent (Nginx hides the server's copy)
rid=$( (curl -ks -D - -o /dev/null -H 'X-Request-ID: smoke-req-0001' "$GW/healthz" || true) | tr -d '\r' \
  | awk -F': ' 'tolower($1)=="x-request-id"{print $2}')
[ "$rid" = smoke-req-0001 ] && pass "nginx: one X-Request-ID, passed through" || fail "nginx: X-Request-ID came back as '$(echo $rid)'"
# admin allow list admits the docker bridge address the host traffic arrives from: the server answers (404 until the
# admin routes exist, 401 UNAUTHENTICATED after M7), not the Nginx 403 FORBIDDEN of the allow list
body=$(curl -ks "$GW/admin/api/v1/me" || true)
echo "$body" | grep -qE '"code":"(UNAUTHENTICATED|NOT_FOUND)"' && pass "nginx: admin API reachable from a private address" \
  || fail "nginx: /admin/api/v1/me -> $body"
# 429 on the telemetry zone (30/min, burst 10). A dummy Authorization header keeps the guest zone out of it.
got429=""
for _ in $(seq 1 20); do
  out=$(curl -ks -X POST -H 'Authorization: Bearer smoke' -H 'Content-Type: application/json' -d '{}' \
    -w '\n%{http_code}' "$GW/api/v1/events" || true)
  if [ "$(echo "$out" | tail -n1)" = 429 ]; then got429=$(echo "$out" | head -n1); break; fi
done
echo "$got429" | grep -q '"code":"RATE_LIMITED"' && pass "nginx: rate limit answers 429 RATE_LIMITED" \
  || fail "nginx: no 429 RATE_LIMITED after 20 rapid POST /api/v1/events"
# materials bucket through the edge (integration finding 1): presigned links point at $GW/yt-materials/..., so MinIO
# must answer there (an S3 XML error for this unsigned request), not the web app's index.html
mb=$(curl -ks -w '\n%{content_type}' "$GW/yt-materials/" || true)
if echo "$mb" | grep -q '<Error>' && echo "$mb" | grep -q '<Code>' && ! echo "$mb" | grep -qi '<html' \
  && echo "$mb" | tail -n1 | grep -qi 'application/xml'; then
  pass "nginx: /yt-materials/ answered by MinIO ($(echo "$mb" | grep -o '<Code>[^<]*</Code>' | head -n1))"
else
  fail "nginx: /yt-materials/ not answered by MinIO: $(echo "$mb" | head -c 200)"
fi

# 2c. a recreated upstream is found again without a reload (integration finding 6): recreate one stateless upstream
#     container alone (new container, usually a new address), wait until it is healthy, then the edge must reach it
#     within Nginx's re-resolve window (`resolver ... valid=5s`). With names resolved once at start this stayed 503.
#     Always returns 0 (set -e): a failure is recorded with fail, never by aborting the script.
recreate_reaches() { # service, URL path through the edge
  local svc=$1 path=$2 before after id st="" c=""
  before=$("${C[@]}" exec -T nginx getent hosts "$svc" 2>/dev/null | awk '{print $1}' || true)
  "${C[@]}" up -d --force-recreate --no-deps "$svc" >/dev/null 2>&1 || { fail "recreate $svc: docker compose up failed"; return 0; }
  id=$("${C[@]}" ps -q "$svc" || true)
  for _ in $(seq 1 60); do
    st=$(docker inspect -f '{{.State.Health.Status}}' "$id" 2>/dev/null || true)
    [ "$st" = healthy ] && break
    sleep 1
  done
  [ "$st" = healthy ] || { fail "recreate $svc: container not healthy after 60 s ($st)"; return 0; }
  after=$("${C[@]}" exec -T nginx getent hosts "$svc" 2>/dev/null | awk '{print $1}' || true)
  for _ in $(seq 1 20); do
    c=$(curl -ks -o /dev/null -w '%{http_code}' "$GW$path" || true)
    [ "$c" = 200 ] && break
    sleep 1
  done
  if [ "$c" = 200 ]; then
    pass "nginx: $svc recreated (address ${before:-?} -> ${after:-?}), $path through the edge 200 without a reload"
    if [ -z "$before" ] || [ -z "$after" ]; then
      echo "WARN $svc: address not read inside nginx, so this run cannot show whether re-resolution was exercised"
    elif [ "$before" = "$after" ]; then
      echo "WARN $svc kept its address, so this run did not exercise re-resolution"
    fi
  else
    fail "nginx: $svc recreated (address ${before:-?} -> ${after:-?}), $path through the edge -> $c after 20 s (stale upstream address?)"
  fi
  return 0
}
recreate_reaches server /healthz
recreate_reaches web /

# 3. PostgreSQL: schema and seed (counts from db/schema-overview.md)
q() { "${C[@]}" exec -T postgres sh -c 'psql -At -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"' sh "$1"; }
tables=$(q "select count(*) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p') and not c.relispartition")
[ "$tables" = 45 ] && pass "postgres: 45 tables" || fail "postgres: $tables tables (want 45)"
part=$(q "select count(*) from pg_class where relname='telemetry_events_default' and relispartition")
[ "$part" = 1 ] && pass "postgres: telemetry_events_default partition" || fail "postgres: default telemetry partition missing"
cfg=$(q "select count(*) from config_params")
[ "$cfg" = 92 ] && pass "postgres: 92 config_params" || fail "postgres: $cfg config_params (want 92)"
# system accounts only (owner_type platform/external, seeded by 0002): user accounts are created at registration, so the
# total row count grows with use (integration finding 2). Expect exactly the three seeded rows, ids and kinds included.
acc=$(q "select string_agg(id||':'||owner_type||':'||kind, ' ' order by id) from ledger_accounts where owner_type <> 'user'")
want_acc="01ACC000000000000000000001:platform:platform_income 01ACC000000000000000000002:platform:platform_payable 01ACC000000000000000000003:external:source"
[ "$acc" = "$want_acc" ] && pass "postgres: 3 system ledger accounts" || fail "postgres: system ledger accounts are '$acc' (want '$want_acc')"

# 4. Kafka topics and a round trip
want=$(DRY_RUN=1 TOPICS_FILE=events/topics.yaml bash infra/kafka/create-topics.sh | tail -n +2 | sort)
have=$("${C[@]}" exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 --list | sort)
missing=$(comm -23 <(echo "$want") <(echo "$have"))
[ -z "$missing" ] && pass "kafka: $(echo "$want" | wc -l) topics present" || fail "kafka: missing topics: $(echo $missing)"
topic="yt.smoke.$(date +%s)"
msg="smoke-$RANDOM-$RANDOM"
"${C[@]}" exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 --create --topic "$topic" --partitions 1 --replication-factor 1 >/dev/null
echo "$msg" | "${C[@]}" exec -T kafka /opt/kafka/bin/kafka-console-producer.sh --bootstrap-server localhost:29092 --topic "$topic" >/dev/null
got=$("${C[@]}" exec -T kafka /opt/kafka/bin/kafka-console-consumer.sh --bootstrap-server localhost:29092 --topic "$topic" \
  --from-beginning --max-messages 1 --timeout-ms 15000 2>/dev/null || true)
"${C[@]}" exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 --delete --topic "$topic" >/dev/null || true
[ "$(echo "$got" | tr -d '\r')" = "$msg" ] && pass "kafka: produce/consume round trip" || fail "kafka: round trip got '$got'"

# 5. MinIO bucket: one mc command in a throwaway minio-init container (alias `local` from its MC_HOST_local)
if "${C[@]}" run --rm --no-deps -T minio-init ls local/yt-materials >/dev/null </dev/null; then
  pass "minio: bucket yt-materials"
else
  fail "minio: bucket yt-materials missing"
fi

# 6. Elasticsearch green and IK installed
health=$("${C[@]}" exec -T elasticsearch curl -fsS 'http://localhost:9200/_cluster/health' || true)
echo "$health" | grep -q '"status":"green"' && pass "elasticsearch: green" || fail "elasticsearch: $health"
"${C[@]}" exec -T elasticsearch curl -fsS 'http://localhost:9200/_cat/plugins?h=component' | grep -q analysis-ik \
  && pass "elasticsearch: analysis-ik installed" || fail "elasticsearch: analysis-ik missing"

[ "$fails" = 0 ] && echo "smoke: all passed" || { echo "smoke: $fails failed"; exit 1; }
