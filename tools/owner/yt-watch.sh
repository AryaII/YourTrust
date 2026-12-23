#!/usr/bin/env bash
# 监控面板：每 10 秒刷新四个 agent 的状态；每 15 分钟查一次 PR（GitHub 接口有次数限制）
W="$HOME/yourtrust-work"
export GIT_OPTIONAL_LOCKS=0                         # 只读查看，不抢 agent 的 git 锁
declare -A sum since rung                           # 记住每个分屏上次的画面
last_pr=0; prs="(还没查)"
while true; do
  now=$(date +%s)
  if (( now - last_pr >= 900 )); then               # 到点了才查 PR
    prs=$("$W/yt-status.sh" 2>&1 | sed '/^=== clones/,$d'); last_pr=$now
  fi
  mem=$(docker stats --no-stream --format '{{.ID}} {{.MemUsage}}' 2>/dev/null)
  out="$(date +%T)   切换窗口：Ctrl+b 再按 0=agent 1=监控 2=终端"$'\n\n'
  for a in a1 a2 a3 a4; do
    d="$W/$a/repo"
    # 分屏画面有没有在变：在变说明在干活，不变说明做完了或在等你
    pane=$(tmux list-panes -a -F '#{pane_id} #{@agent}' 2>/dev/null | awk -v a="$a" '$2==a {print $1; exit}')
    state="没有分屏"
    if [ -n "$pane" ]; then
      h=$(tmux capture-pane -p -t "$pane" | cksum)
      if [ "$h" != "${sum[$a]:-}" ]; then sum[$a]=$h; since[$a]=$now; rung[$a]=0; fi
      still=$(( now - since[$a] ))
      if (( still < 30 )); then state="● 在动"
      else
        state="○ 静止 $((still/60)) 分 $((still%60)) 秒，去看一眼"
        if (( still >= 90 && rung[$a] == 0 )); then printf '\a'; rung[$a]=1; fi   # 响一声
      fi
    fi
    cid=$(docker ps -a --filter label=devcontainer.local_folder --format '{{.ID}} {{.Label "devcontainer.local_folder"}}' \
      | tr '\\' '/' | awk -v s="/yourtrust-work/$a/repo" 'substr($0, length($0)-length(s)+1) == s {print $1; exit}')
    m="-"; [ -n "$cid" ] && m=$(echo "$mem" | awk -v id="${cid:0:12}" '$1==id {print $2}')
    out+="$a  $state   内存 ${m:--}"$'\n'
    if [ -d "$d/.git" ]; then
      g=(git -C "$d" -c core.fsmonitor=false)
      out+="    分支 $("${g[@]}" branch --show-current)，未提交 $("${g[@]}" status --porcelain | wc -l) 个文件"$'\n'
      out+="    最新提交 $("${g[@]}" log -1 --format='%ar  %s' | cut -c1-90)"$'\n'
    else
      out+="    还没有克隆"$'\n'
    fi
  done
  out+=$'\n'"中间件："$'\n'"$(docker ps --filter name=yourtrust- --format '    {{.Names}}  {{.Status}}' 2>/dev/null)"$'\n'
  out+="WSL 可用内存：$(free -h | awk '/^Mem:/ {print $7}')"$'\n\n'
  out+="$prs"
  clear; printf '%s\n' "$out"
  sleep 10
done
