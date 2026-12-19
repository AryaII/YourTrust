#!/usr/bin/env bash
# make ns-create NS=a1 OUT=../agent.env
# Creates (or repairs) dev namespace NS on the shared middleware and writes its YT_* lines into OUT (docs/conventions.md §13):
#   PostgreSQL  database yt_<ns> owned by role yt_<ns> (no CONNECT for anyone else)
#   Redis       ACL user <ns> limited to keys and channels yt:<ns>:*
#   Kafka       topics <ns>.<topic> and <ns>.<topic>.dlq for every topic of events/topics.yaml
#   ES          index prefix <ns>_ (indices are created by the application)
#   MinIO       bucket <ns>-yt-materials and user yt-<ns> (policy yt-<ns>) with access to that bucket only
#               (access key yt-<ns>: MinIO needs 3-20 characters, NS may have 2)
# Idempotent: running it again rotates the passwords and rewrites the same YT_* lines; other lines of OUT are kept.
# NS_HOST (default host.docker.internal) is the host name the agent sandbox uses to reach the middleware.
source "$(dirname "$0")/lib.sh"

NS="${1:-}"; OUT="${2:-}"
check_ns "$NS"
[ -n "$OUT" ] || die "OUT is required (file that receives the YT_* lines)"
load_env
HOST="${NS_HOST:-host.docker.internal}"
ROLE="yt_${NS}"; DB="yt_${NS}"; BUCKET="${NS}-yt-materials"; MINIO_KEY="$(minio_key "$NS")"; POLICY_NAME="yt-${NS}"
PG_PW="$(rand_secret)"; REDIS_PW="$(rand_secret)"; MINIO_PW="$(rand_secret)"

echo "ns-create: postgres database and role ${ROLE}"
pg_super <<SQL
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '${ROLE}') THEN CREATE ROLE ${ROLE} LOGIN; END IF;
END \$\$;
ALTER ROLE ${ROLE} WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '${PG_PW}';
SELECT 'CREATE DATABASE ${DB} OWNER ${ROLE}' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = '${DB}') \gexec
REVOKE CONNECT, TEMPORARY ON DATABASE ${DB} FROM PUBLIC;
GRANT CONNECT, TEMPORARY ON DATABASE ${DB} TO ${ROLE};
REVOKE CONNECT ON DATABASE ${POSTGRES_DB} FROM PUBLIC;
REVOKE CONNECT ON DATABASE postgres FROM PUBLIC;
SQL

echo "ns-create: redis ACL user ${NS}"
redis_super >/dev/null <<REDIS
ACL SETUSER ${NS} reset on >${REDIS_PW} ~yt:${NS}:* &yt:${NS}:* +@all -@admin -@dangerous
ACL SAVE
REDIS

echo "ns-create: kafka topics ${NS}.*"
"${COMPOSE[@]}" exec -T kafka bash /yt/kafka/create-topics.sh "${NS}." | tail -1

echo "ns-create: minio bucket ${BUCKET}, user ${MINIO_KEY}, policy ${POLICY_NAME}"
# stdin is /dev/null unless mc must read something, so compose never forwards the owner's terminal.
mc_run -- mb --ignore-existing "local/${BUCKET}" </dev/null >/dev/null
# The policy file (no secret in it) is bind-mounted read-only: the mc image has no shell to write it inside.
mkdir -p .data
POLICY="$(mktemp "$ROOT/.data/yt-${NS}-policy.XXXXXX")"
trap 'rm -f "$POLICY"' EXIT
chmod 644 "$POLICY" # mc may run as a non-root user in the container
cat > "$POLICY" <<JSON
{"Version":"2012-10-17","Statement":[
 {"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::${BUCKET}","arn:aws:s3:::${BUCKET}/*"]}]}
JSON
mc_run -v "$POLICY:/yt/policy.json:ro" -- admin policy create local "${POLICY_NAME}" /yt/policy.json </dev/null >/dev/null
# Secret key on stdin (mc reads it when only ACCESSKEY is given), never on a command line.
printf '%s\n' "$MINIO_PW" | mc_run -- admin user add local "${MINIO_KEY}" >/dev/null
# attach fails with "already attached" when ns-create runs again; that is fine, so its exit code is not trusted:
# the user's policies are checked right after, and a user without the policy stops the script.
attach_out="$(mc_run -- admin policy attach local "${POLICY_NAME}" --user "${MINIO_KEY}" </dev/null 2>&1)" || true
if ! mc_run -- admin user info local "${MINIO_KEY}" --json </dev/null 2>/dev/null | policy_attached "${POLICY_NAME}"; then
  printf '%s\n' "$attach_out" | tail -n 3 >&2
  die "minio user ${MINIO_KEY} does not have policy ${POLICY_NAME} attached (see the mc output above); namespace NOT ready"
fi

echo "ns-create: writing YT_* lines to ${OUT} (values not shown)"
PG_DSN="postgres://${ROLE}:${PG_PW}@${HOST}:5432/${DB}?sslmode=disable"
set_env_lines "$OUT" \
  "YT_NS=${NS}" \
  "YT_PG_DSN=${PG_DSN}" \
  "YT_REDIS_ADDR=${HOST}:6379" \
  "YT_REDIS_USERNAME=${NS}" \
  "YT_REDIS_PASSWORD=${REDIS_PW}" \
  "YT_KAFKA_BROKERS=${HOST}:9092" \
  "YT_ES_URL=http://${HOST}:9200" \
  "YT_MINIO_ENDPOINT=${HOST}:9000" \
  "YT_MINIO_ACCESS_KEY=${MINIO_KEY}" \
  "YT_MINIO_SECRET_KEY=${MINIO_PW}" \
  "YT_TEST_PG_DSN=${PG_DSN}" \
  "YT_TEST_REDIS_ADDR=${HOST}:6379" \
  "YT_TEST_KAFKA_BROKERS=${HOST}:9092" \
  "YT_TEST_ES_URL=http://${HOST}:9200" \
  "YT_TEST_MINIO_ENDPOINT=${HOST}:9000"
echo "ns-create: namespace ${NS} ready"
