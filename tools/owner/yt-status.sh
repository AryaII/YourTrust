#!/usr/bin/env bash
# yt-status.sh - read-only status: CI of main, open PRs with their 8 checks and size, recently merged PRs, each clone.
# No token needed (public repo; the unauthenticated GitHub API allows 60 calls per hour, one run uses about 4 + 3 per open PR).
set -u
W="${YT_WORK:-$HOME/yourtrust-work}"
export YT_PRFILE; YT_PRFILE=$(mktemp)
python3 - <<'PY'
import json, os, sys, time, urllib.request
API = os.environ.get("YT_API", "https://api.github.com/repos/AryaII/YourTrust")
REQUIRED = ["contract", "db", "server", "ai-service", "web", "extension", "secrets", "compose-smoke"]
OK = ("success", "skipped", "neutral")

def get(path):
    req = urllib.request.Request(API + path, headers={"Accept": "application/vnd.github+json", "User-Agent": "yt-status"})
    with urllib.request.urlopen(req, timeout=25) as f:
        return json.load(f)

def checks(sha):
    """(good, bad, running, missing) of the 8 required checks on one commit; the newest run of each name counts."""
    latest = {}
    for r in get(f"/commits/{sha}/check-runs?per_page=100")["check_runs"]:
        if r["name"] not in latest or r["id"] > latest[r["name"]]["id"]:
            latest[r["name"]] = r
    good, bad, running, missing = 0, [], [], []
    for name in REQUIRED:
        r = latest.get(name)
        if r is None:
            missing.append(name)
        elif r["status"] != "completed":
            running.append(name)
        elif r["conclusion"] in OK:
            good += 1
        else:
            bad.append(f'{name}={r["conclusion"]}')
    return good, bad, running, missing

# Paths where a wrong change is costly or hard to undo: such a PR is looked at by Claude before the merge.
SENSITIVE = ("db/migrations/", "infra/", "docker-compose", "Makefile", ".env", ".github/", ".claude/", "api/", "events/",
             "AGENTS.md", "server/Dockerfile", "web/Dockerfile", "ai-service/Dockerfile", "web/nginx-static.conf")
AGENT = {"agent/a-ledger": "a1", "agent/b-content": "a2", "agent/d-ai": "a3", "agent/c-frontend": "a4"}

def pr_files(n):
    """(sensitive paths, new CI-* ids) of a PR; at most 300 files are read."""
    sens, ids = [], []
    for page in (1, 2, 3):
        fs = get(f"/pulls/{n}/files?per_page=100&page={page}")
        for f in fs:
            name = f["filename"]
            if name.startswith(SENSITIVE) or name in SENSITIVE:
                sens.append(name)
            if name == "docs/contract-issues.md":
                for line in (f.get("patch") or "").split("\n"):
                    if line.startswith("+### CI-"):
                        ids.append(line[5:].split(" ")[0])
        if len(fs) < 100:
            break
    return sens, ids

try:
    main_sha = get("/commits/main")["sha"]
    prs = get("/pulls?state=open&per_page=30")
except Exception as e:
    sys.exit(f"cannot reach the GitHub API: {e}")

# main first: compose-smoke always runs here, and a PR can be green while main is red
good, bad, running, missing = checks(main_sha)
print(f"=== main {main_sha[:7]} checks={good}/8")
if bad:
    print("    -> MAIN IS RED: " + ", ".join(bad) + "  (fix main before merging anything else; send Claude the log)")
elif running or missing:
    print("    -> still running: " + ", ".join(running + [m + "(not started)" for m in missing]))
else:
    print("    -> green")

rows = []
for p in prs:
    n = p["number"]
    d = get(f"/pulls/{n}")
    if d.get("mergeable_state") == "unknown":
        time.sleep(3)
        d = get(f"/pulls/{n}")
    sha = d["head"]["sha"]
    good, bad, running, missing = checks(sha)
    state = d.get("mergeable_state", "?")
    files = d.get("changed_files", -1)
    if files == 0:
        verdict = "EMPTY: 0 files changed. Do NOT merge: the agent's commits are on another branch; tell Claude"
    elif state == "dirty":
        verdict = "CONFLICT: agent PR -> tell the agent to merge origin/main (no force-push); owner PR -> tell Claude"
    elif bad:
        verdict = "RED: " + ", ".join(bad)
    elif running or missing:
        verdict = "WAIT: " + ", ".join(running + [m + "(not started)" for m in missing])
    else:
        sens, ids = pr_files(n)
        ag = AGENT.get(p["head"]["ref"])
        after = f"; then: yt-next.sh {ag}" if ag else ""
        note = f"; after merging tell Claude: #{n} has {', '.join(ids)}" if ids else ""
        if sens:
            verdict = ("ASK CLAUDE FIRST (send only the PR number): touches " + ", ".join(sens[:4])
                       + (" ..." if len(sens) > 4 else "") + note)
        else:
            verdict = "MERGE NOW (Squash and merge, Delete branch)" + after + note
    branch = p["head"]["ref"]
    size = f'files={files} +{d.get("additions", "?")}/-{d.get("deletions", "?")}'
    rows.append((0 if branch.startswith("owner/") else 1, n, branch, sha[:7], good, state, size, verdict, p["title"]))

