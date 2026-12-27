#!/usr/bin/env bash
# yt-sync.sh a1|a2|a3|a4 - after the agent's PR is squash-merged: put its clone on the new main and recreate its branch.
# Every check runs BEFORE anything is changed: when it refuses, the clone is exactly as it was (same branch, same files).
# Run it only while the agent is idle (before /next-feature), never while the agent is working.
set -euo pipefail
a="${1:?usage: yt-sync.sh a1|a2|a3|a4}"
case "$a" in
  a1) br=agent/a-ledger ;;
  a2) br=agent/b-content ;;
  a3) br=agent/d-ai ;;
  a4) br=agent/c-frontend ;;
  *) echo "unknown agent: $a"; exit 2 ;;
esac
cd "$HOME/yourtrust-work/$a/repo"
API="${YT_API:-https://api.github.com/repos/AryaII/YourTrust}"
git fetch origin --prune
# checks first: nothing is switched, merged or deleted until all of them pass
test -z "$(git status --porcelain)" || { echo "clone is not clean (is the agent working?): stop. Nothing was changed."; exit 1; }
tip=$(git rev-parse "$br")
if [ "$tip" = "$(git rev-parse origin/main)" ]; then echo "$a is already synced: $br is at the newest main. Nothing to do."; exit 0; fi
# the merged PR must be the one whose head is exactly this clone's branch tip (not just the newest closed PR),
# or one whose head contains this tip (after "Update branch" on GitHub, 2026-12-27)
info=$(python3 - "$API" "$br" "$tip" <<'PY'
import json, sys, urllib.parse, urllib.request
api, br, tip = sys.argv[1], sys.argv[2], sys.argv[3]
def get(path):
    req = urllib.request.Request(api + path, headers={"Accept": "application/vnd.github+json", "User-Agent": "yt-sync"})
    return json.load(urllib.request.urlopen(req, timeout=25))
h = urllib.parse.quote("AryaII:" + br)
closed = get("/pulls?state=closed&sort=updated&direction=desc&per_page=10&head=" + h)
for p in closed:
    if p["head"]["sha"] == tip:
        print("MERGED" if p.get("merged_at") else "CLOSED", p["number"]); break
else:
    for p in get("/pulls?state=open&per_page=10&head=" + h):
        if p["head"]["sha"] == tip:
            print("OPEN", p["number"]); break
    else:
        merged = [p for p in closed if p.get("merged_at")]   # newest merged PR of this branch: its head may be ahead of the clone
        print("BEHIND" if merged else "NONE", merged[0]["number"] if merged else (closed[0]["number"] if closed else 0))
PY
)
state=${info% *}; num=${info#* }
case "$state" in
  MERGED) ;;
  BEHIND) # "Update branch" was clicked on GitHub: the merged PR's head = this clone's tip + a merge of main made on GitHub.
          # Safe to sync only when every local commit is inside that merged PR.
          git fetch -q origin "refs/pull/$num/head" || { echo "cannot read PR #$num from GitHub: run this again. Nothing was changed."; exit 1; }
          git merge-base --is-ancestor "$tip" FETCH_HEAD || { echo "local $br has commits that are not in the merged PR #$num (the agent has work in no PR yet): ask Claude. Nothing was changed."; exit 1; }
          echo "PR #$num was merged after 'Update branch' on GitHub; every local commit is inside it." ;;
  OPEN)   echo "PR #$num is still open: merge it first (Squash and merge, Delete branch). Nothing was changed."; exit 1 ;;
  CLOSED) echo "PR #$num was closed without merging: ask Claude. Nothing was changed."; exit 1 ;;
  *)      echo "no PR has the head ${tip:0:7} of local $br (newest closed PR of this branch: #$num). Either the agent has commits that are in no PR yet, or GitHub has not listed the merge yet: wait a minute and run this again; if it repeats, ask Claude. Nothing was changed."; exit 1 ;;
esac
git switch main
git merge --ff-only origin/main
git branch -D "$br"
git switch -c "$br"
git log --oneline -1
echo "PR #$num synced. remote branch (must be empty): [$(git ls-remote --heads origin "$br")]"
echo "next, in the agent's claude window: /clear then /next-feature $a"
