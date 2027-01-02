# tools/owner：负责人在宿主机上用的脚本 / owner scripts for the host

这些脚本不在 agent 的容器里运行，由负责人在宿主机（WSL）上运行。它们假设这样的目录：
`~/yourtrust-work/{owner,a1,a2,a3,a4}/repo`，每个 agent 一个克隆，四个 agent 跑在 tmux 会话 `yt` 的四个分屏里。
脚本里没有任何密钥；agent 的身份在各自的 `agent.env` 里，不进仓库。

These scripts run on the owner's host (WSL), not in the agent containers. They assume one clone per agent under
`~/yourtrust-work/{owner,a1,a2,a3,a4}/repo` and the four agents in the panes of the tmux session `yt`.
They hold no secrets; each agent's identity is in its own `agent.env`, which is not in the repository.

## 安装和更新 / install and update

```bash
cp tools/owner/yt-*.sh ~/yourtrust-work/      # 在 owner 克隆的根目录运行；每次这个目录有改动后重跑
chmod +x ~/yourtrust-work/yt-*.sh             # 加可执行权限
```

## 脚本 / scripts

| 脚本 / script | 做什么 / what it does | 什么时候跑 / when | 预期 / expect |
|---|---|---|---|
| `yt-up.sh` | 开中间件、tmux 四分屏、四个 agent、监控窗口 / starts the middleware, the 2x2 tmux panes with the four agents, the watch window | 每次开机后一次 / once after boot | 进入 tmux 会话 `yt` / you land in tmux session `yt` |
| `yt-agent.sh aN [-c]` | 在终端里进某个 agent 的容器并启动 claude / starts claude inside one agent's container | 由 `yt-up.sh` 调用 / called by `yt-up.sh` | claude 的界面 / the claude prompt |
| `yt-watch.sh` | 监控面板：谁在动、内存、PR / dashboard: activity, memory, PRs | 自动在 `watch` 窗口里 / runs in the `watch` window | 每 10 秒刷新 / refreshes every 10 s |
| `yt-status.sh` | 只读。main 的 CI、每个 PR 的结论、每个 agent 现在该做什么 / read-only: CI of main, a verdict per PR, one action per agent | 想知道下一步时 / whenever you wonder what is next | 末尾 `WHAT TO DO NOW` 四行 / four lines under `WHAT TO DO NOW` |
| `yt-next.sh aN` | PR 合并后：同步该 agent 的克隆，并在它的分屏里发 `/clear` 和 `/next-feature aN` / after a merge: syncs the clone and types `/clear` and `/next-feature aN` into the pane | 状态板让你跑时 / when the board says so | `aN: synced and /next-feature aN sent` |
| `yt-sync.sh aN` | 只同步，不发命令 / sync only, types nothing | agent 有本地半成品、不能清空对话时 / when the agent holds local work in progress and must keep its conversation | `PR #n synced` |
| `yt-copy.sh aN [行数]` | 把该 agent 分屏最近的内容复制到 Windows 剪贴板 / copies the last lines of the pane to the Windows clipboard | 要把 agent 的话转给别人看时 / to show someone what the agent said | `copied N lines` |
| `yt-gen.sh` | 在容器里跑 `make gen`（生成 Go 和 TypeScript 类型、sqlc）/ runs `make gen` in containers | 每次改了 `api/openapi.yaml` 或 sqlc 查询之后 / after every change to `api/openapi.yaml` or to sqlc queries | 列出被生成器改动的文件 / lists the files the generators changed |
| `yt-screens.sh` | 在容器里跑 `make screens`，重新生成 `docs/screens/` 的截图 / runs `make screens` in the Playwright image and rewrites the screenshots in `docs/screens/` | 合并了改页面的 PR 之后；然后把变了的图片提交上来 / after merging a PR that changes a page; then commit the changed pictures |
| `yt-shots.sh` | 「截图 PR」在本机的全部步骤：判断要不要截、开分支、截图、提交 / every local step of a screenshots PR: decide, branch, shoot, commit | 由 `yt-merged.sh` 调用，或单独运行 / called by `yt-merged.sh`, or alone | 没有页面改动时什么都不做 / does nothing when no page changed |
| `yt-patch.sh <补丁>` | 套用负责人补丁：检查、开分支、套用、契约检查、需要时重新生成、单元测试、提交、打印 PR 的标题和描述 / applies an owner patch: checks, branch, apply, contract check, regenerate when needed, unit tests, commit, PR title and description | 每次收到 `owner-contract-N.patch` / for every `owner-contract-N.patch` | `[6/7] 已提交到 owner/contract-N` |
| `yt-merged.sh` | 合并之后：更新 main，有新迁移就迁移，代码有改动就 `make up` 和 `make smoke`，需要时截图 / after merges: update main, migrate, `make up` and `make smoke` when code changed, screenshots when needed | 一批 PR 合并之后 / after a batch of merges | 冒烟通过 / the smoke passes |
| `yt-warm.sh python\|all` | 重新下载离线依赖到卷 `yt-deps` / downloads the offline dependencies into the volume `yt-deps` again | agent 报告需要新依赖之后 / after an agent reports a new dependency | 依赖卷更新 / the volume is updated |
| `yt-e2e.sh [用例]` | 在 Playwright 镜像里对着 `make up` 的系统跑 `web/e2e` 的五条用例 / runs the five specs of `web/e2e` against the running system in the Playwright image | `yt-merged.sh` 之后 / after `yt-merged.sh` | `6 passed` |
| `yt-qwen.sh <模式>` | 用真实的 Qwen 模型跑评测；密钥每次现输，不显示，不写文件 / runs the evals on the real Qwen model; the key is typed each time, never shown or stored | 提示词或核查逻辑改了之后 / after a prompt or verifier change | 两条横线之间的汇总行 / the summary lines between the two rules |
| `yt-s1.sh [all\|uniform] [keep]` | 压测复测：确认容器是最新 main、监控、大种子、试跑、统计清零、完整跑、最费时间的 SQL、日志、清理 / the load rerun: containers at main, monitoring, large seed, smoke profile, statistics reset, full run, top statements, log counts, cleanup | 性能相关的修复合并之后 / after a performance fix is merged | 两条横线之间的内容 / the block between the two rules |

