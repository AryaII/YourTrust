#!/usr/bin/env bash
# infra/deps/warm.sh - OWNER ONLY, runs on the HOST (needs internet).
# Fills the Docker volume `yt-deps` with Go modules and Python wheels.
# Agent containers mount that volume READ-ONLY and have no registry access.
set -euo pipefail
cd "$(dirname "$0")/../.."
REPO="$PWD"
VOL=yt-deps
GO_IMAGE=golang:1.23
PY_IMAGE=python:3.12-slim
UIDGID="$(id -u):$(id -g)"
ONLY="${WARM_ONLY:-all}"   # all | python. python = only the wheels; the Go half and infra/deps/go-resolved.txt stay as they are
case "$ONLY" in all|python) ;; *) echo "WARM_ONLY must be all or python"; exit 2 ;; esac

docker volume create "$VOL" >/dev/null
# a new volume is owned by root; give it to the current user so the steps below need no root
docker run --rm -v "$VOL":/deps "$GO_IMAGE" chown "$UIDGID" /deps

echo "== Go modules =="
GO_INNER=$(cat <<'EOF'
set -uo pipefail
export GOBIN=/tmp/bin
failed=()
rm -rf /tmp/seed && cp -r /repo/server /tmp/seed && cd /tmp/seed

# 1) extra libraries from go-modules.txt.
#    Newest version first. If it needs a newer Go than the sandbox has (1.23),
#    walk back to the newest version that works and say so.
get_compatible() {
  local mod="$1" ver err
  if err=$(go get "$mod@latest" 2>&1); then echo "ok   $mod@latest"; return 0; fi
  echo "FAIL $mod@latest: $(echo "$err" | tail -n 2 | tr '\n' ' ')"
  for ver in $(go list -m -versions "$mod" 2>/dev/null | cut -d' ' -f2- | tr ' ' '\n' | grep -v -e '-' -e '^$' | tac | head -40); do
    if go get "$mod@$ver" >/dev/null 2>&1; then
      echo "ok   $mod@$ver (older version: newest one that builds with this Go)"
      return 0
    fi
  done
  return 1
}
while read -r line || [ -n "$line" ]; do
  line="${line%%#*}"; line="${line//[[:space:]]/}"
  [ -z "$line" ] && continue
  case "$line" in
    *@*) go get "$line" || failed+=("$line") ;;
    *)   get_compatible "$line" || failed+=("$line") ;;
  esac
done < /repo/infra/deps/go-modules.txt

# 2) every module version in the dependency graph, so a version picked later (offline) still has its zip
go mod download all || failed+=("download-all")
go mod graph | awk '{print $2}' | sort -u | xargs -r -n 40 go mod download 2>&1 | grep -c . | sed 's/^/graph download messages: /'

# 3) tools that the Makefile runs as `go run module@version` (taken from the Makefile itself)
for spec in $(grep -oE 'github\.com/[A-Za-z0-9_./-]+@v[0-9][A-Za-z0-9.+-]*' /repo/Makefile | sort -u); do
  echo "tool: $spec"
  (cd /tmp && go install "$spec") || failed+=("$spec")
done

# 3b) binaries built once here, not in the agent container: infra/deps/go-tools.txt -> /deps/bin
mkdir -p /deps/bin
while read -r spec || [ -n "$spec" ]; do
  spec="${spec%%#*}"; spec="${spec//[[:space:]]/}"
  [ -z "$spec" ] && continue
  echo "binary tool: $spec"
  (cd /tmp && GOBIN=/deps/bin go install "$spec") || failed+=("$spec")
done < /repo/infra/deps/go-tools.txt

{
  go list -m -f '{{if and (not .Main) (not .Indirect)}}{{.Path}}@{{.Version}}{{end}}' all
  while read -r line || [ -n "$line" ]; do
    line="${line%%#*}"; line="${line//[[:space:]]/}"
    [ -z "$line" ] && continue
    go list -m -f '{{.Path}}@{{.Version}}' "${line%%@*}"
  done < /repo/infra/deps/go-modules.txt
} | sort -u > /out/go-resolved.txt
# keep only the download cache: that is what GOPROXY=file:// serves
find /deps/mod -mindepth 1 -maxdepth 1 ! -name cache -exec rm -rf {} +
if [ "${#failed[@]}" -gt 0 ]; then echo "FAILED: ${failed[*]}"; exit 1; fi
EOF
)
go_rc=0
if [ "$ONLY" = python ]; then echo "skipped (WARM_ONLY=python)"; else
docker run --rm --user "$UIDGID" --memory=6g \
  -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOTOOLCHAIN=local \
  -e GOMODCACHE=/deps/mod -e "GOFLAGS=-modcacherw -p=2" -e GOPROXY=https://proxy.golang.org \
  -v "$VOL":/deps -v "$REPO":/repo:ro -v "$REPO/infra/deps":/out \
  "$GO_IMAGE" bash -c "$GO_INNER" || go_rc=$?
fi

echo "== Python wheels =="
PY_INNER=$(cat <<'EOF'
set -eu
python - <<'PY'
import tomllib
p = tomllib.load(open("/repo/ai-service/pyproject.toml", "rb"))["project"]
reqs = p["dependencies"] + [r for group in p.get("optional-dependencies", {}).values() for r in group]  # every optional group: dev, langgraph
open("/tmp/reqs.txt", "w").write("\n".join(reqs) + "\n")
PY
mkdir -p /deps/wheels
pip download --only-binary=:all: -r /tmp/reqs.txt setuptools wheel -d /deps/wheels
EOF
)
py_rc=0
docker run --rm --user "$UIDGID" --memory=2g -e HOME=/tmp \
  -v "$VOL":/deps -v "$REPO":/repo:ro \
  "$PY_IMAGE" sh -c "$PY_INNER" || py_rc=$?

echo "== summary =="
docker run --rm -v "$VOL":/deps:ro "$GO_IMAGE" du -sh /deps/mod /deps/wheels || true
echo "go step exit=$go_rc   python step exit=$py_rc"
if [ "$go_rc" -eq 0 ] && [ "$py_rc" -eq 0 ]; then
  if [ "$ONLY" = python ]; then echo "OK - Python wheels only; nothing to commit"; else echo "OK - now commit infra/deps/go-resolved.txt"; fi
fi
exit $(( go_rc != 0 || py_rc != 0 ))