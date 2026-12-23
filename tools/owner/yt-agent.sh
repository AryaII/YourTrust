#!/usr/bin/env bash
# 用法：yt-agent.sh a1|a2|a3|a4 [claude 的参数，例如 -c 表示接着上次对话]
# 在普通 WSL 终端里运行一个 agent，不开 VS Code 窗口（省内存）。
set -euo pipefail                                   # 任何一步失败就停
a="${1:?usage: yt-agent.sh a1|a2|a3|a4}"; shift     # 第一个参数是 agent 名
case "$a" in                                        # 按工作类型给内存上限
  a1|a2) mem=3500m ;;                               # Go：编译和 -race 测试最吃内存
  a3)    mem=2g ;;                                  # Python
  a4)    mem=3g ;;                                  # Node：vite、vitest
  *) echo "unknown agent: $a"; exit 2 ;;
esac
# 按容器标签找到这个克隆的容器。标签里可能是 Windows 写法（\\wsl.localhost\...\a1\repo），
# 所以先把反斜杠换成斜杠，再比对路径结尾
cid=$(docker ps -a --filter label=devcontainer.local_folder --format '{{.ID}} {{.Label "devcontainer.local_folder"}}' \
  | tr '\\' '/' | awk -v s="/yourtrust-work/$a/repo" 'substr($0, length($0)-length(s)+1) == s {print $1; exit}')
[ -n "$cid" ] || { echo "没找到 $a 的容器：先用 VS Code 做一次 Reopen in Container"; exit 1; }
docker start "$cid" >/dev/null                      # 已经在跑就什么都不做
# 容器里已经有 claude 在跑就停下：两个 agent 改同一个克隆会互相覆盖
if docker exec "$cid" pgrep -x claude >/dev/null 2>&1; then
  echo "$a 里已经有一个 claude 在跑。先关掉它的 VS Code 窗口；还不行就运行：docker restart $cid"; exit 1
fi
docker update --memory="$mem" --memory-swap=6g "$cid" >/dev/null   # 改内存上限，不用重建
docker exec -u root "$cid" chown -R vscode:vscode /home/vscode/.claude      # 修登录目录的属主
# docker start 不会自动开防火墙，这里必须补跑；自检不过就停在这里
docker exec -u vscode "$cid" sudo /usr/local/sbin/yt-init-firewall.sh
docker exec -u vscode -w /workspace "$cid" git ls-remote origin HEAD   # 确认连得上 GitHub
# 进容器启动 claude（PATH 要手动补上离线工具目录）
exec docker exec -it -u vscode -w /workspace -e TERM=xterm-256color -e LANG=C.UTF-8 "$cid" bash -c 'PATH=/opt/yt-deps/bin:$PATH exec claude "$@"' claude "$@"
