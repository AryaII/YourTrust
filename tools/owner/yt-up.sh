#!/usr/bin/env bash
# 用法：yt-up.sh   一条命令：开中间件 + 四个 agent（2×2 分屏）+ 监控窗口
set -euo pipefail                                   # 任何一步失败就停
S=yt                                                # tmux 会话名
W="$HOME/yourtrust-work"                            # 工作目录
command -v tmux >/dev/null || { echo "先装 tmux：sudo apt-get install -y tmux"; exit 1; }
for s in postgres redis kafka minio elasticsearch; do   # 把共享中间件开起来（含 ES）
  docker start "yourtrust-$s-1" >/dev/null 2>&1 || echo "$s 没起来：到 owner 仓库运行 make infra-up"
done
# 会话已经存在就直接接回去，不重复开 agent
if tmux has-session -t "$S" 2>/dev/null; then exec tmux attach -t "$S"; fi
p1=$(tmux new-session -d -s "$S" -n agents -x 200 -y 50 -P -F '#{pane_id}')   # 左上
tmux set -g history-limit 20000                     # 每个分屏多保留一些历史
p2=$(tmux split-window -h -t "$p1" -P -F '#{pane_id}')   # 右上
p3=$(tmux split-window -v -t "$p1" -P -F '#{pane_id}')   # 左下
p4=$(tmux split-window -v -t "$p2" -P -F '#{pane_id}')   # 右下
tmux set -g mouse on                                # 可以用鼠标点分屏、滚动
tmux set -g pane-border-status top                  # 分屏顶上显示名字
tmux set -g pane-border-format ' #{@agent} '
i=1
for p in "$p1" "$p2" "$p3" "$p4"; do                # 依次启动 a1 到 a4
  tmux set -p -t "$p" @agent "a$i"                  # 给分屏做标记，监控脚本靠它认人
  # 先接着上次对话；没有上次对话就开新的
  tmux send-keys -t "$p" "$W/yt-agent.sh a$i -c || $W/yt-agent.sh a$i" Enter
  i=$((i+1))
done
tmux new-window -d -t "$S" -n watch "$W/yt-watch.sh"    # 监控窗口
tmux new-window -d -t "$S" -n cmd                       # 空终端，用来跑 yt-sync 等
[ -n "${YT_NOATTACH:-}" ] && exit 0                 # 测试时不进入界面
exec tmux attach -t "$S"