with open(os.environ["YT_PRFILE"], "w") as f:
    for r in rows:
        f.write(f"{r[2]} {r[1]} {r[7].split(':')[0].split(' (')[0]}\n")
rows.sort()
print("=== open PRs (owner PRs first, then by number)")
if not rows:
    print("(none)")
for _, n, branch, sha, good, state, size, verdict, title in rows:
    print(f"#{n} {branch} head={sha} checks={good}/8 state={state} {size}")
    print(f"    {title[:90]}")
    print(f"    -> {verdict}")
print("note: state=blocked is normal (a review is required; you merge as admin once the 8 checks are green).")
print("=== last merged")
for p in get("/pulls?state=closed&sort=updated&direction=desc&per_page=6"):
    if p.get("merged_at"):
        print(f'#{p["number"]} {p["merged_at"][:16]} {p["title"][:80]}')
PY
echo "=== clones (after fetch)"
for a in owner a1 a2 a3 a4; do
  d="$W/$a/repo"
  [ -d "$d/.git" ] || { echo "$a: no clone"; continue; }
  git -C "$d" fetch -q origin --prune 2>&1 | head -1
  br=$(git -C "$d" branch --show-current)
  counts=$(git -C "$d" rev-list --left-right --count "HEAD...origin/main" 2>/dev/null | tr '\t' ' ')
  dirty=$(git -C "$d" status --porcelain | wc -l)
  echo "$a: branch=$br tip=$(git -C "$d" rev-parse --short=7 HEAD) ahead/behind main=[$counts] uncommitted=$dirty"
  if [ "$a" != owner ] && [ "$br" = main ]; then
    echo "    !! $a is on main (an agent must be on its own branch). Press Esc in its window, change nothing, tell Claude."
  fi
done
echo "(after a squash merge an agent clone shows ahead>0 and behind>0 until you run yt-sync.sh <agent>)"
# ── the board: one line per agent, with the one thing to do ─────────────────────────────────────────────────────────
echo "=== WHAT TO DO NOW (one line per agent)"
for a in a1 a2 a3 a4; do
  d="$W/$a/repo"; [ -d "$d/.git" ] || continue
  case "$a" in a1) br=agent/a-ledger ;; a2) br=agent/b-content ;; a3) br=agent/d-ai ;; a4) br=agent/c-frontend ;; esac
  cur=$(git -C "$d" branch --show-current)
  dirty=$(git -C "$d" status --porcelain | wc -l)
  ahead=$(git -C "$d" rev-list --count origin/main..HEAD 2>/dev/null || echo 0)
  pr=$(awk -v b="$br" 'index($1, b) == 1 {print "#" $2 " " $3 " " $4; exit}' "$YT_PRFILE" 2>/dev/null)
  busy=no
  pane=$(tmux list-panes -a -F '#{pane_id} #{@agent}' 2>/dev/null | awk -v a="$a" '$2 == a {print $1; exit}')
  scr=""; [ -n "$pane" ] && scr=$(tmux capture-pane -p -t "$pane" -S -25 2>/dev/null)
  if printf '%s' "$scr" | grep -q "esc to interrupt"; then busy=yes
  elif printf '%s' "$scr" | grep -qE "❯ [0-9]+\. |[0-9]+\. Type something else|What should Claude do instead"; then busy=asks; fi
  # is everything on this branch already in main? (true after a squash merge, before the sync)
  merged=no
  t=$(git -C "$d" merge-tree --write-tree HEAD origin/main 2>/dev/null | head -1) || t=""
  [ -n "$t" ] && [ "$t" = "$(git -C "$d" rev-parse 'origin/main^{tree}')" ] && merged=yes
  if [ "$cur" = main ]; then msg="!! ON MAIN: press Esc in its pane, change nothing, tell Claude"
  elif [ "$busy" = yes ]; then msg="WORKING: leave it alone"
  elif [ "$busy" = asks ]; then msg="WAITING FOR YOUR ANSWER: run yt-copy.sh $a 60 and paste to Claude (do not run yt-next.sh)"
  elif [ -n "$pr" ]; then msg="PR $pr: see the verdict above"
  elif [ "$dirty" -gt 0 ]; then msg="STOPPED WITH UNCOMMITTED WORK: run yt-copy.sh $a 60 and paste to Claude"
  elif [ "$ahead" -gt 0 ] && [ "$merged" = yes ]; then msg="MERGED, NOT SYNCED: run yt-next.sh $a"
  elif [ "$ahead" -gt 0 ]; then msg="HAS COMMITS BUT NO PR YET: wait a few minutes; if it stays, run yt-copy.sh $a 60 and paste to Claude"
  else msg="IDLE AND UP TO DATE: run yt-next.sh $a (starts the next feature)"
  fi
  echo "$a: $msg"
done
rm -f "$YT_PRFILE"
