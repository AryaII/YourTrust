#!/usr/bin/env bash
# yt-qwen.sh - real calls to Qwen from the ai-service image, for the owner on the host (CI-O-011 (3)).
#   yt-qwen.sh check      one small call (a few tokens): is the key, the address and the model name right?
#   yt-qwen.sh probe      one call with a model name that cannot exist: prints only the SHAPE of the error answer
#   yt-qwen.sh precheck   the pre-check evaluation set (10 cases)
#   yt-qwen.sh verify     the verifier evaluation set (32 cases; search and pages are the fake corpus, the model is real)
#   yt-qwen.sh round-precheck      the pre-check set 3 times (--repeat 3): minimum, maximum and median (CI-O-015 (6))
#   yt-qwen.sh round-verify        the verify set 3 times (96 cases, several minutes)
#   yt-qwen.sh heldout-precheck    the held-out pre-check samples, once; run them only after the two rounds
#   yt-qwen.sh heldout-verify      the held-out verify samples, once
#   yt-qwen.sh round2              the four above in that order with ONE key prompt; stops at the first that fails
#   yt-qwen.sh round4              verify only (the pre-check did not change): the verify set 3 times, then the first
#                                  held-out file once, with ONE key prompt (README of ai-service, "Fourth round")
#   yt-qwen.sh heldout2-verify     the SECOND held-out verify file, once. It can be used one time only: run it when
#                                  Claude says the prompt is final, never to try a prompt out. It asks before it runs
#   yt-qwen.sh why-precheck [ids]   the pre-check samples that failed on 2026-12-31, with the model's reasons (--explain)
#   yt-qwen.sh why-verify [ids]     the verify samples that failed on 2026-12-31, with every step (--explain)
#                                   ids: p-001,p-003 or v-007,v-008 (commas, no spaces); without ids the failed ones
#   yt-qwen.sh reset      forget the saved address and model name (not the key: the key is never saved)
# The key is asked for every time, is not shown while you paste it, is written to no file and is not on any command
# line: the container gets it by variable name. Address and model name are not secret; they are kept in qwen.conf.
# These calls cost money on your Alibaba Cloud account (check and probe: almost nothing; the two sets: little).
set -euo pipefail
W="$HOME/yourtrust-work"
R="${YT_OWNER_REPO:-$W/owner/repo}"
CONF="$W/qwen.conf"
LOGDIR="$W/logs"; mkdir -p "$LOGDIR"
mode="${1:-}"
ids="${2:-}"
case "$mode" in check|probe|precheck|verify|round-precheck|round-verify|heldout-precheck|heldout-verify|heldout2-verify|round2|round4) ;; reset) rm -f "$CONF"; echo "已删除 $CONF。"; exit 0;;
  why-precheck) ids="${ids:-p-001,p-003,p-007}" ;;
  why-verify)   ids="${ids:-v-007,v-008,v-016,v-011,v-015,v-027,v-029,v-030,v-032}" ;;
  *) echo "用法：yt-qwen.sh check | probe | precheck | verify | round2 | round4 | heldout2-verify | round-precheck | round-verify | heldout-precheck | heldout-verify | why-precheck [编号] | why-verify [编号] | reset"; exit 1;; esac
case "$mode" in why-*)
  [[ "$ids" =~ ^[pv]-[0-9]{3}(,[pv]-[0-9]{3})*$ ]] || { echo "编号写法不对：要像 p-001,p-003 这样，用英文逗号，不带空格。"; exit 1; } ;;
esac
cd "$R"
[ -f ai-service/yt_ai/providers/check.py ] || { echo "这里没有 ai-service/yt_ai/providers/check.py：$R 还没有更新到 #258 之后的 main。先运行 yt-merged.sh。"; exit 1; }
case "$mode" in round*|heldout-*)
  [ -f ai-service/evals/verify.heldout.jsonl ] || { echo "这里还没有留出样例：$R 还没有更新到 #280 之后的 main。先运行 yt-merged.sh。"; exit 1; } ;;
esac
case "$mode" in round4|heldout2-verify)
  [ -f ai-service/evals/verify.heldout2.jsonl ] && grep -q 'verify-v5' ai-service/yt_ai/tasks/verify.py 2>/dev/null \
    || { echo "这里还没有 verify-v5 或第二套留出样例：$R 还没有更新到 #305 之后的 main。先运行 yt-merged.sh。"; exit 1; } ;;
esac
if [ "$mode" = heldout2-verify ]; then
  echo "第二套留出样例只能用一次：它用来确认最后定下的提示词，不是用来试提示词的。"
  read -rp "Claude 已经说过「提示词定了，可以跑第二套」吗？是就输入 yes 再回车: " ok
  [ "$ok" = yes ] || { echo "没有运行，什么都没改。"; exit 1; }
fi
case "$mode" in why-*)
  grep -q -- '--explain' ai-service/yt_ai/evals/__main__.py 2>/dev/null || { echo "这里的评测还没有 --explain：$R 还没有更新到 #271 之后的 main。先运行 yt-merged.sh。"; exit 1; } ;;
esac
if [ ! -f "$CONF" ]; then
  echo "第一次使用，要两样不保密的设置（在阿里云百炼控制台里找）："
  read -rp "  接口地址（以 https:// 开头，以 /compatible-mode/v1 结尾）: " url
  read -rp "  模型名（控制台模型列表里的英文名）: " model
  case "$url" in https://*/compatible-mode/v1) ;; *) echo "地址不对：要以 https:// 开头、以 /compatible-mode/v1 结尾。什么都没保存。"; exit 1;; esac
  [ -n "$model" ] || { echo "模型名是空的。什么都没保存。"; exit 1; }
  case "$url$model" in *sk-*) echo "地址或模型名里像是有密钥（sk-）。什么都没保存。"; exit 1;; esac
  printf 'YT_AI_QWEN_BASE_URL=%s\nYT_AI_MODEL=%s\n' "$url" "$model" >"$CONF"; chmod 600 "$CONF"
  echo "  已保存到 $CONF（要改就运行 yt-qwen.sh reset）。"
