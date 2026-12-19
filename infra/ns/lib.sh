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

# MinIO access key of namespace $1. MinIO needs 3-20 characters and NS may be 2 ([a-z][a-z0-9]{1,15}), so the key
# is yt-<ns> (5-19 characters). The policy has the same name.
minio_key() { printf 'yt-%s' "$1"; }

# policy_attached POLICY < output of `mc admin user info ALIAS KEY --json` (or its text form): exit 0 when POLICY is
# one of the user's policies. Reads "policyName":"a,b" (JSON) or "PolicyName: a,b" (text); exact name match only.
# NOTE: the field name and the comma-separated form come from the mc source, not from a run on the real image.
policy_attached() {
  local want="$1" out names p
  out="$(cat)"
  names="$(printf '%s\n' "$out" | sed -n -E 's/.*"policyName"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p; s/^[[:space:]]*PolicyName:[[:space:]]*(.*)$/\1/p' | head -n 1)"
  local IFS=','
  for p in $names; do
    p="${p#"${p%%[![:space:]]*}"}"; p="${p%"${p##*[![:space:]]}"}"
    [ "$p" = "$want" ] && return 0
  done
  return 1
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
