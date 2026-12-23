#!/usr/bin/env bash
# yt-next.sh a1|a2|a3|a4 - sync that agent's clone if its PR was just merged, then start its next feature in its tmux pane.
# It types `/clear` and `/next-feature aN` into the pane for you. If the sync refuses, nothing is typed and nothing changed.
set -euo pipefail
a="${1:?usage: yt-next.sh a1|a2|a3|a4}"
W="$HOME/yourtrust-work"
p=$(tmux list-panes -a -F '#{pane_id} #{@agent}' | awk -v a="$a" '$2 == a {print $1; exit}')
[ -n "$p" ] || { echo "no tmux pane is marked $a (start the session with yt-up.sh). Nothing was changed."; exit 1; }
d="$W/$a/repo"
git -C "$d" fetch -q origin --prune
scr=$(tmux capture-pane -p -t "$p" -S -25)
if printf '%s' "$scr" | grep -q "esc to interrupt"; then
  echo "$a is working right now. Nothing was changed."; exit 1
fi
# a question menu or an interrupted turn: /clear would throw the question away
if printf '%s' "$scr" | grep -qE "❯ [0-9]+\. |[0-9]+\. Type something else|What should Claude do instead"; then
  echo "$a is waiting for YOUR answer in its pane (yt-copy.sh $a 60 shows it). Answer it first. Nothing was changed."; exit 1
fi
if [ -z "$(git -C "$d" status --porcelain)" ] && [ "$(git -C "$d" branch --show-current)" != main ] \
   && git -C "$d" merge-base --is-ancestor HEAD origin/main; then
  echo "$a has nothing to sync (its branch is already inside main): only starting the next feature"
else
  "$W/yt-sync.sh" "$a"                              # refuses (exit 1) when the PR is not merged or the agent is working
fi
tmux send-keys -t "$p" Escape                       # close any half-typed input in the agent window
sleep 1
tmux send-keys -t "$p" -l "/clear"; tmux send-keys -t "$p" Enter
sleep 3
tmux send-keys -t "$p" -l "/next-feature $a"; tmux send-keys -t "$p" Enter
echo "$a: synced and /next-feature $a sent. Check its pane in a minute (yt-copy.sh $a 30)."
