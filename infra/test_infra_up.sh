#!/usr/bin/env bash
# Unit test for infra/infra-up.sh with a fake `docker compose` (no Docker needed). `make test` runs it.
# The fake records every call and gives each started job the exit code FAKE_EXIT_<svc> (default 0);
# FAKE_HANG=<svc> keeps that job running; FAKE_WAIT_FAIL=1 makes the phase-1 `up --wait` fail.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
fails=0
ok()  { echo "ok   $*"; }
bad() { echo "FAIL $*"; fails=$((fails + 1)); }

tmpd="$(mktemp -d /tmp/yt-infra-up-test.XXXXXX)"
fake="$tmpd/fake-compose"
cat > "$fake" <<'EOF'
#!/usr/bin/env bash
D="$FAKE_DIR"; echo "$*" >> "$D/calls"
cmd=""; svcs=(); wait=0
while [ $# -gt 0 ]; do
  case "$1" in
    --profile|--format|--wait-timeout|--tail) shift 2; continue ;;
    --wait) wait=1 ;;
    -*) ;;
    *) if [ -z "$cmd" ]; then cmd="$1"; else svcs+=("$1"); fi ;;
  esac
  shift
done
case "$cmd" in
  up)
    if [ "$wait" = 1 ]; then
      [ "${FAKE_WAIT_FAIL:-0}" = 1 ] && { echo "container yourtrust-kafka-1 is unhealthy" >&2; exit 1; }
      exit 0
    fi
    for s in "${svcs[@]}"; do
      v="FAKE_EXIT_${s//-/_}"
      if [ "${FAKE_HANG:-}" = "$s" ]; then echo "running 0" > "$D/$s"; else echo "exited ${!v:-0}" > "$D/$s"; fi
    done ;;
  ps) cat "$D/${svcs[0]}" 2>/dev/null || true ;;
esac
exit 0
EOF
chmod +x "$fake"

# run_case <name> [VAR=value ...]: runs infra-up.sh with the fake; sets $rc, $out, $calls
run_case() {
  shift # the name is for the reader only
  clean_state; : > "$tmpd/calls"
  out="$(env FAKE_DIR="$tmpd" COMPOSE="$fake" INFRA_WAIT_TIMEOUT=1 INFRA_POLL_SECONDS=0.2 "$@" \
    bash "$here/infra-up.sh" 2>&1)"; rc=$?
  calls="$(cat "$tmpd/calls")"
}
clean_state() { rm -f "$tmpd/calls" "$tmpd/kafka-init" "$tmpd/migrate" "$tmpd/minio-ready" "$tmpd/minio-init"; }
line_of() { grep -n -- "$1" <<< "$calls" | head -n 1 | cut -d: -f1; }

run_case all-ok
[ "$rc" = 0 ] && ok "all healthy, all jobs exit 0 -> exit 0" || bad "all-ok exit $rc: $out"
grep -q -- '--wait --wait-timeout 1 postgres redis kafka elasticsearch minio prism$' <<< "$calls" \
  && ok "phase 1 waits for exactly the long-running services" || bad "phase 1 call: $calls"
grep -- '--wait' <<< "$calls" | grep -qE 'kafka-init|minio-init|migrate|minio-ready' \
  && bad "a job is passed to up --wait" || ok "no job is passed to up --wait"
[ "$(line_of ' --wait ')" -lt "$(line_of 'up -d --build --no-deps kafka-init migrate minio-ready')" ] \
  && ok "jobs start after the long-running services are healthy" || bad "order: $calls"
[ "$(line_of 'ps -a .* minio-ready')" -lt "$(line_of 'up -d --no-deps minio-init')" ] \
  && ok "minio-init starts after minio-ready was checked" || bad "minio order: $calls"

run_case migrate-fails FAKE_EXIT_migrate=3
[ "$rc" != 0 ] && grep -q 'job migrate exited 3' <<< "$out" && ok "migrate exit 3 -> non-zero, names migrate" \
  || bad "migrate-fails rc=$rc: $out"

run_case kafka-init-fails FAKE_EXIT_kafka_init=1
[ "$rc" != 0 ] && grep -q 'job kafka-init exited 1' <<< "$out" && ok "kafka-init exit 1 -> non-zero, names kafka-init" \
  || bad "kafka-init-fails rc=$rc: $out"

run_case minio-init-fails FAKE_EXIT_minio_init=1
[ "$rc" != 0 ] && grep -q 'job minio-init exited 1' <<< "$out" && ok "minio-init exit 1 -> non-zero, names minio-init" \
  || bad "minio-init-fails rc=$rc: $out"

run_case minio-ready-fails FAKE_EXIT_minio_ready=1
[ "$rc" != 0 ] && grep -q 'job minio-ready exited 1' <<< "$out" && ok "minio-ready exit 1 -> non-zero" \
  || bad "minio-ready-fails rc=$rc: $out"
grep -q 'minio-init' <<< "$calls" && bad "minio-init started although minio-ready failed" \
  || ok "minio-init not started when minio-ready failed"

run_case minio-ready-hangs FAKE_HANG=minio-ready
[ "$rc" != 0 ] && grep -q 'minio-ready did not finish within 1s' <<< "$out" \
  && ok "minio-ready never exits -> timeout names it" || bad "hang rc=$rc: $out"
grep -q '^--profile mock stop minio-ready' <<< "$calls" && ok "hanging job is stopped" || bad "no stop: $calls"

run_case unhealthy FAKE_WAIT_FAIL=1
[ "$rc" != 0 ] && grep -q 'yourtrust-kafka-1 is unhealthy' <<< "$out" && grep -q 'long-running service' <<< "$out" \
  && ok "unhealthy long-running service -> non-zero, compose message kept" || bad "unhealthy rc=$rc: $out"
grep -q -- '--no-deps' <<< "$calls" && bad "jobs started after phase 1 failed" || ok "no job starts after phase 1 failed"

clean_state; rm -f "$fake"; rmdir "$tmpd"
[ "$fails" = 0 ] && echo "test_infra_up: all passed" || { echo "test_infra_up: $fails failed"; exit 1; }
