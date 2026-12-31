#!/usr/bin/env bash
# infra/monitoring/check.sh - the last step of `make monitor-up`: are both scrape targets up, and is
# pg_stat_statements loaded? Prints one line per check and the two addresses; exit 1 when a check fails.
set -euo pipefail
COMPOSE="${COMPOSE:-docker compose}"
MON="$COMPOSE -f infra/monitoring/docker-compose.yml"
bad=0

# 1. Both targets answer. Prometheus needs one interval (5 s) for its first scrape, so ask for up to a minute.
want="yt-server yt-worker"
state=""
for _ in $(seq 1 12); do
  body="$($MON exec -T prometheus wget -q -O - 'http://127.0.0.1:9090/api/v1/query?query=up' 2>/dev/null || true)"
  # labels are printed in name order, so "job" is the last label before the value: ..."job":"yt-server"},"value":[1.7e9,"1"]
  state="$(printf '%s' "$body" | grep -o '"job":"[^"]*"},"value":\[[^,]*,"[01]"\]' | sed 's/"job":"\([^"]*\)"},"value":\[[^,]*,"\([01]\)"\]/\1=\2/' | sort | tr '\n' ' ' || true)"
  [ "$state" = "yt-server=1 yt-worker=1 " ] && break
  sleep 5
done
for job in $want; do
  case " $state" in
    *" $job=1 "*) echo "  ok    Prometheus scrapes $job" ;;
    *) echo "  FAIL  Prometheus cannot scrape $job (port 9102 inside the compose network)."
       echo "        Is the stack running and built after this change? Run \`make up\` and try again."; bad=1 ;;
  esac
done

# 2. pg_stat_statements is loaded only when PostgreSQL started with it (the command of the postgres service).
libs="$($COMPOSE exec -T postgres sh -c 'psql -X -At -U "$POSTGRES_USER" -d postgres -c "SHOW shared_preload_libraries"' 2>/dev/null || true)"
case "$libs" in
  *pg_stat_statements*) echo "  ok    pg_stat_statements is loaded (make pg-stat-reset, make pg-stat-top)" ;;
  *) echo "  FAIL  pg_stat_statements is not loaded: PostgreSQL still runs with its old command."
     echo "        \`make up\` recreates the postgres container (data is kept; agents lose their connections for a few seconds)."; bad=1 ;;
esac

echo "  Grafana     http://localhost:3000   (dashboard: YourTrust overview)"
echo "  Prometheus  http://localhost:9090/targets"
[ "$bad" -eq 0 ] && echo "monitoring: ok" || { echo "monitoring: NOT ok, see FAIL above"; exit 1; }
