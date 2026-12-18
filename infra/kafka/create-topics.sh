#!/usr/bin/env bash
# Create every topic of events/topics.yaml plus its .dlq topic (idempotent). Runs inside an apache/kafka container.
#   create-topics.sh [prefix]      prefix "" for the shared topics, "a1." for namespace a1 (infra/ns/ns-create.sh)
# Env: BOOTSTRAP (default localhost:29092), TOPICS_FILE (default /yt/events/topics.yaml), DRY_RUN=1 (only print).
set -euo pipefail
PREFIX="${1:-}"
BOOTSTRAP="${BOOTSTRAP:-localhost:29092}"
TOPICS_FILE="${TOPICS_FILE:-/yt/events/topics.yaml}"
KT=/opt/kafka/bin/kafka-topics.sh

# topics.yaml is a contract file; read only what is needed with awk (no YAML parser in the Kafka image).
partitions=$(awk '/^defaults:/{d=1;next} d&&/^[^ ]/{d=0} d&&$1=="partitions:"{print $2}' "$TOPICS_FILE")
rf=$(awk '/^defaults:/{d=1;next} d&&/^[^ ]/{d=0} d&&$1=="replication_factor:"{print $2}' "$TOPICS_FILE")
hours=$(awk '/^defaults:/{d=1;next} d&&/^[^ ]/{d=0} d&&$1=="retention_hours:"{print $2}' "$TOPICS_FILE")
dlq=$(awk '/^defaults:/{d=1;next} d&&/^[^ ]/{d=0} d&&$1=="dlq_suffix:"{gsub(/"/,"",$2); print $2}' "$TOPICS_FILE")
mapfile -t topics < <(awk '/^topics:/{t=1;next} t&&/^  - name: /{print $3}' "$TOPICS_FILE")
[ "${#topics[@]}" -gt 0 ] || { echo "no topics found in $TOPICS_FILE" >&2; exit 1; }
: "${partitions:?}" "${rf:?}" "${hours:?}" "${dlq:?}"

if [ "${DRY_RUN:-0}" = 1 ]; then # print what would be created (used by make smoke and for testing without Kafka)
  echo "partitions=$partitions replication_factor=$rf retention_hours=$hours dlq_suffix=$dlq"
  for t in "${topics[@]}"; do echo "${PREFIX}${t}"; echo "${PREFIX}${t}${dlq}"; done
  exit 0
fi

for t in "${topics[@]}"; do
  for name in "${PREFIX}${t}" "${PREFIX}${t}${dlq}"; do
    "$KT" --bootstrap-server "$BOOTSTRAP" --create --if-not-exists --topic "$name" \
      --partitions "$partitions" --replication-factor "$rf" --config "retention.ms=$((hours * 3600 * 1000))" >/dev/null
    echo "topic ok: $name"
  done
done
echo "create-topics: ${#topics[@]} topics (+${#topics[@]} dlq) with prefix '${PREFIX}'"