fi
YT_AI_QWEN_BASE_URL="$(sed -n 's/^YT_AI_QWEN_BASE_URL=//p' "$CONF")"
YT_AI_MODEL="$(sed -n 's/^YT_AI_MODEL=//p' "$CONF")"
[ -n "$YT_AI_QWEN_BASE_URL" ] && [ -n "$YT_AI_MODEL" ] || { echo "$CONF 不完整。运行 yt-qwen.sh reset 后重来。"; exit 1; }
read -rsp "粘贴密钥后按回车（不会显示在屏幕上）: " YT_AI_QWEN_API_KEY; echo
[ -n "$YT_AI_QWEN_API_KEY" ] || { echo "没有收到密钥。"; exit 1; }
export YT_AI_PROVIDER=qwen YT_AI_MODEL YT_AI_QWEN_BASE_URL YT_AI_QWEN_API_KEY
export YT_AI_CALL_TIMEOUT_S="${YT_AI_CALL_TIMEOUT_S:-30}"   # a real model is slower than the 8 s default
modes=("$mode"); multi=""
[ "$mode" = round2 ] && { modes=(round-precheck round-verify heldout-precheck heldout-verify); multi=1; }
[ "$mode" = round4 ] && { modes=(round-verify heldout-verify); multi=1; }
run=(docker compose run --rm --no-deps -T -e YT_AI_PROVIDER -e YT_AI_MODEL -e YT_AI_QWEN_BASE_URL -e YT_AI_QWEN_API_KEY
     -e YT_AI_CALL_TIMEOUT_S -v "$R/ai-service/evals:/evals:ro" ai-service)
[ -n "${YT_QWEN_CMD:-}" ] && run=($YT_QWEN_CMD)             # rehearsal only
n=0; rc=0
for m in "${modes[@]}"; do
  n=$((n + 1))
  case "$m" in
    check)    cmd=(python -m yt_ai.providers.check) ;;
    probe)    cmd=(python -m yt_ai.providers.check --error-probe) ;;
    precheck) cmd=(python -m yt_ai.evals precheck /evals/precheck.sample.jsonl) ;;
    verify)   cmd=(python -m yt_ai.evals verify /evals/verify.sample.jsonl) ;;
    round-precheck)   cmd=(python -m yt_ai.evals precheck /evals/precheck.sample.jsonl --repeat 3) ;;
    round-verify)     cmd=(python -m yt_ai.evals verify /evals/verify.sample.jsonl --repeat 3) ;;
    heldout-precheck) cmd=(python -m yt_ai.evals precheck /evals/precheck.heldout.jsonl) ;;
    heldout-verify)   cmd=(python -m yt_ai.evals verify /evals/verify.heldout.jsonl) ;;
    heldout2-verify)  cmd=(python -m yt_ai.evals verify /evals/verify.heldout2.jsonl) ;;
    why-precheck) cmd=(python -m yt_ai.evals precheck /evals/precheck.sample.jsonl --explain --ids "$ids") ;;
    why-verify)   cmd=(python -m yt_ai.evals verify /evals/verify.sample.jsonl --explain --ids "$ids") ;;
  esac
  LOG="$LOGDIR/qwen-$m-$(date +%m%d-%H%M).log"
  echo "[$n/${#modes[@]}] $(date +%T) $m${ids:+（$ids）}，模型 $YT_AI_MODEL。输出也写在 $LOG"
  set +e
  if [ -n "$multi" ]; then                                  # several runs: keep the screen short, the log has everything
    "${run[@]}" "${cmd[@]}" 2>&1 | while IFS= read -r line; do printf '%s\n' "${line//"$YT_AI_QWEN_API_KEY"/<key>}"; done >"$LOG"
    rc=${PIPESTATUS[0]}
  else
    "${run[@]}" "${cmd[@]}" 2>&1 | while IFS= read -r line; do
      printf '%s\n' "${line//"$YT_AI_QWEN_API_KEY"/<key>}"    # the programs never print the key; this is a second guard
    done | tee "$LOG"
    rc=${PIPESTATUS[0]}
  fi
  set -e
  case "$m" in round-*|heldout-*|heldout2-*)
    echo "------------------------------------------------------------"
    echo "$m：把这两条横线之间的内容发给 Claude（没判对的样例、每次运行的汇总、三次运行的最小最大中间值）："
    grep -E '"(correct|agree)": false|^\{"(summary|runs)"' "$LOG" || { echo "（没有找到汇总行，下面是输出的最后 15 行）"; tail -15 "$LOG"; }
    echo "------------------------------------------------------------" ;;
  esac
  [ "$rc" -eq 0 ] || { [ -n "$multi" ] && [ "$n" -lt "${#modes[@]}" ] && echo "$m 没有成功，后面的 $(( ${#modes[@]} - n )) 项没有跑。"; break; }
done
unset YT_AI_QWEN_API_KEY
if [ "$rc" -eq 0 ]; then echo "完成（退出码 0）。把上面打印的几行发给 Claude。"
else echo "没有成功（退出码 $rc）。把上面打印的几行发给 Claude；不要发密钥。"; fi
exit "$rc"
