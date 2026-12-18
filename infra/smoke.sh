#!/usr/bin/env bash
# make smoke — health of the running compose stack (owner's host or CI; needs Docker):
#   every service healthy, /healthz through Nginx, 44 tables + default telemetry partition + seed rows,
#   7 Kafka topics + .dlq, Kafka produce/consume round trip, MinIO bucket, Elasticsearch green.
set -euo pipefail
cd "$(dirname "$0")/.."
C=(docker compose)
HTTPS_PORT="${NGINX_HTTPS_PORT:-443}"
fails=0
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

# 1. containers: long-running ones healthy, one-shot jobs exited 0
while read -r svc state health exitcode; do
  case "$state" in
    running) [ "$health" = healthy ] && pass "container $svc healthy" || fail "container $svc is $state/${health:-no-healthcheck}" ;;
    exited)  [ "$exitcode" = 0 ] && pass "job $svc completed" || fail "job $svc exited $exitcode" ;;
    *)       fail "container $svc is $state" ;;
  esac
done < <("${C[@]}" ps -a --format '{{.Service}} {{.State}} {{.Health}} {{.ExitCode}}' | awk '{ if (NF==3) print $1, $2, "-", $3; else print }')

# 2. HTTP through Nginx
code=$(curl -ks -o /dev/null -w '%{http_code}' "https://localhost:${HTTPS_PORT}/healthz" || true)
[ "$code" = 200 ] && pass "https://localhost:${HTTPS_PORT}/healthz 200" || fail "https://localhost:${HTTPS_PORT}/healthz -> $code"

# 3. PostgreSQL: schema and seed (counts from db/schema-overview.md)
q() { "${C[@]}" exec -T postgres sh -c 'psql -At -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"' sh "$1"; }
tables=$(q "select count(*) from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind in ('r','p') and not c.relispartition")
[ "$tables" = 44 ] && pass "postgres: 44 tables" || fail "postgres: $tables tables (want 44)"
part=$(q "select count(*) from pg_class where relname='telemetry_events_default' and relispartition")
[ "$part" = 1 ] && pass "postgres: telemetry_events_default partition" || fail "postgres: default telemetry partition missing"
cfg=$(q "select count(*) from config_params")
[ "$cfg" = 85 ] && pass "postgres: 85 config_params" || fail "postgres: $cfg config_params (want 85)"
acc=$(q "select count(*) from ledger_accounts")
[ "$acc" = 3 ] && pass "postgres: 3 ledger accounts" || fail "postgres: $acc ledger accounts (want 3)"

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

# 5. MinIO bucket
if "${C[@]}" exec -T minio sh -c 'mc alias set local http://localhost:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null && mc ls local/yt-materials >/dev/null'; then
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
