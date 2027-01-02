#!/usr/bin/env bash
# yt-s1.sh - S1（读场景）在大数据量种子上的复测，一条命令做完（约 20 分钟，不用守着）：
#   确认容器是最新的 main → 监控 → 造 10 万条说法 → 等索引 → 小流量试跑 → SQL 统计清零 → 完整跑 → 最费时间的 SQL
#   → 检索的日志 → 删掉大种子
#   yt-s1.sh          只跑 S1
#   yt-s1.sh all      S1、S2、S3 都跑（约 40 分钟）
#   yt-s1.sh uniform  只跑 S1，均匀选取说法（最坏情况：几乎都不命中缓存）。只报告，不算 NFR-PERF 是否通过
#   加 keep           跑完不删大种子（之后要自己运行 make perf-clean）
# 压测不通过时后面的步骤照样做完（统计、日志、清理），因为找原因正要用它们。完整输出在 ~/yourtrust-work/logs/。
# 运行期间数据库很忙：让四个 agent 先停下，浏览器里也不要做测试。
set -uo pipefail
W="$HOME/yourtrust-work"                                   # 工作目录
R="${YT_OWNER_REPO:-$W/owner/repo}"                        # 负责人克隆
LOG="$W/logs"; mkdir -p "$LOG"                             # 日志目录
WAIT="${YT_S1_WAIT:-60}"                                   # 造完数据后等热榜和搜索索引的秒数
scen="s1_read"; keep=no; pick=""                           # pick 为空时用 perf/config.json 里的选取方式（偏斜）
for arg in "$@"; do case "$arg" in all) scen="s1_read s2_write s3_hot_vote";; keep) keep=yes;; uniform) pick=uniform;; *) echo "用法：yt-s1.sh [all|uniform] [keep]"; exit 1;; esac; done
[ "$pick" = uniform ] && scen="s1_read"                     # 均匀选取只对 S1 有意义，和 all 一起给时只跑 S1
cd "$R" || { echo "找不到 $R。"; exit 1; }
t=$(date +%m%d-%H%M)                                       # 日志文件名里的时间
OUT="$LOG/s1-$t-send.txt"                                  # 要发给 Claude 的内容也存一份
say() { echo "$@" | tee -a "$OUT"; }                       # 同时打印并存进上面这个文件
step() { echo "[$1] $(date +%T) $2"; }

