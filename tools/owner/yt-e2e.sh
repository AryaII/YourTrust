#!/usr/bin/env bash
# yt-e2e.sh - run the browser tests of web/e2e against the running system (make up), for the owner on the host.
#   yt-e2e.sh            all five specs
#   yt-e2e.sh account    one spec: account | claim | search | bounty | shop-certification
# The host needs only Docker. The tests run in the official Playwright image (Node 22, Chromium, Chinese fonts), in
# the network of the Nginx container, so https://localhost is the same site the host's browser sees, uploads included.
# It changes nothing in git: traces go to web/test-results/ (ignored). The system gets test users and test data.
# Wait one minute between two runs: the server allows 10 registrations a minute from one address and a run makes 8.
set -euo pipefail
W="$HOME/yourtrust-work"
R="${YT_OWNER_REPO:-$W/owner/repo}"
IMG="mcr.microsoft.com/playwright:v1.49.1-noble"           # same version as @playwright/test in web/package.json
LOGDIR="$W/logs"; mkdir -p "$LOGDIR"; LOG="$LOGDIR/e2e-$(date +%m%d-%H%M).log"
spec="${1:-}"
case "$spec" in ""|account|claim|search|bounty|shop-certification) ;; *) echo "用法：yt-e2e.sh [account|claim|search|bounty|shop-certification]"; exit 1;; esac
cd "$R"
[ -f web/e2e/support.ts ] || { echo "这里没有 web/e2e/support.ts：$R 还没有更新到 #257 之后的 main。先运行 yt-merged.sh。"; exit 1; }
ng="$(docker compose ps -q nginx 2>/dev/null || true)"
[ -n "$ng" ] || { echo "Nginx 容器没有在运行。先运行 yt-merged.sh（或 make up），再运行本脚本。"; exit 1; }
st="$(docker inspect -f '{{.State.Health.Status}}' "$ng" 2>/dev/null || echo unknown)"
[ "$st" = "healthy" ] || { echo "Nginx 容器的状态是 $st，不是 healthy。等一分钟再试；还不行就运行 yt-merged.sh。"; exit 1; }
docker image inspect "$IMG" >/dev/null 2>&1 || { echo "[0/2] $(date +%T) 下载 $IMG（约 2 GB，只下一次）"; docker pull "$IMG"; }
# the five specs that need the backend; e2e/smoke.spec.ts is for `vite preview` without a backend and is left out
target="e2e/account.spec.ts e2e/claim.spec.ts e2e/search.spec.ts e2e/bounty.spec.ts e2e/shop-certification.spec.ts"
[ -n "$spec" ] && target="e2e/$spec.spec.ts"
echo "[1/2] $(date +%T) 运行 ${spec:-全部五个} 用例（几分钟）。完整输出在 $LOG"
set +e
docker run --rm --ipc=host -u "$(id -u):$(id -g)" -e HOME=/tmp -e CI= -e E2E_BASE_URL=https://localhost \
  --network "container:$ng" -v "$R":/w -w /w/web "$IMG" bash -c '
    [ -d node_modules ] || npm ci --no-audit --no-fund
    npx playwright test '"$target"' --reporter=list --workers=1' >"$LOG" 2>&1
rc=$?
set -e
echo "[2/2] $(date +%T) 结果："
grep -E '^\s+[0-9]+ (passed|failed|skipped|flaky|did not run)' "$LOG" | sed 's/^/  /' || true
if [ "$rc" -eq 0 ]; then
  echo "全部通过。"
else
  FAILED="${LOG%.log}-failed.txt"
  sed -n '/^  1) /,$p' "$LOG" | head -260 >"$FAILED"
  echo "有失败（退出码 $rc）。下面两条横线之间是失败的用例和报错（也存在 $FAILED）。"
  echo "把两条横线之间的内容整段发给 Claude："
  echo "------------------------------------------------------------"
  cat "$FAILED"
  echo "------------------------------------------------------------"
  echo "一分钟后才能再跑（注册限流）。单跑一个：yt-e2e.sh account"
fi
exit "$rc"
