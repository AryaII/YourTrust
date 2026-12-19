#!/usr/bin/env bash
# make infra-up — shared middleware for the agents (owner's host): PostgreSQL, Redis, Kafka, Elasticsearch, MinIO,
# Prism, plus the one-shot jobs kafka-init (topics), minio-ready + minio-init (bucket) and migrate (main DB).
#
# Why not one `docker compose up --wait` over all of them: `--wait` waits for a one-shot service to *complete* only
# when another selected service depends on it with `service_completed_successfully` (true in `make up`, where server
# and worker depend on every job). In this subset kafka-init, minio-init and migrate have no such dependent, so
# `--wait` expects them to stay running and fails with "container yourtrust-migrate-1 exited (0)" (seen with
# Compose v5.8.1 on the owner's host). So:
#   phase 1: `up --wait` for the long-running services only (healthy, or running when there is no healthcheck);
#   phase 2: start the jobs with --no-deps in the depends_on order of docker-compose.yml and check their exit codes:
#            kafka-init (kafka healthy), migrate (postgres healthy), minio-ready (minio started) -> minio-init.
# Exit 0 only when every long-running service is up and every job exited 0; otherwise non-zero naming the service.
# Env: COMPOSE (default "docker compose"), INFRA_WAIT_TIMEOUT seconds per phase/wait (180), INFRA_POLL_SECONDS (2).
set -euo pipefail
cd "$(dirname "$0")/.."
read -r -a C <<< "${COMPOSE:-docker compose}"
C+=(--profile mock)
WAIT_TIMEOUT="${INFRA_WAIT_TIMEOUT:-180}"
POLL="${INFRA_POLL_SECONDS:-2}"
LONG_RUNNING=(postgres redis kafka elasticsearch minio prism)

die() { echo "infra-up: FAIL $*" >&2; exit 1; }

# "<state> <exit code>" of the service's container, e.g. "running 0", "exited 1"; empty if there is none.
job_state() { "${C[@]}" ps -a --format '{{.State}} {{.ExitCode}}' "$1" 2>/dev/null | head -n 1 || true; }

# Waits until every named job has exited. Fails at the first non-zero exit, or when the deadline passes.
wait_jobs() {
  local deadline=$((SECONDS + WAIT_TIMEOUT)) pending=("$@") next svc state code
  while :; do
    next=()
    for svc in "${pending[@]}"; do
      read -r state code <<< "$(job_state "$svc")"
      case "$state" in
        exited)
          if [ "$code" = 0 ]; then echo "infra-up: job $svc completed (exit 0)"
          else
            "${C[@]}" logs --no-color --tail 30 "$svc" >&2 || true
            die "job $svc exited $code (last 30 log lines above; rerun: make infra-up)"
          fi ;;
        dead) die "job $svc is dead" ;;
        *) next+=("$svc") ;; # created, running, restarting, or no container yet
      esac
    done
    [ "${#next[@]}" = 0 ] && return 0
    pending=("${next[@]}")
    if [ "$SECONDS" -ge "$deadline" ]; then
      "${C[@]}" stop "${pending[@]}" >/dev/null 2>&1 || true
      die "job(s) ${pending[*]} did not finish within ${WAIT_TIMEOUT}s (stopped; see: docker compose logs ${pending[*]})"
    fi
    sleep "$POLL"
  done
}

echo "infra-up: phase 1 — long-running services: ${LONG_RUNNING[*]}"
"${C[@]}" up -d --build --wait --wait-timeout "$WAIT_TIMEOUT" "${LONG_RUNNING[@]}" \
  || die "a long-running service is not healthy/running within ${WAIT_TIMEOUT}s (compose names it above; see: docker compose ps -a)"

echo "infra-up: phase 2 — one-shot jobs"
"${C[@]}" up -d --build --no-deps kafka-init migrate minio-ready || die "could not start kafka-init, migrate, minio-ready"
wait_jobs minio-ready
"${C[@]}" up -d --no-deps minio-init || die "could not start minio-init"
wait_jobs kafka-init migrate minio-init

echo "infra-up: OK — ${LONG_RUNNING[*]} up; kafka-init, minio-ready, minio-init, migrate exited 0"
