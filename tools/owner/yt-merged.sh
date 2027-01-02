#!/usr/bin/env bash
# yt-merged.sh - PR 合并之后，负责人克隆要做的事，一条命令做完：
#   更新 main → 有新迁移就 make migrate → 代码或基础设施有改动就 make up 和 make smoke → 需要时截图（yt-shots.sh）
#   yt-merged.sh         只做有必要的步骤（按上次运行之后 main 上改了什么来判断）
#   yt-merged.sh all     每一步都做
#   加 -y                不询问“会重启服务，是否继续”
# 任何一步失败就停下，后面的步骤不做。完整输出存在 ~/yourtrust-work/logs/ 里。
set -euo pipefail
W="$HOME/yourtrust-work"                                   # 工作目录
R="${YT_OWNER_REPO:-$W/owner/repo}"                        # 负责人克隆
STATE="$W/.yt-merged-last"                                 # 记住上次处理到哪个提交
LOG="$W/logs"; mkdir -p "$LOG"                             # 日志目录
all=no; yes=no
for arg in "$@"; do case "$arg" in all) all=yes;; -y) yes=yes;; *) echo "用法：yt-merged.sh [all] [-y]"; exit 1;; esac; done
cd "$R"

cur=$(git branch --show-current)                           # 现在所在的分支
[ "$cur" = main ] || { echo "现在在分支 $cur 上，不在 main。先把这个分支的事做完再运行。什么都没改。"; exit 1; }
[ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
timeout 60 git fetch -q origin --prune || { echo "连不上 GitHub（60 秒没有回应）。什么都没改，过一会儿再运行。"; exit 1; }   # 刷新远程的最新位置
git merge -q --ff-only origin/main || { echo "本地 main 不能快进到远程（本地 main 上有多余的提交）。什么都没改，把这句话发给 Claude。"; exit 1; }
head=$(git rev-parse HEAD)                                 # 更新后的 main
echo "[1/5] main 已是最新：$(git log -1 --format='%h %s' | cut -c1-90)"

from=""                                                    # 上次处理到的提交；没有记录或记录失效时为空
if [ -f "$STATE" ] && git cat-file -e "$(cat "$STATE")^{commit}" 2>/dev/null && git merge-base --is-ancestor "$(cat "$STATE")" HEAD; then from=$(cat "$STATE"); fi
changed() { [ -n "$from" ] && [ -z "$(git diff --name-only "$from" HEAD -- "$@" | head -1)" ] && return 1; return 0; }   # 这些路径在上次之后有没有改动（没有记录时算有）
need_migrate=no; need_up=no
if [ "$all" = yes ]; then need_migrate=yes; need_up=yes; else
  if changed db/migrations; then need_migrate=yes; fi
  if changed server ai-service web extension infra docker-compose.yml Makefile .env.example events db/migrations; then need_up=yes; fi
fi
if [ -n "$from" ] && [ "$from" = "$head" ] && [ "$all" = no ]; then
  echo "上次运行之后 main 没有新提交。只检查截图。"; need_migrate=no; need_up=no
elif [ -n "$from" ]; then
  echo "      上次运行之后合并了 $(git rev-list --count "$from"..HEAD) 个提交。"
fi

if [ "$need_up" = yes ] && [ "$yes" = no ]; then           # 重启会打断浏览器里的测试，先问一句
  read -r -p "接下来会重新构建并重启 server、web 等服务，浏览器里正在做的测试会中断。继续吗？[y/N] " ans
  [ "$ans" = y ] || [ "$ans" = Y ] || { echo "已取消。main 已更新，其他什么都没做；准备好后再运行一次。"; exit 1; }
fi

t=$(date +%m%d-%H%M)                                       # 日志文件名里的时间
if [ "$need_migrate" = yes ]; then
  echo "[2/5] make migrate（执行新的数据库迁移）"
  make migrate > "$LOG/migrate-$t.log" 2>&1 || { tail -15 "$LOG/migrate-$t.log"; echo "make migrate 失败。后面的步骤没有做。把上面这几行发给 Claude（完整输出在 $LOG/migrate-$t.log，里面可能有配置信息，不要整份粘贴）。"; exit 1; }
  tail -3 "$LOG/migrate-$t.log"
else echo "[2/5] 没有新的迁移，跳过 make migrate"; fi

if [ "$need_up" = yes ]; then
  echo "[3/5] make up（重新构建并启动，要几分钟；完整输出在 $LOG/up-$t.log）"
  make up > "$LOG/up-$t.log" 2>&1 || { tail -25 "$LOG/up-$t.log"; echo "make up 失败。后面的步骤没有做。把上面这几行发给 Claude（完整输出在 $LOG/up-$t.log，里面可能有配置信息，不要整份粘贴）。"; exit 1; }
  echo "      启动完成"
  echo "[4/5] make smoke（冒烟）"
  make smoke > "$LOG/smoke-$t.log" 2>&1 && ok=yes || ok=no
  grep -E "FAIL|WARN|smoke:" "$LOG/smoke-$t.log" || true   # 只显示关键行
  [ "$ok" = yes ] || { echo "冒烟没有通过。截图没有做，进度也没有记录（修好后再运行会重做）。把上面这几行发给 Claude（完整输出在 $LOG/smoke-$t.log，里面可能有配置信息，不要整份粘贴）。"; exit 1; }
else echo "[3/5] 代码和基础设施没有改动，跳过 make up"; echo "[4/5] 跳过 make smoke"; fi

echo "$head" > "$STATE"                                    # 到这里都成功了，记住处理到的提交
echo "[5/5] 截图（先判断要不要截；要截的话还需要几分钟）"
"$W/yt-shots.sh"
