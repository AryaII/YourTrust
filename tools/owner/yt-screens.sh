#!/usr/bin/env bash
# yt-screens.sh - write the screenshots of the built pages (make screens) for the owner clone, inside a container.
# Use it after merging a PR that changes a page. The host needs only Docker: the official Playwright image has
# Node 22, Chromium and the Chinese fonts (the host's own Node is not used).
# It changes only docs/screens/*.png in the working tree; it does not commit or push.
set -euo pipefail
W="$HOME/yourtrust-work"
R="${1:-$W/owner/repo}"                                    # the clone to take screenshots of (default: the owner clone)
IMG="mcr.microsoft.com/playwright:v1.49.1-noble"           # same version as @playwright/test in web/package.json
cd "$R"
[ -f web/screens/screens.spec.ts ] || { echo "no web/screens/screens.spec.ts here: is $R up to date with main?"; exit 1; }
docker image inspect "$IMG" >/dev/null 2>&1 || { echo "[0/2] $(date +%T) pulling $IMG (about 2 GB, once)"; docker pull "$IMG"; }
echo "[1/2] $(date +%T) dependencies (npm ci only where node_modules is missing), two builds, screenshots (minutes)"
docker run --rm --ipc=host -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$R":/w -w /w/web "$IMG" bash -c '
    [ -d node_modules ] || npm ci --no-audit --no-fund
    [ -d ../extension/node_modules ] || (cd ../extension && npm ci --no-audit --no-fund)
    npm run screens'
echo "[2/2] $(date +%T) pictures that changed (empty = no page looks different):"
git status --short docs/screens
echo "next: commit docs/screens on a branch owner/screens-N, publish it in VS Code, open the PR, switch back to main"
