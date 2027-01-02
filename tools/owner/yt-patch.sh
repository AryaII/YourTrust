#!/usr/bin/env bash
# yt-patch.sh - 套用 Claude 给的补丁，一条命令做完本机的全部步骤（负责人克隆）：
#   检查 → 开分支 → 套用 → 契约检查 →（需要时）重新生成代码 → 提交 → 打印并保存 PR 的标题和描述
#   yt-patch.sh owner-contract-20.patch     文件名（在 /mnt/d/YourTrust/ 里找）或完整路径
#   yt-patch.sh pr                          把当前分支的 PR 描述重新放进剪贴板并打印
#   yt-patch.sh back                        发布分支、开好 PR 之后用：回到 main
# 分支名、提交说明、要不要跑生成器、PR 的文字都写在补丁文件的开头，由 Claude 填好。
# 改动会影响服务端时，提交之前先在本机的容器里跑一遍服务端单元测试（集成测试仍然只在 CI 里跑）。
# 改了契约、事件或 ai-service 时，再跑一遍 ai-service 的 pytest（它的测试也读契约文件）。
# 它不推送：推送只在 VS Code 里点（规则不变）。任何一步失败都会撤回改动并说明原因。
set -euo pipefail
W="$HOME/yourtrust-work"                                   # 工作目录
R="${YT_OWNER_REPO:-$W/owner/repo}"                        # 负责人克隆
IN="${YT_PATCH_DIR:-/mnt/d/YourTrust}"                     # 补丁下载到的文件夹
LOG="$W/logs"; mkdir -p "$LOG"                             # 日志和 PR 文字存这里
arg="${1:?用法：yt-patch.sh <补丁文件名> ｜ yt-patch.sh pr ｜ yt-patch.sh back}"
cd "$R"

