#!/usr/bin/env bash
# S7 (make perf-fault), report only: does the outbox catch up by itself after the run (architecture 13.3 S7)?
# Owner: agent D (a3). CI-O-016, owner brief 2027-01-02 (3) item 2 (b).
#
#   perf/outbox_pending.sh read                 -> the number of outbox_events rows with status 'pending' in the
#                                                  compose PostgreSQL, or "unavailable <reason>" (exit 0 either way)
#   perf/outbox_pending.sh drain BEFORE SECONDS -> polls every 5 s for up to SECONDS until the pending rows are back
#                                                  to BEFORE or fewer, then prints one line (exit 0 either way)
#   perf/outbox_pending.sh line BEFORE END WAITED DRAINED -> that line alone (tested without Docker)
#
# Read-only: one SELECT count(*). The credentials stay inside the container (psql uses the container's own
# POSTGRES_USER and POSTGRES_DB; the local socket needs no password); nothing secret is printed.
set -euo pipefail

read_pending() {
  local compose=${COMPOSE:-docker compose} out
  # shellcheck disable=SC2016,SC2086
  if ! out=$($compose exec -T postgres sh -c \
      'psql -X -q -At -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "SELECT count(*) FROM outbox_events WHERE status = '"'"'pending'"'"'"' 2>&1); then
    echo "unavailable psql failed: $(printf '%s' "$out" | head -n 1)"
    return 0
  fi
  out=$(printf '%s' "$out" | tr -d '\r' | tail -n 1)
  if [[ $out =~ ^[0-9]+$ ]]; then echo "$out"; else echo "unavailable unexpected answer: $out"; fi
}

line() {
  local before=$1 end=$2 waited=$3 drained=$4
  if [ "$drained" = yes ]; then
    echo "outbox (report only): pending before the run $before, at the end of the load $end, back to $before or fewer after $waited s"
  else
    echo "outbox (report only): pending before the run $before, at the end of the load $end, still above $before after $waited s"
  fi
}

drain() {
  local before=$1 limit=$2 num='^[0-9]+$' now end waited=0
  if ! [[ $before =~ $num ]]; then
    echo "outbox (report only): not collected: ${before#unavailable }"
    return 0
  fi
  end=$(read_pending)
  if ! [[ $end =~ $num ]]; then
    echo "outbox (report only): not collected: ${end#unavailable }"
    return 0
  fi
  now=$end
  while [ "$now" -gt "$before" ] && [ "$waited" -lt "$limit" ]; do
    sleep 5
    waited=$((waited + 5))
    now=$(read_pending)
    [[ $now =~ $num ]] || { echo "outbox (report only): not collected after $waited s: ${now#unavailable }"; return 0; }
  done
  if [ "$now" -le "$before" ]; then line "$before" "$end" "$waited" yes; else line "$before" "$end" "$waited" no; fi
}

case "${1:-}" in
  read) read_pending ;;
  drain)
    [ $# -eq 3 ] || { echo "usage: $0 drain BEFORE SECONDS" >&2; exit 2; }
    drain "$2" "$3" ;;
  line)
    [ $# -eq 5 ] || { echo "usage: $0 line BEFORE END WAITED yes|no" >&2; exit 2; }
    line "$2" "$3" "$4" "$5" ;;
  *) echo "usage: $0 read | drain BEFORE SECONDS | line BEFORE END WAITED yes|no" >&2; exit 2 ;;
esac
