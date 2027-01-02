#!/usr/bin/env bash
# yt-warm.sh：在宿主机上重新下载离线依赖（给四个 agent 的沙箱用），需要能上网
#   用法：yt-warm.sh python   只下 Python 包（快，不改仓库里的文件）
#         yt-warm.sh all      Go 和 Python 都下（慢；可能改 infra/deps/go-resolved.txt，改了就开分支提交）
# 不需要重建镜像，也不需要重建 agent 的容器：容器只读挂载同一个 Docker 卷 yt-deps，下载完就能看到
set -euo pipefail
W="$HOME/yourtrust-work"; R="${YT_OWNER_REPO:-$W/owner/repo}"; LOG="$W/logs"   # 工作目录、owner 克隆、日志目录
mode="${1:-}"                                                # 第一个参数：python 或 all
case "$mode" in python|all) ;; *) echo "用法：yt-warm.sh python（只下 Python 包）或 yt-warm.sh all（Go 和 Python 都下）。什么都没改。"; exit 1 ;; esac
mkdir -p "$LOG"; cd "$R"                                     # 建日志目录，进入 owner 克隆
[ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
[ "$(git branch --show-current)" = main ] || { echo "现在不在 main 上（在 $(git branch --show-current)）。先运行 yt-patch.sh back 回到 main。什么都没改。"; exit 1; }
echo "[1/3] 更新 main（最多等 60 秒）"
timeout 60 git fetch -q origin --prune || { echo "连不上 GitHub。什么都没改，过一会儿再运行。"; exit 1; }
git merge -q --ff-only origin/main || { echo "本地 main 不能快进到远程。什么都没改，把这句话发给 Claude。"; exit 1; }
grep -q 'WARM_ONLY' infra/deps/warm.sh || { echo "main 上的 warm.sh 还是旧的（契约 37 还没合并）。什么都没改。"; exit 1; }
t=$(date +%m%d-%H%M)                                         # 日志文件名里的时间
echo "[2/3] 下载依赖（$mode；完整输出在 $LOG/warm-$t.log；python 一般几分钟，all 可能二三十分钟）"
run_warm() { if [ -n "${YT_WARM_CMD:-}" ]; then WARM_ONLY="$mode" "$YT_WARM_CMD"; else WARM_ONLY="$mode" bash infra/deps/warm.sh; fi; }   # YT_WARM_CMD 只在演练时用
if run_warm > "$LOG/warm-$t.log" 2>&1; then
  tail -4 "$LOG/warm-$t.log" | sed 's/^/      /'            # 成功：显示最后几行（各目录大小和两步的退出码）
else
  tail -15 "$LOG/warm-$t.log"                                # 失败：显示最后 15 行
  git checkout -q -- infra/deps/go-resolved.txt 2>/dev/null || true   # 失败时把可能写了一半的清单文件还原
  echo "下载失败（多半是网络）。仓库没有留下改动；已经下好的包还在。把上面这几行发给 Claude，或网络好了再运行一次。"; exit 1
fi
echo "[3/3] 检查结果"
changed=$(git status --porcelain | awk '{print $NF}')        # warm 之后仓库里变了的文件
if [ -z "$changed" ]; then
  echo "      仓库里没有文件变化，不用提交。"
elif [ "$changed" = "infra/deps/go-resolved.txt" ]; then      # 只有 Go 依赖清单变了：开分支提交它
  b="owner/deps-$t"
  git switch -q -c "$b"; git add infra/deps/go-resolved.txt
  git commit -q -m "deps: go-resolved.txt after warm.sh"
  echo "      Go 依赖清单变了，已提交到新分支 $b。变化："
  git show --format= --unified=0 HEAD -- infra/deps/go-resolved.txt | grep -E '^[+-][^+-]' | sed 's/^/      /'
  echo "      剩下的要你来做：在 VS Code 里点 Publish Branch，开 PR，标题用：deps: go-resolved.txt after warm.sh"
  echo "      发布后运行 yt-patch.sh back 回到 main。PR 合并后运行 yt-merged.sh，agent 才会看到新的版本清单。"
else
  echo "      出现了没预料到的文件变化，没有提交。把下面这几行发给 Claude："; git status --short; exit 1
fi
n=$(docker run --rm -v yt-deps:/deps:ro python:3.12-slim sh -c 'ls /deps/wheels 2>/dev/null | grep -i -c "^langgraph-" || true' 2>/dev/null || echo "?")
echo "      卷 yt-deps 里 langgraph 的包：$n 个（1 个或更多就可以让 a3 开始；显示 ? 表示没查成）"
echo "完成。"
