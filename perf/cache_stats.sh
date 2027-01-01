#!/usr/bin/env bash
# NFR-PERF: the cache hit rate of one `make perf` scenario (architecture 13.3 gives S1 a third pass line, a hit rate
# above 90 %). Report only: no threshold, it never fails a run. Owner: agent D (a3).
#
#   perf/cache_stats.sh read                         -> "<keyspace_hits> <keyspace_misses>" of the compose Redis,
#                                                       or "unavailable <reason>" (exit 0 either way)
#   perf/cache_stats.sh parse < INFO-stats-text      -> the same two numbers from a saved `INFO stats` answer
#   perf/cache_stats.sh report SCENARIO BEFORE AFTER -> one line: hits, misses and the rate over the run
#
# The counters are those of the WHOLE Redis instance (every key, every client: the server's caches and rate limits,
# the worker's hot list), so the rate is valid only while nothing else uses that Redis (perf/README.md). The judged
# rate of S1 is the claim_page line of s1_read.js (CI-D-021 (3)); this one stays report only.
set -euo pipefail

parse() {
  awk -F: '
    { sub(/\r$/, "") }
    $1 == "keyspace_hits"   { h = $2 }
    $1 == "keyspace_misses" { m = $2 }
    END {
      if (h ~ /^[0-9]+$/ && m ~ /^[0-9]+$/) print h, m
      else print "unavailable no keyspace_hits/keyspace_misses in the INFO stats answer"
    }'
}

read_redis() {
  local compose=${COMPOSE:-docker compose} out
  # The password stays inside the container: REDISCLI_AUTH is set from the container's own REDIS_PASSWORD, as the
  # compose healthcheck does; nothing secret is passed on the command line or printed.
  # shellcheck disable=SC2016,SC2086
  if ! out=$($compose exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli INFO stats' 2>&1); then
    echo "unavailable redis-cli INFO stats failed: $(printf '%s' "$out" | head -n 1)"
    return 0
  fi
  printf '%s\n' "$out" | parse
}

report() {
  local scenario=$1 before=$2 after=$3 num='^[0-9]+$'
  # shellcheck disable=SC2086
  set -- $before
  local bh=${1:-} bm=${2:-}
  # shellcheck disable=SC2086
  set -- $after
  local ah=${1:-} am=${2:-}
  if ! [[ $bh =~ $num && $bm =~ $num && $ah =~ $num && $am =~ $num ]]; then
    local why=$before
    [[ $bh =~ $num && $bm =~ $num ]] && why=$after
    why=${why#unavailable }
    echo "cache ($scenario, whole Redis instance, report only): not collected: ${why:-no reading}"
    return 0
  fi
  local dh=$((ah - bh)) dm=$((am - bm))
  if [ "$dh" -lt 0 ] || [ "$dm" -lt 0 ]; then
    echo "cache ($scenario, whole Redis instance, report only): not collected: the counters went down (Redis restarted or CONFIG RESETSTAT during the run)"
    return 0
  fi
  local total=$((dh + dm)) rate="-"
  if [ "$total" -gt 0 ]; then
    rate=$(awk -v h="$dh" -v t="$total" 'BEGIN { printf "%.2f %%", 100 * h / t }')
  fi
  echo "cache ($scenario, whole Redis instance, report only): hits $dh, misses $dm, hit rate $rate (architecture 13.3: S1 above 90 %)"
}

case "${1:-}" in
  read) read_redis ;;
  parse) parse ;;
  report)
    [ $# -eq 4 ] || { echo "usage: $0 report SCENARIO \"BEFORE\" \"AFTER\"" >&2; exit 2; }
    report "$2" "$3" "$4" ;;
  *) echo "usage: $0 read | parse | report SCENARIO BEFORE AFTER" >&2; exit 2 ;;
esac
