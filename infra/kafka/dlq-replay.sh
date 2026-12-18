#!/usr/bin/env bash
# make dlq-replay TOPIC=<topic>.dlq — copy every message of a dead-letter topic back to its source topic, keeping the key.
# Interim tool (owner's host, needs Docker) until agent A's worker provides a header-preserving replay; console tools
# drop the x-error / x-attempts headers. Consumers are idempotent (processed_events), so replaying twice is safe.
set -euo pipefail
cd "$(dirname "$0")/../.."
DLQ="${1:-}"
[[ "$DLQ" =~ ^[a-z0-9._-]+\.dlq$ ]] || { echo "usage: make dlq-replay TOPIC=<topic>.dlq" >&2; exit 1; }
SRC="${DLQ%.dlq}"
BIN=/opt/kafka/bin
GROUP="dlq-replay.${SRC}"
echo "dlq-replay: ${DLQ} -> ${SRC} (group ${GROUP})"
docker compose exec -T kafka bash -c "
  set -euo pipefail
  $BIN/kafka-console-consumer.sh --bootstrap-server localhost:29092 --topic '$DLQ' --group '$GROUP' \
      --from-beginning --timeout-ms 10000 --property print.key=true --property key.separator=\$'\t' 2>/dev/null \
  | $BIN/kafka-console-producer.sh --bootstrap-server localhost:29092 --topic '$SRC' \
      --property parse.key=true --property key.separator=\$'\t'
"
echo "dlq-replay: done (offsets of ${DLQ} committed under group ${GROUP})"
