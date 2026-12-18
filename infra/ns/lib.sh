# Shared helpers for ns-create.sh / ns-drop.sh (sourced). Run by the OWNER on the host: they need Docker and the
# superuser credentials in .env, which agents never get (AGENTS.md §10, docs/conventions.md §13).
# Secrets are passed to containers on stdin, never as command arguments (visible in `ps`), and never printed.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"
COMPOSE=(docker compose)

die() { echo "ns: $*" >&2; exit 1; }

check_ns() {
  [[ "${1:-}" =~ ^[a-z][a-z0-9]{1,15}$ ]] || die "NS must match [a-z][a-z0-9]{1,15} (got '${1:-}')"
}

load_env() {
  [ -f .env ] || die ".env not found (cp .env.example .env)"
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
  : "${POSTGRES_USER:=yt}" "${POSTGRES_DB:=yourtrust}"
}

# psql as superuser inside the postgres container; SQL on stdin.
pg_super() { "${COMPOSE[@]}" exec -T postgres psql -q -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres "$@"; }

# redis-cli as the default user inside the redis container; commands on stdin. REDIS_PASSWORD is the container's env.
redis_super() { "${COMPOSE[@]}" exec -T redis sh -c 'REDISCLI_AUTH="$REDIS_PASSWORD" exec redis-cli' ; }

# One mc command as root, in a throwaway container of the minio-init service (its MC_HOST_local is the `local`
# alias). The MinIO images have no shell (CI-037), so there is no script-on-stdin any more: one call per mc command.
# stdin is passed through (mc reads a missing secret key from stdin); extra `docker compose run` options (e.g. -v)
# go before `--`: mc_run [-v host:ctr:ro ...] -- <mc args>.
mc_run() {
  local opts=()
  while [ $# -gt 0 ] && [ "$1" != -- ]; do opts+=("$1"); shift; done
  [ "${1:-}" = -- ] && shift
  "${COMPOSE[@]}" run --rm --no-deps -T ${opts[@]+"${opts[@]}"} minio-init "$@"
}

kafka_topics() { "${COMPOSE[@]}" exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:29092 "$@"; }

rand_secret() { openssl rand -hex 24; }

# Set KEY=VALUE lines in file $1 from the remaining args (KEY=VALUE ...). Only those keys change; every other line
# stays. The file is created with mode 600; values are never echoed.
set_env_lines() {
  local file="$1"; shift
  local tmp
  umask 077
  [ -e "$file" ] || : > "$file"
  chmod 600 "$file"
  tmp="$(mktemp "${file}.XXXXXX")"
  local keys=()
  local kv
  for kv in "$@"; do keys+=("${kv%%=*}"); done
  local line key keep
  while IFS= read -r line || [ -n "$line" ]; do
    keep=1
    key="${line%%=*}"
    for k in "${keys[@]}"; do [ "$key" = "$k" ] && keep=0; done
    [ "$keep" = 1 ] && printf '%s\n' "$line"
  done < "$file" > "$tmp"
  for kv in "$@"; do printf '%s\n' "$kv" >> "$tmp"; done
  chmod 600 "$tmp"
  mv "$tmp" "$file"
}
