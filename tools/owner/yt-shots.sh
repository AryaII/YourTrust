#!/usr/bin/env bash
# yt-shots.sh - 一条命令完成“截图 PR”在本机能做的全部步骤（负责人克隆）。
#   yt-shots.sh          页面有改动才做：更新 main、开分支 owner/screens-N、截图、提交；没有改动就什么都不做
#   yt-shots.sh check    只判断要不要截图（只读）；需要时退出码 0，不需要时退出码 1
#   yt-shots.sh force    不管有没有改动都重新截图
#   yt-shots.sh back     发布分支、开好 PR 之后用：回到 main
# 它不推送：推送只在 VS Code 里点 Publish Branch（规则不变）。任何一步不满足条件就停下，不改任何东西。
set -euo pipefail
W="$HOME/yourtrust-work"                                   # 工作目录
R="${YT_OWNER_REPO:-$W/owner/repo}"                        # 负责人克隆
SHOOT="${YT_SHOTS_CMD:-$W/yt-screens.sh}"                  # 真正截图的脚本（在容器里跑）
PAGES=(web/src web/screens web/index.html extension/src ':!web/src/api/schema.d.ts')   # 这些路径有改动，页面才可能变样；生成的类型文件不算
mode="${1:-run}"
cd "$R"

if [ "$mode" = back ]; then                                # 回到 main
  [ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
  git switch -q main && echo "已回到 main。"
  exit 0
fi

[ "$mode" = check ] || echo "    正在查看 GitHub 上的最新状态（最多等 60 秒）"
timeout 60 git fetch -q origin --prune || { echo "连不上 GitHub（60 秒没有回应）。什么都没改，过一会儿再运行。"; exit 1; }   # 刷新远程的最新位置（只读）；网络不通时不再一直卡住
last=$(git log -1 --format=%H origin/main -- docs/screens) # main 上最后一次改截图的提交
since=$(git log --format='  %h %s' "$last"..origin/main -- "${PAGES[@]}" | cut -c1-110)   # 那之后改过页面的提交

if [ "$mode" = check ]; then
  if [ -n "$since" ]; then echo "需要截图：上次截图之后有这些页面改动"; echo "$since"; exit 0; fi
  echo "截图是最新的：上次截图之后没有页面改动。"; exit 1
fi
if [ -z "$since" ] && [ "$mode" != force ]; then
  echo "截图是最新的：上次截图之后没有页面改动。什么都没改。（一定要重截：yt-shots.sh force）"; exit 0
fi

cur=$(git branch --show-current)                           # 现在所在的分支
if [ "$cur" != main ]; then
  echo "现在在分支 $cur 上，不在 main。先把这个分支的事做完（发布、开 PR），再运行下面这一行。什么都没改。"; echo "~/yourtrust-work/yt-shots.sh back"; exit 1
fi
[ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
git merge -q --ff-only origin/main || { echo "本地 main 不能快进到远程（本地 main 上有多余的提交）。什么都没改，把这句话发给 Claude。"; exit 1; }

lastct=$(git log -1 --format=%ct "$last")                  # 上次截图的时间
for old in $(git for-each-ref --format='%(refname:short)' 'refs/heads/owner/screens-*'); do   # 有没有“已提交但还没合并”的截图分支
  if [ "$(git log -1 --format=%ct "$old")" -gt "$lastct" ] && ! git diff --quiet origin/main "$old" -- docs/screens; then
    echo "截图分支 $old 已经提交但还没合并进 main。先把它的 PR 合并，再运行本脚本。什么都没改。"; exit 1
  fi
done
n=$(git for-each-ref --format='%(refname:short)' 'refs/heads/owner/screens-*' 'refs/remotes/origin/owner/screens-*' \
      | sed -n 's/.*screens-\([0-9][0-9]*\)$/\1/p' | sort -n | tail -1)   # 用过的最大编号
b="owner/screens-$(( ${n:-0} + 1 ))"                       # 新分支名，保证不重名
pr=$(git log -1 --format=%s origin/main | sed -n 's/.*(#\([0-9][0-9]*\))$/\1/p')   # main 上最新的 PR 编号
git switch -q --no-track -c "$b" origin/main               # 开分支；失败时 set -e 会让脚本在这里停下
echo "[1/3] 上次截图之后有页面改动："; echo "$since"
echo "      已开分支 $b，开始截图。要几分钟，期间下面会有截图工具的输出；没有新输出也是正常的，请不要按 Ctrl+C。"

undo() {                                                   # 截图失败或没有变化时：丢掉图片改动，回 main，删掉空分支
  git restore -q docs/screens 2>/dev/null || true
  git clean -fdq docs/screens
  git switch -q main && git branch -q -D "$b"
}
if ! "$SHOOT" "$R"; then undo; echo "截图脚本失败。已回到 main，没有留下改动。把上面的输出发给 Claude。"; exit 1; fi

if [ -z "$(git status --porcelain docs/screens)" ]; then
  undo; echo "[2/3] 没有一张图发生变化，不需要 PR。已回到 main。"; exit 0
fi
other=$(git status --porcelain | grep -v ' docs/screens/' || true)   # 截图以外的改动：不提交，只提醒
git add docs/screens                                       # 只暂存截图
git commit -q -m "docs(screens): after #${pr:-?}"          # 提交
echo "[2/3] 已提交到 $b："
git show --stat --format='  %h %s' HEAD | tail -n +1 | sed -n '1p;$p'
[ -z "$other" ] || { echo "注意：下面这些不是截图，没有提交，请告诉 Claude："; echo "$other"; }
cat <<MSG
[3/3] 剩下三步要你来做：
  1. VS Code 左下角确认分支是 $b，点 Publish Branch
  2. 在 GitHub 点 Compare & pull request
       标题：docs(screens): after #${pr:-?}
       描述：#${pr:-?} 合并后重新生成的截图，没有改代码。 / Screenshots regenerated after #${pr:-?}; no code change.
  3. 回到终端，运行下面这一行（整行复制）：
~/yourtrust-work/yt-shots.sh back
MSG
