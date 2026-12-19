#!/usr/bin/env bash
# make ns-drop NS=a1 — removes everything of namespace NS (database + role, Redis user + keys, Kafka topics + groups,
# ES indices, MinIO bucket + user yt-<ns> + policy yt-<ns>). Idempotent: missing pieces are skipped. The OUT file is not touched.
source "$(dirname "$0")/lib.sh"

NS="${1:-}"
check_ns "$NS"
load_env
ROLE="yt_${NS}"; DB="yt_${NS}"; BUCKET="${NS}-yt-materials"; MINIO_KEY="$(minio_key "$NS")"; POLICY_NAME="yt-${NS}"

echo "ns-drop: postgres ${DB} / ${ROLE}"
pg_super <<SQL
DROP DATABASE IF EXISTS ${DB} WITH (FORCE);
DROP ROLE IF EXISTS ${ROLE};
SQL

echo "ns-drop: redis keys yt:${NS}:* and ACL user ${NS}"
"${COMPOSE[@]}" exec -T redis sh -c \
  'export REDISCLI_AUTH="$REDIS_PASSWORD"; redis-cli --scan --pattern "yt:$1:*" | xargs -r -n 500 redis-cli del >/dev/null' \
  sh "$NS"
redis_super >/dev/null <<REDIS
ACL DELUSER ${NS}
ACL SAVE
REDIS

echo "ns-drop: kafka topics and groups ${NS}.*"
for t in $(kafka_topics --list | grep "^${NS}\." || true); do kafka_topics --delete --topic "$t"; done
for g in $("${COMPOSE[@]}" exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:29092 --list | grep "^${NS}\." || true); do
  "${COMPOSE[@]}" exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:29092 --delete --group "$g" >/dev/null
done

echo "ns-drop: elasticsearch indices ${NS}_*"
for i in $("${COMPOSE[@]}" exec -T elasticsearch curl -fsS "http://localhost:9200/_cat/indices/${NS}_*?h=index" || true); do
  "${COMPOSE[@]}" exec -T elasticsearch curl -fsS -X DELETE "http://localhost:9200/${i}" >/dev/null
done

echo "ns-drop: minio bucket ${BUCKET}, user ${MINIO_KEY}, policy ${POLICY_NAME}"
mc_run -- rb --force "local/${BUCKET}" </dev/null >/dev/null 2>&1 || true
mc_run -- admin user rm local "${MINIO_KEY}" </dev/null >/dev/null 2>&1 || true
mc_run -- admin policy rm local "${POLICY_NAME}" </dev/null >/dev/null 2>&1 || true
echo "ns-drop: namespace ${NS} removed"
