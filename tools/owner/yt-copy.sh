#!/usr/bin/env bash
# yt-copy.sh a1|a2|a3|a4 [lines]  - copy the last lines of that agent's tmux pane to the Windows clipboard (read-only).
# The panes are marked with @agent by yt-up.sh. Default: the last 150 lines. Then paste into the chat with Ctrl+V.
set -euo pipefail
a="${1:?usage: yt-copy.sh a1|a2|a3|a4 [lines]}"; n="${2:-150}"
p=$(tmux list-panes -a -F '#{pane_id} #{@agent}' | awk -v a="$a" '$2 == a {print $1; exit}')
[ -n "$p" ] || { echo "no tmux pane is marked $a (was the session started with yt-up.sh?)"; exit 1; }
# -J joins wrapped lines; trailing spaces and empty lines at the end are removed
out=$(tmux capture-pane -p -J -t "$p" -S "-$n" | sed 's/[[:space:]]*$//' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}')
if [ -n "${YT_COPY_STDOUT:-}" ]; then printf '%s\n' "$out"; exit 0; fi
printf '== %s, last %s lines ==\n%s\n' "$a" "$n" "$out" | iconv -f UTF-8 -t UTF-16LE | clip.exe
echo "copied $(printf '%s\n' "$out" | wc -l) lines of $a to the clipboard: paste with Ctrl+V"