cur=$(git branch --show-current)                           # 现在所在的分支
[ "$cur" = main ] || { echo "现在在分支 $cur 上，不在 main。先把这个分支的事做完。什么都没做。"; exit 1; }
if timeout 30 git fetch -q origin 2>/dev/null; then        # 看一眼远程；连不上就只提醒，不拦
  [ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || { echo "本地 main 不是最新的。先运行 yt-merged.sh，再运行这个脚本。什么都没做。"; exit 1; }
else echo "      连不上 GitHub，没法确认 main 是不是最新的，按本地的继续。"; fi
if [ -f "$W/.yt-merged-last" ] && [ "$(cat "$W/.yt-merged-last")" != "$(git rev-parse HEAD)" ]; then
  echo "main 上有还没有重建进容器的提交。先运行 yt-merged.sh，再运行这个脚本。什么都没做。"; exit 1
fi
: > "$OUT"
step 1/9 "被测的版本：$(git log -1 --format='%h %s' | cut -c1-90)"
say "version: $(git log -1 --format='%h %s' | cut -c1-90)"

step 2/9 "监控（Prometheus、Grafana、SQL 统计）"
if make monitor-up > "$LOG/s1-$t-monitor.log" 2>&1; then echo "      面板：http://localhost:3000"; else echo "      监控没有起来（$LOG/s1-$t-monitor.log），继续跑，但没有面板，SQL 统计可能也没有。"; say "monitoring: failed"; fi

seeded=no; cleaned=no
cleanup() {                                                # 删掉大种子；中途按 Ctrl+C 也会走到这里
  [ "$seeded" = yes ] && [ "$cleaned" = no ] || return 0
  cleaned=yes
  if [ "$keep" = yes ]; then echo "      按 keep 的要求，大种子留着。之后运行：cd $R && make perf-clean"; return 0; fi
  step 9/9 "删掉大种子（make perf-clean，约半分钟）"
  if make perf-clean > "$LOG/s1-$t-clean.log" 2>&1; then echo "      已删除"; else tail -5 "$LOG/s1-$t-clean.log"; say "perf-clean: FAILED"; echo "      没有删干净。之后运行：cd $R && make perf-clean，把结果发给 Claude。"; fi
}
trap cleanup EXIT

step 3/9 "造数据（make perf-seed SIZE=large，约一分钟）"
seeded=yes                                                 # 从这里起，退出时都要清理（造到一半也算）
make perf-seed SIZE=large > "$LOG/s1-$t-seed.log" 2>&1 || { tail -15 "$LOG/s1-$t-seed.log"; echo "造数据失败。把上面这几行发给 Claude。"; exit 1; }
grep -E "large set|search index|claims" "$LOG/s1-$t-seed.log" | tail -4 | cut -c1-160 | tee -a "$OUT"

step 4/9 "等 $WAIT 秒（热榜和搜索索引）"; sleep "$WAIT"

summary() { awk '/^NFR-PERF /{p=1} p{print} /threshold\(s\) failed|every threshold passed/{p=0}' "$1"; grep -E '^cache \(' "$1" || true; }
step 5/9 "小流量试跑（确认脚本和环境是好的）"
make perf PROFILE=smoke SCENARIOS="s1_read" CLAIM_PICK="$pick" > "$LOG/s1-$t-smoke.log" 2>&1; rc_smoke=$?
if ! grep -q '^NFR-PERF ' "$LOG/s1-$t-smoke.log"; then tail -15 "$LOG/s1-$t-smoke.log"; say "smoke: no summary (exit $rc_smoke)"; echo "试跑没有产生结果，压测工具或环境有问题。完整运行没有做。把上面这几行发给 Claude。"; exit 1; fi
say "smoke: exit $rc_smoke, $(grep -E 'threshold\(s\) failed|every threshold passed' "$LOG/s1-$t-smoke.log" | tail -1)"

step 6/9 "SQL 统计清零"
make pg-stat-reset > "$LOG/s1-$t-reset.log" 2>&1 && stat=yes || { stat=no; echo "      清零失败，后面不取 SQL 统计。"; say "pg-stat-reset: failed"; }

[ "$pick" = uniform ] && echo "      这一遍是均匀选取：只报告数字，阈值没过不代表 NFR-PERF 不通过。"
step 7/9 "完整运行：$scen（每个场景约 12 分钟；可以在 http://localhost:3000 看面板并截图）"
start=$(date +%s)
make perf SCENARIOS="$scen" CLAIM_PICK="$pick" > "$LOG/s1-$t-full.log" 2>&1; rc=$?
mins=$(( ($(date +%s) - start) / 60 + 2 ))                 # 取日志时往回看多少分钟
echo "      完成，退出码 $rc（0 是全部通过）"

step 8/9 "最费时间的 SQL 和检索的日志"
[ "$stat" = yes ] && { make pg-stat-top > "$LOG/s1-$t-top.log" 2>&1 || echo "pg-stat-top failed" >> "$LOG/s1-$t-top.log"; }
docker compose logs --no-log-prefix --since "${mins}m" server > "$LOG/s1-$t-server.log" 2>/dev/null || true

cleanup
echo "------------------------------------------------------------"
echo "把这两条横线之间的内容发给 Claude（也存在 $OUT）："
{
  echo "full run: exit $rc"
  if grep -q '^NFR-PERF ' "$LOG/s1-$t-full.log"; then summary "$LOG/s1-$t-full.log"; else echo "(no summary in the output; its last 30 lines:)"; tail -30 "$LOG/s1-$t-full.log" | cut -c1-200; fi
  if [ "$stat" = yes ]; then echo "--- pg-stat-top"; cut -c1-170 "$LOG/s1-$t-top.log" | head -40; fi
  echo "--- server log: lines with 'claim search': $(grep -c 'claim search' "$LOG/s1-$t-server.log" || true); ERROR lines: $(grep -c '"level":"error"' "$LOG/s1-$t-server.log" || true)"
  grep 'claim search' "$LOG/s1-$t-server.log" | grep -oE '"msg":"[^"]{0,120}' | sort | uniq -c | sort -rn | head -5
} | tee -a "$OUT"
echo "------------------------------------------------------------"
[ "$rc" -eq 0 ] && echo "S1 全部通过。" || echo "有没通过的项（退出码 $rc）。这不是脚本出错，是这次压测的结果。"
exit "$rc"