## 状态板的结论 / verdicts of the board

每个 PR 一行 / per PR:
- `MERGE NOW`：直接合并（Squash and merge，Delete branch），然后跑它给的命令 / merge, then run the command it names.
- `ASK CLAUDE FIRST`：改了迁移、compose、`infra/`、Dockerfile、契约、`.github/`、`.claude/`，先让人看 / touches a sensitive path: have it looked at first.
- `EMPTY`：0 个文件，不要合并 / 0 files changed, do not merge.
- `RED` / `WAIT` / `CONFLICT`：红了看日志；等；让 agent 合并 main（不在网页上解决冲突）/ read the log; wait; the agent merges main (never resolve on the web page).

每个 agent 一行 / per agent: `WORKING`, `WAITING FOR YOUR ANSWER`, `PR #n ...`, `MERGED, NOT SYNCED`, `IDLE AND UP TO DATE`,
`HAS COMMITS BUT NO PR YET`, `STOPPED WITH UNCOMMITTED WORK`, `!! ON MAIN`. 每一行后面写着要做的那一件事 / each line names the one thing to do.

## 规则 / rules

- 同步只在 agent 空闲时做；脚本拒绝时什么都不改 / sync only while the agent is idle; a refusal changes nothing.
- agent 在等你回答问题时，先回答，不要 `yt-next.sh`（它会清空对话）/ answer a waiting agent first; `yt-next.sh` would clear its conversation.
- 生成的文件不手写，用 `yt-gen.sh` / generated files are never written by hand.
- owner 的推送走 VS Code，不在终端 `git push` / the owner pushes from VS Code, not with `git push` in a terminal.