if [ "$arg" = back ]; then                                 # 回到 main
  [ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
  git switch -q main && echo "已回到 main。"; exit 0
fi

if [ "$arg" = pr ]; then                                   # 把当前分支的 PR 描述重新放进剪贴板，并打印出来
  pr="$LOG/pr-$(git branch --show-current | tr '/' '-').md"   # 套用补丁时存下的那个文件
  [ -f "$pr" ] || { echo "没有找到当前分支的 PR 描述：$pr"; exit 1; }
  tail -n +3 "$pr" | iconv -f UTF-8 -t UTF-16LE 2>/dev/null | clip.exe 2>/dev/null && echo "PR 描述已重新放进剪贴板，到描述框里按 Ctrl+V。" || echo "剪贴板不可用，从下面复制："
  echo "----------"; tail -n +3 "$pr"; echo "----------"; exit 0
fi

f="$arg"; [ -f "$f" ] || f="$IN/$arg"                      # 先当作路径，找不到再去下载文件夹里找
[ -f "$f" ] || { echo "找不到补丁文件：$arg（也不在 $IN 里）。什么都没改。"; exit 1; }
head -1 "$f" | grep -q '^YT-PATCH 1' || { echo "这个补丁没有 yt-patch 的文件头（是旧格式的补丁）。请让 Claude 重新出一份。什么都没改。"; exit 1; }
field() { sed -n '1,/^---$/p' "$f" | sed -n "s/^$1: //p" | head -1; }                       # 读文件头里的一行
block() { sed -n '1,/^---$/p' "$f" | awk -v k="$1:" '$0==k{p=1;next} p&&/^[a-z-]+:/{p=0} p&&$0!="---"{sub(/^  /,"");print}'; }   # 读文件头里的多行文字
branch=$(field branch); msg=$(field commit); gen=$(field gen); onto=$(field onto); nfiles=$(field files); host=$(field host); sqlc=$(field sqlc)
[ -n "$branch" ] && [ -n "$msg" ] || { echo "补丁的文件头不完整（缺 branch 或 commit）。什么都没改。"; exit 1; }

[ -z "$(git status --porcelain)" ] || { echo "工作区有没提交的改动，先处理。什么都没改。"; git status --short; exit 1; }
echo "[1/7] 正在查看 GitHub 上的最新状态（最多等 60 秒）"
timeout 60 git fetch -q origin --prune || { echo "连不上 GitHub（60 秒没有回应）。什么都没改，过一会儿再运行。"; exit 1; }
cur=$(git branch --show-current); start=$(git rev-parse HEAD); created=no
if [ -n "$onto" ]; then                                    # 补丁要加在一个已有的分支上（比如修一个还没合并的 PR）
  git rev-parse -q --verify "refs/heads/$onto" >/dev/null || { echo "这个补丁要加在分支 $onto 上，但本地没有这个分支。什么都没改，把这句话发给 Claude。"; exit 1; }
  git switch -q "$onto"; start=$(git rev-parse HEAD); branch="$onto"
  echo "      已切到已有的分支 $branch"
  # GitHub 上这个分支可能多了提交（比如点过 Update branch）。先把它们合并进本地，否则之后 Sync Changes 会报 divergent branches
  if git rev-parse -q --verify "refs/remotes/origin/$onto" >/dev/null && ! git merge-base --is-ancestor "origin/$onto" HEAD; then
    if git merge -q --no-edit "origin/$onto" > "$LOG/merge.log" 2>&1; then echo "      已把 GitHub 上这个分支的新提交合并进本地"
    else tail -5 "$LOG/merge.log"; git merge --abort 2>/dev/null || true; git switch -q "$cur" 2>/dev/null || true
      echo "GitHub 上的 $onto 和本地的合并不了（有冲突）。什么都没改，把上面这几行发给 Claude。"; exit 1; fi
  fi
else
  [ "$cur" = main ] || { echo "现在在分支 $cur 上，不在 main。先把这个分支的事做完，再运行：yt-patch.sh back。什么都没改。"; exit 1; }
  git merge -q --ff-only origin/main || { echo "本地 main 不能快进到远程。什么都没改，把这句话发给 Claude。"; exit 1; }
  ! git rev-parse -q --verify "refs/heads/$branch" >/dev/null || { echo "分支 $branch 已经存在（这个补丁可能套用过）。什么都没改，把这句话发给 Claude。"; exit 1; }
  git switch -q --no-track -c "$branch" origin/main; created=yes; start=$(git rev-parse HEAD)
  echo "      已开分支 $branch"
fi
undo() {                                                   # 撤回：丢掉这次的全部改动；新开的分支删掉
  git reset -q --hard "$start"; git clean -fdq
  if [ "$created" = yes ]; then git switch -q main; git branch -q -D "$branch"; else git switch -q "$cur" 2>/dev/null || true; fi
}
fail() { echo "$1"; undo; echo "已撤回，没有留下改动。把上面这几行发给 Claude。"; exit 1; }

echo "[2/7] 套用补丁"
git apply --3way "$f" > "$LOG/apply.log" 2>&1 || { tail -8 "$LOG/apply.log"; fail "补丁套用不上（main 可能在补丁做好之后又变了）。"; }
echo "[3/7] 契约检查"
make contract-check PY="$W/venv-tools/bin/python" > "$LOG/contract-check.log" 2>&1 || { tail -8 "$LOG/contract-check.log"; fail "契约检查没有通过。"; }
tail -1 "$LOG/contract-check.log"
if [ "$gen" = yes ]; then
  echo "[4/7] 重新生成代码（这个补丁改了接口契约）"
  "${YT_GEN_CMD:-$W/yt-gen.sh}" > "$LOG/gen.log" 2>&1 || { tail -12 "$LOG/gen.log"; fail "生成代码失败。"; }
  rm -rf server/internal/platform/db/dbq                   # 生成器可能留下的多余目录
  if [ "$sqlc" = yes ]; then echo "      这个补丁改了表结构，数据库查询的生成文件会跟着变："; git status --short | grep -E 'db/(models|[a-z_]+\.sql)\.go$' | sed 's/^/      /' || true
  elif git status --porcelain | grep -q '\.sql\.go$'; then git status --short | grep '\.sql\.go$'; fail "数据库查询的生成文件发生了变化，这不应该出现。"; fi
else echo "[4/7] 这个补丁没有改接口契约，不用重新生成代码"; fi

# 提交之前，先在本机跑一遍服务端的单元测试：CI 要六七分钟才报的错，这里一两分钟就能知道
run_tests() {                                              # 在 golang 容器里跑 go test，输出写进 $1；仓库只读挂载，测试改不了文件
  if [ -n "${YT_TEST_CMD:-}" ]; then "$YT_TEST_CMD" > "$1" 2>&1; return; fi
  local vol=() proxy="https://proxy.golang.org,direct"     # 和 yt-gen.sh 用同一套缓存
  if docker volume inspect yt-deps >/dev/null 2>&1; then vol=(-v yt-deps:/deps:ro); proxy="file:///deps/mod/cache/download,$proxy"; fi
  mkdir -p "$W/.cache/go"
  timeout 1500 docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e GOTOOLCHAIN=local -e GOFLAGS=-buildvcs=false \
    -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -e "GOPROXY=$proxy" \
    -v "$W/.cache/go":/cache "${vol[@]}" -v "$R":/w:ro -w /w/server golang:1.23 go test ./... > "$1" 2>&1
}
fails() { grep -E '^(--- FAIL: |FAIL	)' "$1" | sed -E 's/ \([0-9.]+s\)$//; s/	[0-9.]+s$//' | sort -u || true; }   # 失败的测试和包，去掉耗时
if git status --porcelain -uall | awk '{print $NF}' | grep -qE '^(server/|api/|db/|events/|infra/|testdata/|docker-compose|Makefile|\.github/|\.env\.example|docs/conventions\.md)' \
   && [ "${YT_SKIP_TEST:-0}" != 1 ]; then
  echo "[5/7] 在本机跑服务端单元测试（第一次要几分钟，以后一两分钟）"
  run_tests "$LOG/test-after.log" || true
  if ! grep -qE '^(ok  |FAIL	|--- FAIL: )' "$LOG/test-after.log"; then   # 一行结果都没有：是测试没跑起来，不是测试失败
    echo "      测试没能运行（运行环境的问题，不是测试失败）。跳过这一步，继续。最后几行："; tail -3 "$LOG/test-after.log" | sed 's/^/      /'
  elif [ -z "$(fails "$LOG/test-after.log")" ]; then echo "      全部通过"
  else
    echo "      有测试失败。正在确认是不是这个补丁引起的：在补丁之前的代码上再跑一遍"
    git stash -q -u; run_tests "$LOG/test-before.log" || true; git stash pop -q    # 先把改动收起来，跑完再放回
    new=$(comm -13 <(fails "$LOG/test-before.log") <(fails "$LOG/test-after.log"))  # 只在补丁之后才失败的
    if [ -n "$new" ]; then
      echo "$new" | sed 's/^/      /'
      grep -E '^\s+Error:|^\s+Error Trace:' "$LOG/test-after.log" | cut -c1-400 | head -6 | sed 's/^\s*/      /'
      fail "这个补丁让上面的测试失败了（完整输出在 $LOG/test-after.log）。"
    fi
    echo "      这些失败在补丁之前就有，不是这个补丁引起的。继续。"
  fi
else echo "[5/7] 这个补丁不影响服务端的单元测试（或设置了 YT_SKIP_TEST=1），跳过"; fi

# 改了契约、事件或 ai-service 时，再跑一遍 ai-service 的 pytest：它的测试也读 api/ 和 events/ 里的契约文件
run_pytests() {                                            # 在 python 容器里跑 pytest，输出写进 $1；仓库打包送进容器，容器改不了本机文件
  if [ -n "${YT_PYTEST_CMD:-}" ]; then "$YT_PYTEST_CMD" > "$1" 2>&1; return; fi
  mkdir -p "$W/.cache/pip"                                 # pip 下载过的包存这里，下次不用再下
  git ls-files -co --exclude-standard -z | tar --null -T - -cf - 2>/dev/null | \
    timeout 900 docker run --rm -i -u "$(id -u):$(id -g)" -e HOME=/tmp -e PIP_CACHE_DIR=/cache -e PIP_DISABLE_PIP_VERSION_CHECK=1 \
      -v "$W/.cache/pip":/cache python:3.12-slim sh -c \
      'mkdir /tmp/w && tar -xf - -C /tmp/w && cd /tmp/w/ai-service && pip install -q --user -e ".[dev]" && python -m pytest -q -p no:cacheprovider' > "$1" 2>&1
}
pyfails() { grep -E '^(FAILED|ERROR) ' "$1" | sed -E 's/ - .*$//' | sort -u || true; }   # 失败的测试名
if git status --porcelain -uall | awk '{print $NF}' | grep -qE '^(api/|events/|ai-service/)' && [ "${YT_SKIP_TEST:-0}" != 1 ]; then
  echo "      再跑 ai-service 的测试（它也读契约文件；第一次要下载依赖，几分钟）"
  run_pytests "$LOG/pytest-after.log" || true
  if ! tail -5 "$LOG/pytest-after.log" | grep -qE '[0-9]+ (passed|failed)'; then   # 没有结果行：是没跑起来，不是测试失败
    echo "      ai-service 的测试没能运行（运行环境的问题，不是测试失败）。跳过，继续。最后几行："; tail -3 "$LOG/pytest-after.log" | cut -c1-200 | sed 's/^/      /'
  elif [ -z "$(pyfails "$LOG/pytest-after.log")" ]; then echo "      ai-service 全部通过"
  else
    echo "      ai-service 有测试失败。正在确认是不是这个补丁引起的：在补丁之前的代码上再跑一遍"
    git stash -q -u; run_pytests "$LOG/pytest-before.log" || true; git stash pop -q
    pnew=$(comm -13 <(pyfails "$LOG/pytest-before.log") <(pyfails "$LOG/pytest-after.log"))
    if [ -n "$pnew" ]; then
      echo "$pnew" | sed 's/^/      /'
      grep -E '^E  ' "$LOG/pytest-after.log" | cut -c1-300 | head -6 | sed 's/^/      /'
      fail "这个补丁让上面的 ai-service 测试失败了（完整输出在 $LOG/pytest-after.log）。"
    fi
    echo "      这些失败在补丁之前就有，不是这个补丁引起的。继续。"
  fi
fi

git add -A                                                 # 全部放进暂存区
got=$(git diff --cached --name-only | wc -l)               # 实际改了几个文件
extra=0; if [ "$gen" = yes ]; then extra=2; fi             # 重新生成最多再多出两个文件
if [ "$sqlc" = yes ]; then extra=$(( extra + 4 )); fi       # 改表结构时，数据库查询的生成文件也会变
if [ "${nfiles:-0}" -gt 0 ] && { [ "$got" -lt "$nfiles" ] || [ "$got" -gt $(( nfiles + extra )) ]; }; then
  git diff --cached --name-only | sed 's/^/  /'; fail "改动的文件数是 $got，预期是 $nfiles 到 $(( nfiles + extra ))。"
fi
git commit -q -m "$msg"
echo "[6/7] 已提交到 $branch（$got 个文件）：$(git log -1 --format=%h)"
ahead=$(git rev-list --count origin/main..HEAD)            # 这个分支比 main 多几个提交
[ "$ahead" -ge 1 ] || fail "提交之后分支上没有新提交，这不应该出现。"

pr="$LOG/pr-$(echo "$branch" | tr '/' '-').md"             # PR 的文字存成文件，方便复制
{ echo "$msg"; echo; echo "**中文**"; block pr-zh; echo; echo "**English**"; block pr-en; } > "$pr"
tail -n +3 "$pr" | iconv -f UTF-8 -t UTF-16LE 2>/dev/null | clip.exe 2>/dev/null && clip=yes || clip=no   # 把描述放进 Windows 剪贴板（能用就用）
echo "[7/7] 剩下的要你来做："
if [ -n "$onto" ]; then echo "  1. VS Code 左下角确认分支是 $branch，点 Sync Changes（这个分支以前发布过）。已有的 PR 会自动更新，不用新开。"
else echo "  1. VS Code 左下角确认分支是 $branch，点 Publish Branch"; echo "  2. 在 GitHub 点 Compare & pull request"; fi
echo "     PR 标题：GitHub 会自动填好，不用复制。应该是这一行："; echo "$msg"
if [ "$clip" = yes ]; then echo "     PR 描述已经在剪贴板里：先在描述框里按 Ctrl+V。在这之前不要复制别的东西，否则剪贴板会被换掉。"; fi
echo "     粘贴出来不对或是空的，运行这一行再粘贴一次（整行复制）："; echo "~/yourtrust-work/yt-patch.sh pr"
echo "  3. 回到终端，运行下面这一行（整行复制）："; echo "~/yourtrust-work/yt-patch.sh back"
[ -z "$host" ] || echo "合并之后：$host"
