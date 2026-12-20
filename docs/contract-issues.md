# docs/contract-issues.md — gaps, proposals and change requests for the contract files

How to use this file
- **Owner** (the human) is the only one who edits contract files: `AGENTS.md`, `docs/conventions.md`, `docs/state-machines.md`, `docs/features.json` (except `passes`/`evidence`), `db/migrations/0001*`, `0002*`, `api/*.yaml`, `events/**`, `tools/contract_check.py`.
- An agent that finds a gap, a contradiction or needs a change **appends a new entry at the end of its own section** (see "New entries" at the bottom of this file; ID `CI-<letter>-nnn`, status `open`) and keeps working on the part that is not blocked; it does not edit the contract itself and does not guess silently.
- Entry format: `CI-<id> | status | raised by | affects (files/FR/E) | problem | proposal` (`<id>` is `nnn` for the history below, `<letter>-nnn` for new entries). Owner sets `status` to `decided` (with the decision) or `rejected`, then edits the contract and bumps nothing else.
- Statuses: `open` · `draft-in-contract` (the contract already contains a **draft** value; agents may build on it, owner confirms or changes it) · `decided` · `decided-in-contract` (fixed by the architect, no owner decision needed) · `rejected`.
- Items below were found while drafting the Phase 0 contract from PRD v1.2 (decisions of 2026-12-17, two rounds, are recorded per item). Decisions of 2026-12-18: CI-024 and CI-025 confirmed as drafted; no item is `draft-in-contract` any more.

## Entries

### CI-001 | decided | architect | FR-RV-1..5, `review_votes`, `docs/state-machines.md` §3
**Problem.** The PRD says reviewers "vote, 2 of 3 agree" but never says what they vote on.
**Draft in contract.** `decision ∈ supported | refuted | insufficient`; two identical non-`insufficient` votes → `provisional` with that `claims.verdict`; otherwise → `no_verdict`. Reason 10–500 chars, signed and public.
**Owner decision needed:** confirm, or define another vote scale (e.g. accept/reject the existing credibility result).
**Decision (owner, 2026-12-17):** confirmed as drafted.

### CI-002 | decided | architect | FR-RV-3, `config_params review.min_evidence`
**Problem.** "Verdict condition: authoritative first-hand source plus ≥ 2 independent evidences, or consistent reviewer opinion" has no machine-checkable entry condition for opening a panel, and "authoritative first-hand source" is not an attribute in the data model.
**Draft.** A panel opens when a claim has ≥ 2 active evidences (`review.min_evidence`) and no open panel; "authoritative first-hand source" is a reviewer judgement, not a column.
**Decision (owner, 2026-12-17):** confirmed as drafted (minimum 2 evidences).

### CI-003 | decided | architect | FR-AR-5, `P-COMPENSATE`, `arbitrations.shortfall`
**Problem.** The PRD says the poster pays 20 % extra but not from which account, or what happens when the poster's available balance is too small (reward is frozen; the fee is gone).
**Draft.** Paid from `poster.available`; if short, take what is available (never negative), store the difference in `arbitrations.shortfall`, split proportionally is **not** attempted — the taker's 10 % is paid first, then arbitrators, then platform.
**Owner decision needed:** alternatively require the poster to freeze the extra 20 % at arbitration request time.
**Decision (owner, 2026-12-17, first round):** the 20 % is frozen when arbitration is requested.
**Decision (owner, 2026-12-17, second round, see CI-022):** the 20 % is frozen **when the bounty is published** (inside `P-PUBLISH`) and unfrozen when the bounty ends; there is no balance check at arbitration request any more, so `POSTER_BALANCE_INSUFFICIENT` and `P-HOLD` are retired and E62 is merged into E1. `arbitrations.shortfall` stays removed; `arbitrations.compensation_hold` is a snapshot of `bounties.compensation_hold`.

### CI-004 | decided | architect | PRD 12.2 `bounty_status_changed.reason`
**Problem.** The PRD lists 6 reasons; the state machine produces 19 distinct reasons (`docs/state-machines.md` §1).
**Root cause.** The PRD telemetry table was written from the user-visible actions (publish, take, accept, reject, arbitrate, cancel). The state machine was drawn later and added the system paths (timeouts, AI pre-check outcomes, reopen, forced end). Nobody wrote the longer list back into the PRD, and no check compared the two.
**Fix.** (1) PRD 12.2 now lists all 19 reasons and points to `docs/state-machines.md` §1. (2) `tools/contract_check.py` compares three places: the `reason=` codes in the §1 table, the list printed under the table, and the telemetry schema enum; any difference fails `make contract-check`. (3) The general rule is conventions §14 (one fact, one authoritative file) and the mirror list is `docs/doc-sync-map.md`.
**Decision (owner, 2026-12-17):** fix the PRD and the check as above.

### CI-005 | decided | architect | PRD 8, `api/openapi.yaml`
**Problem.** Endpoints needed by the pages but missing from the PRD §8 list.
**Draft.** Added and marked `x-added-by-contract: true`: `POST /auth/refresh`, `POST /auth/logout`, `GET /me`, `GET /users/{id}`, `GET /claims/{id}/evidences`, `GET /claims/{id}/comments`, `DELETE /claims/{id}/votes/like`, `POST /uploads/presign`, `GET /favourites`, `GET /topup/{id}`, `POST /topup/{id}/callback`, `GET /settings`; admin: `POST /auth/login`, `POST /auth/verify-2fa`, `GET /me`, `GET /tickets/{id}`, `GET /approvals`, `GET /config/params/{key}/versions`, `GET /ai/traces/{id}`.
**Owner:** confirm, then add them to PRD §8.
**Decision (owner, 2026-12-17):** all added endpoints are confirmed. They stay marked `x-added-by-contract` and PRD §8 is updated to list them, plus the new `POST /claims/{claim_id}/review-arbitration` (FR-RV-8).

### CI-006 | decided | architect | FR-AR-4, PRD E7, `docs/state-machines.md` A3
**Problem.** "没提交陈述的一方视为败诉" — the case still goes to mediation (E7), so what does "deemed lost" change?
**Draft.** The flag is stored and shown to mediators/arbitrators; no automatic closing; compensation follows E9 only (poster lost **at verdict**, nobody accepted mediation).
**Owner decision needed:** if "deemed lost" must have a money effect, say which (e.g. a poster who never stated pays compensation even if the verdict is split).
**Decision (owner, 2026-12-17):** “视为败诉” is executed automatically and the case closes at once (no mediation): the poster defaulting → outcome `taker` with compensation per the compensation rule; the taker defaulting → outcome `poster`. See A3d; the both-defaulted case is CI-018.

### CI-007 | decided | architect | `arbitration.deciding_hours`
**Problem.** No deadline for arbitrators' voting. Draft: 48 h like every other step; on expiry the scan reassigns non-voting arbitrators (admin alert), it never auto-decides.
**Decision (owner, 2026-12-17):** default confirmed (48 h; the scan reassigns, never decides).

### CI-008 | decided | architect | mediation settlement rounding
**Problem.** Mediation split `reward × ratio %` can have a fraction. Draft: taker gets `floor(F×ratio/100)`, poster gets the rest (`P-MEDIATE`), no platform share. (Fixtures in `docs/conventions.md` §3.)
**Decision (owner, 2026-12-17):** default confirmed.

### CI-009 | decided | architect | `approval.expire_hours` = 72
**Problem.** No expiry for pending two-person approvals.
**Decision (owner, 2026-12-17):** default confirmed (72 h).

### CI-010 | decided | architect | `tip.min_points`=1, `tip.max_points`=1000
**Problem.** No limits for tipping in PRD ch.13.
**Decision (owner, 2026-12-17):** default confirmed (1–1000).

### CI-011 | decided | architect | PRD 12.3 path
**Problem.** PRD 12.3 says `POST /api/events`, the table says `/api/v1/events`. **Decided in contract:** `/api/v1/events`. Fix PRD 12.3.

### CI-012 | decided | architect | architecture 8.4
**Problem.** The architecture topic list has no topic for telemetry. `events/topics.yaml` has `telemetry.events` (key `event_id`, consumer `telemetry-writer`).
**Root cause.** The architecture document was written before the telemetry chapter (PRD ch.12) existed. When telemetry was added, only the PRD and the contract files were extended; the architecture table 8.4 was not revisited, and nothing compared the document with `topics.yaml`.
**Fix.** (1) Architecture 8.4 now lists `telemetry.events`, the consumer `telemetry-writer`, and the two telemetry bridge groups. (2) `events/README.md` has a table of all 7 topics and `make contract-check` fails if a topic in `topics.yaml` is missing there. (3) Same general rule as CI-004 (conventions §14, `docs/doc-sync-map.md`).
**Decision (owner, 2026-12-17):** fix the document and the check as above.

### CI-013 | decided | architect | `AGENTS.md` §4 library list (◇ marks)
**Problem.** Library choices marked ◇ (kafka-go, aiokafka, react-router, TanStack Query, openapi-typescript/openapi-fetch, Ant Design 5, Prism) are proposals, not decisions from the architecture doc. ULID type `char(26)` and error body extras `details` are also owner choices (conventions §12).
**Owner:** confirm or replace before agents start.
**Decision (owner, 2026-12-17):** the ◇ library list, ULID `char(26)` and the error-body extras (`request_id`, `details`) are confirmed.

### CI-014 | decided | architect | PRD chapter 13 guest wording
**Problem.** Some places in the PRD and the prototype still said guests may only see the home page and the bounty hall.
**Decision (owner, 2026-12-17):** guests can **read** the hot list and home, the bounty hall, claim detail (with evidence and comment lists) and keyword search. **Every write operation needs login**: vote, comment, add evidence, tip, favourite, report, publish/take/submit a bounty, wallet and settings, reviews and arbitration. Guests who press a write control get the login prompt (E14, telemetry `login_prompted`). `anon_id` is never merged with an account.
**Contract status.** Already true in the contract (`getClaim`, `listEvidences`, `listComments`, `searchClaims`, `getHotClaims`, `listBounties` are guest-callable; `contract_check.py` fixes the list). Bounty **detail** (`getBounty`) stays login-only because the owner did not list it; tell the architect if it should be open. PRD chapter 13, FR-AC-8 and the side-panel prototype wording were searched for 访客 and aligned.

### CI-015 | decided | architect | values the PRD does not give
Defaults chosen so agents are not blocked, all in `0002_seed_config` with `[PROPOSED]` in the description or in OpenAPI schemas: statement length 10–2000, review reason ≥ 10, rate limits (`ratelimit.*`), AI step/time limits (`ai.verify.*`), `ai.daily_budget_points` = 2000, admin trusted-device days = 30, login lock 5 failures / 15 min (PRD E40), bind limit 20 per hour (E28).
**Decision (owner, 2026-12-17):** defaults confirmed.

### CI-016 | decided | architect | `ai.model.verify` is null on purpose
UTrust AI verification model is decided by an evaluation (~50 samples; candidates by cost: claude-haiku-5-5, qwen-plus, claude-sonnet-5-5). Until `ai.model.verify` is set, bounties with `mode=ai` must be rejected at publish with `AI_UNAVAILABLE` (E15 wording). Owner sets the value after the evaluation (milestone M3).
**Decision (owner, 2026-12-17):** leave the verification model empty for now; **all AI-agent parts are done last, in one batch** (the verification agent, its evaluation set and scripts, bounty `mode=ai`, FR-BT-11, FR-AD-8; features marked `"batch": "ai-agent"` in `docs/features.json`). Until then `mode=ai` bounties are rejected at publish with `AI_UNAVAILABLE`; the evidence pre-check (a single model call) is not part of the batch.
### CI-017 | decided | architect | FR-RV-8, `arbitration.dissent_window_hours`
**Problem.** The time limit for the lone reviewer to apply for the review arbitration was not given.
**Decision (owner, 2026-12-17):** 24 h after the panel closes, once per panel, shorter than the 48 h observation (seed row `arbitration.dissent_window_hours`).

### CI-018 | decided | architect | A3d
**Problem.** If **both** parties miss the statement deadline, “the defaulting side loses” has no single loser.
**Decision (owner, 2026-12-17):** outcome `poster` (the applicant, i.e. the taker, loses; rejection stands; refund; no compensation). For a review arbitration the dissenter missing the deadline = outcome `dismissed`.

### CI-019 | decided | architect | A3d, `P-COMPENSATE`
**Problem.** When the poster defaults and the case closes at the statement stage, the compensation rule still gives each of the 3 arbitrators 3 %, although they never voted.
**Decision (owner, 2026-12-17):** pay as the rule says (the arbitrators receive their shares even though they did not vote).

### CI-020 | decided | architect | FR-RV-8
**Problem.** Only the case 2 `supported` : 1 `refuted` gave the dissenter a path to arbitration; in the mirror case (2 `refuted` : 1 `supported`) the lone `supported` reviewer had nothing.
**Decision (owner, 2026-12-17):** add the mirror entry, same rules (24 h window, once per panel, no mediation, no compensation, no points). Implementation: `review_panels.dissent_decision` stores the lone reviewer's vote; `upheld` sets `claims.verdict` to that vote (`refuted` in the original case, `supported` in the mirror case) and restarts the 48 h observation; `dismissed` keeps the verdict and restarts the observation. A third vote of `insufficient` never creates a dissenter (there is no contest). Event `review.panel_closed` carries `dissent_decision`; `review.arbitration_closed` carries the resulting `verdict`.

### CI-021 | decided | architect | C5, FR-RV-8
**Problem.** New evidence added while a review arbitration is open would normally send the claim back to `in_review` (C5), which would leave the arbitration with nothing to decide.
**Decision (owner, 2026-12-17):** C5 is suppressed while an arbitration is open; the evidence is stored and shown. After the arbitration closes the observation restarts for 48 h (C8/C9) and later evidence follows C5 as usual.

### CI-022 | decided | architect | B1, B13, `P-PUBLISH`, `P-RELEASE`
**Problem.** Because the taker could not request arbitration unless the poster's *available* points covered 20 % of the reward, a poster could reject a result while keeping a low balance and so block arbitration: after 48 h the rejection was auto-accepted and the reward refunded (B12).
**Decision (owner, 2026-12-17):** freeze the extra 20 % **when the bounty is published** (option b, but only for `mode=human`), and unfreeze it when the bounty ends. Implementation: B1 needs `available ≥ reward + 1 + floor(reward×20/100)`; `bounties.compensation_hold` / `hold_state` (`held` → `released` | `consumed`); every transition into a terminal state posts `P-RELEASE` (or `P-COMPENSATE` in B14); DB constraint `ck_bounties_hold_terminal` makes a terminal row with a still-held hold impossible; `Σ user.frozen = Σ non-terminal (reward + hold)` is a reconcile invariant. B13 no longer checks any balance. `POSTER_BALANCE_INSUFFICIENT` is removed, E62 is merged into E1 (the number stays reserved).
**Side effects the owner should know.** (1) Publishing now costs 20 % more up front (reward 100 needs 121 available). (2) Posters who cancel or whose bounty expires get the 20 % back at once; the 1-point fee is never returned. (3) UTrust AI bounties have no hold (CI-024).

### CI-023 | decided-in-contract | architect | `arbitration_statements`
**Problem.** The data model had no place to store arbitration statements although the API returns them (found while adding the review arbitration).
**Fix.** New table `arbitration_statements` (one per user per arbitration, 10–2000 chars). Table count is now 44.

### CI-024 | decided | architect | B1, B13, `bounties.mode`
**Problem.** The owner's rule freezes 20 % for arbitration, but a bounty whose executor is UTrust AI (`mode=ai`) never has a human taker, so nobody can request arbitration.
**Draft.** `mode=ai` bounties freeze no hold (`compensation_hold = 0`, `hold_state = 'none'`, enforced by `ck_bounties_hold_mode`); B13 requires `mode=human`.
**Decision (owner, 2026-12-18):** confirmed as drafted.

### CI-025 | decided | architect | AGENTS.md §10, conventions §13, `docs/phase0-agent-brief.md`
**Problem.** The owner asked how agents use the middleware and the computer safely. Giving an agent the Docker socket is the same as giving it root on the Docker machine, so agents get **no Docker access**; they need another way to run integration tests.
**Draft.** (1) One shared set of middleware, started by the owner on the host (`make infra-up`). (2) Per-agent namespaces `YT_NS` (database + role, Redis prefix + ACL user, Kafka/ES/MinIO prefixes), created by the owner (`make ns-create NS=a1`). (3) Integration tests read `YT_TEST_*` variables and fall back to Testcontainers when they are unset (CI). (4) Agents run inside the dev container in `.devcontainer/` with a network allow-list, the Claude Code permission rules and hook in `.claude/`, and a repository-scoped GitHub token. **Owner:** confirm; the Phase 0 agent builds (2) and (3).
**Decision (owner, 2026-12-18):** confirmed as drafted.

### CI-026 | decided-in-contract | architect | AGENTS.md §9
**Rule.** Everything an agent writes for the owner to read (PR description, final report, review report, questions, new `contract-issues.md` entries) is **bilingual: Chinese first, English second**, same structure and same facts. Code, identifiers, commands and error codes stay as they are. Decided by the owner on 2026-12-17.

(append new entries below this line)

### CI-027 | open | phase0 agent | `AGENTS.md` §5, `docs/conventions.md` §11/§13
**问题（中文）。** 集成测试变量名两处不一致：`AGENTS.md` §5 写 `YT_TEST_PG_URL`、`YT_TEST_REDIS_URL`，`docs/conventions.md` §11 写 `YT_TEST_PG_DSN`、`YT_TEST_REDIS_ADDR`。另外，沙箱运行时变量（`YT_PG_DSN` 等）在任何契约里都没有列出。
**我的做法（中文）。** 按优先级更高的 `conventions.md` 用 `YT_TEST_PG_DSN` / `YT_TEST_REDIS_ADDR`；运行时变量名的草案见 `.env.example` 和 `infra/ns/ns-create.sh`（`YT_NS YT_PG_DSN YT_REDIS_ADDR YT_REDIS_USERNAME YT_REDIS_PASSWORD YT_KAFKA_BROKERS YT_ES_URL YT_MINIO_ENDPOINT YT_MINIO_ACCESS_KEY YT_MINIO_SECRET_KEY` 及对应的 `YT_TEST_*`）。
**建议（中文）。** 负责人修正 `AGENTS.md` §5，并把运行时变量表写进 `conventions.md` §13。
**Problem (English).** The integration-test variable names differ: `AGENTS.md` §5 says `YT_TEST_PG_URL`, `YT_TEST_REDIS_URL`; `docs/conventions.md` §11 says `YT_TEST_PG_DSN`, `YT_TEST_REDIS_ADDR`. The runtime variables of the sandbox (`YT_PG_DSN` …) are not listed in any contract.
**What I did (English).** Followed the higher-ranked `conventions.md` (`YT_TEST_PG_DSN` / `YT_TEST_REDIS_ADDR`); the draft runtime names are in `.env.example` and `infra/ns/ns-create.sh` (`YT_NS YT_PG_DSN YT_REDIS_ADDR YT_REDIS_USERNAME YT_REDIS_PASSWORD YT_KAFKA_BROKERS YT_ES_URL YT_MINIO_ENDPOINT YT_MINIO_ACCESS_KEY YT_MINIO_SECRET_KEY` plus the `YT_TEST_*` ones).
**Proposal (English).** Owner fixes `AGENTS.md` §5 and adds the runtime variable table to `conventions.md` §13.

### CI-028 | open | phase0 agent | `AGENTS.md` §10, `docs/phase0-agent-brief.md` item 8
**问题（中文）。** `AGENTS.md` §10 把整个 `.github/` 列为负责人专属，但 brief 第 8 项要求 Phase 0 智能体编写 `.github/workflows/ci.yml`（只排除了 PR 模板和 CODEOWNERS）。`guard.py` 没有拦截 `workflows/`。
**我的做法（中文）。** 按 brief 写了工作流，没有动 PR 模板和 CODEOWNERS。推送 `.github/workflows/ci.yml` 时 GitHub 拒绝（`refusing to allow a Personal Access Token to create or update workflow … without workflow scope`），所以我没有找别的令牌，而是把同一文件放在 `infra/ci/github-workflow-ci.yml`，由负责人移动到 `.github/workflows/ci.yml` 并推送。在此之前 CI 不会运行。
**建议（中文）。** 负责人安装该工作流，并确认这次例外；之后修改工作流仍由负责人推送（智能体令牌保持没有 `workflow` 权限）。
**Problem (English).** `AGENTS.md` §10 lists the whole `.github/` as owner-only, but brief item 8 asks the Phase 0 agent to write `.github/workflows/ci.yml` (it excludes only the PR template and CODEOWNERS). `guard.py` does not block `workflows/`.
**What I did (English).** Wrote the workflow as the brief says; did not touch the PR template or CODEOWNERS. GitHub refused the push of `.github/workflows/ci.yml` (`refusing to allow a Personal Access Token to create or update workflow … without workflow scope`). I did not look for another token; the same file is in `infra/ci/github-workflow-ci.yml`, and the owner moves it to `.github/workflows/ci.yml` and pushes it. Until then CI does not run.
**Proposal (English).** Owner installs the workflow and confirms the exception; later workflow changes are pushed by the owner (agent tokens keep no `workflow` scope).

### CI-029 | open | phase0 agent | `api/openapi.yaml` (3.1), brief item 3, `AGENTS.md` §4 / rule 7
**问题（中文）。** brief 要求用 oapi-codegen 生成 Go 类型，但 oapi-codegen v2.4 不支持 OpenAPI 3.1（`oneOf: [$ref, {type: "null"}]` 直接报错）。另外，有几个依赖不在 §4 名单中：oapi-codegen 生成的代码需要 `github.com/oapi-codegen/runtime`；前端类型检查需要 `@types/node`（web 与 extension）和 `@types/chrome`（extension）。
**我的做法（中文）。** 契约保持 3.1 不变；新增 `server/tools/openapi30/downgrade.py`，只在生成代码时把 3.1 转成临时的 3.0 副本（`type: [T, "null"]` → `nullable`，等等）。生成结果为 `server/internal/platform/oapi/types.gen.go`，CI 会检查它是否最新。
**建议（中文）。** 批准该转换器和上面四个依赖；或者等 oapi-codegen 支持 3.1 后改用 kin-openapi 3.1。
**Problem (English).** The brief asks for oapi-codegen Go types, but oapi-codegen v2.4 does not read OpenAPI 3.1 (`oneOf: [$ref, {type: "null"}]` fails). Some dependencies are not on the §4 list: the code oapi-codegen generates needs `github.com/oapi-codegen/runtime`; the frontend type checks need `@types/node` (web and extension) and `@types/chrome` (extension).
**What I did (English).** The contract stays 3.1. New `server/tools/openapi30/downgrade.py` turns it into a temporary 3.0 copy only as generator input (`type: [T, "null"]` → `nullable`, etc.). The result is `server/internal/platform/oapi/types.gen.go`, and CI checks that it is up to date.
**Proposal (English).** Approve the converter and the four dependencies above, or move to kin-openapi 3.1 once oapi-codegen supports it.

### CI-030 | open | phase0 agent | `api/openapi.yaml` `x-error-catalog`, conventions §4
**问题（中文）。** 平台级错误码 `NOT_FOUND`、`INTERNAL`、`SERVICE_UNAVAILABLE`、`RATE_LIMITED` 在契约里没有中文 `message`（`x-error-catalog` 只有 `meaning`），但每个错误响应都必须带中文 message。
**草拟措辞（中文）。** `NOT_FOUND` 内容不存在或已被删除 · `INTERNAL` 服务器开小差了，请稍后重试 · `SERVICE_UNAVAILABLE` 服务暂时不可用，请稍后重试 · `RATE_LIMITED` 请求过于频繁，请稍后再试（Go 在 `server/internal/platform/errors`，Nginx 在 `infra/nginx/nginx.conf`）。
**建议（中文）。** 在 `x-error-catalog` 中为每个错误码增加 `message_zh`，并由 `contract_check.py` 检查。
**Problem (English).** The platform codes `NOT_FOUND`, `INTERNAL`, `SERVICE_UNAVAILABLE` and `RATE_LIMITED` have no Chinese `message` in the contract (`x-error-catalog` has only `meaning`), but every error body needs one.
**Draft wording (English; the strings are product text, so they stay Chinese).** `NOT_FOUND` 内容不存在或已被删除 ("content does not exist or was deleted") · `INTERNAL` 服务器开小差了，请稍后重试 ("server hiccup, retry later") · `SERVICE_UNAVAILABLE` 服务暂时不可用，请稍后重试 ("service temporarily unavailable") · `RATE_LIMITED` 请求过于频繁，请稍后再试 ("too many requests"). Used in `server/internal/platform/errors` (Go) and `infra/nginx/nginx.conf` (429).
**Proposal (English).** Add `message_zh` to each `x-error-catalog` entry and let `contract_check.py` check it.

### CI-031 | open | phase0 agent | `.devcontainer/init-firewall.sh`, `server/go.sum`, kafka-go
**问题（中文）。** 沙箱里下载 Go 模块被防火墙拦截：`proxy.golang.org` 会把大文件重定向到 `storage.googleapis.com`（不在白名单）；而且 Google 会轮换 `proxy.golang.org` 的 IP，启动时解析的地址很快失效，之后连版本列表也拿不到（`dial tcp 142.250.x.x:443: connect: no route to host`）。npm 和 PyPI 正常。
**影响（中文）。** (1) 没有提交 `server/go.sum`，所以 CI 的 `server`、`db`（migrate 步骤）和 `compose-smoke`（server 镜像构建）在补上之前会失败；(2) Go 代码在沙箱里没有编译过（只有纯标准库的 `tools/lintdeps` 编译并测试过）；(3) `segmentio/kafka-go` 依赖 `klauspost/compress`，下载不了，所以 `/readyz` 暂时用 TCP 连通性检查 Kafka，kafka-go 等 A 实现 outbox relay 时再引入。我没有绕过防火墙（没有用 `GOPROXY=direct` 等方式）。
**建议（中文）。** 负责人选一种：放行 `storage.googleapis.com` 并定期重新解析域名，或提供一个白名单内的 Go 模块镜像；然后在有网络的机器上执行一次 `cd server && go mod tidy` 并提交 `go.sum`。
**Problem (English).** Go module downloads are blocked in the sandbox: `proxy.golang.org` redirects large zips to `storage.googleapis.com` (not on the allow-list), and Google rotates the `proxy.golang.org` IPs, so the address resolved at start soon stops working and even version lists fail (`dial tcp 142.250.x.x:443: connect: no route to host`). npm and PyPI work.
**Impact (English).** (1) `server/go.sum` is not committed, so CI `server`, `db` (migrate step) and `compose-smoke` (server image build) fail until it is added. (2) The Go code was never compiled in the sandbox (only the stdlib-only `tools/lintdeps` was built and tested). (3) `segmentio/kafka-go` needs `klauspost/compress`, which could not be downloaded, so `/readyz` checks Kafka with a TCP dial for now; kafka-go arrives with agent A's outbox relay. I did not route around the firewall (no `GOPROXY=direct` or similar).
**Proposal (English).** Owner picks one: allow `storage.googleapis.com` and re-resolve the domains periodically, or provide an allow-listed Go module mirror. Then run `cd server && go mod tidy` once on a machine with network and commit `go.sum`.

### CI-032 | open | phase0 agent | `ai-service`, `AGENTS.md` §4
**问题（中文）。** brief 第 4 项要求 ai-service 用 `events/schemas/*.json` 校验消息，这需要 `jsonschema` 和 `referencing`（`contract_check.py` 已经在用），但它们不在 §4 的 Python 名单中。另外加了 `uvicorn`（运行 FastAPI）和 `types-jsonschema`（mypy）。
**建议（中文）。** 批准这四个包。
**Problem (English).** Brief item 4 asks the ai-service to validate messages with `events/schemas/*.json`, which needs `jsonschema` and `referencing` (already used by `contract_check.py`); they are not on the §4 Python list. Also added: `uvicorn` (runs FastAPI) and `types-jsonschema` (mypy).
**Proposal (English).** Approve these four packages.

### CI-033 | open | phase0 agent | `api/openapi.yaml`, `api/ai-service.openapi.yaml` (Redocly lint)
**结果（中文）。** 首次用 Redocly（推荐规则）检查：两个文件都**有效，0 个错误**，9 个警告：`info-license` ×2；`no-server-example.com` ×1（`servers[0]` 是 localhost）；`operation-4xx-response` ×4（两个服务的 `/healthz`、`/readyz`）；`no-unused-components` ×1（`UserRef` 未被引用）；`tag-description` ×1（ai-service 的 `ai` 标签）。CI 只在出现错误时失败，警告照常报告，没有放宽任何规则。
**建议（中文）。** 负责人决定是修正这些警告，还是在 `redocly.yaml` 中关闭对应规则。
**Result (English).** First Redocly run (recommended rules): both files **valid, 0 errors**, 9 warnings: `info-license` ×2; `no-server-example.com` ×1 (`servers[0]` is localhost); `operation-4xx-response` ×4 (`/healthz`, `/readyz` of both services); `no-unused-components` ×1 (`UserRef` unused); `tag-description` ×1 (ai-service tag `ai`). CI fails on errors only; warnings are reported and no rule was relaxed.
**Proposal (English).** Owner decides whether to fix them or to switch those rules off in `redocly.yaml`.

### CI-034 | open | phase0 agent | `tools/contract_check.py`
**问题（中文）。** 检查工具通过“枚举里含有 `pending_acceptance`”来找出 OpenAPI 中的悬赏状态枚举。如果某个枚举里恰好把 `pending_acceptance` 改了名（我在临时副本里改了 `listBounties` 的 `status` 查询参数），这个枚举就不再被找到，检查仍然通过（exit 0）。改其他值（如 `rejected` → `rejected_x`）能被正确发现（exit 1）。
**建议（中文）。** 按 schema 路径定位枚举（或加 `x-enum-of: bounty_status` 标记），而不是按成员值查找。
**Problem (English).** The checker finds bounty-status enums in OpenAPI by "the enum contains `pending_acceptance`". Renaming exactly that value in one enum (I did it in a temp copy, on the `status` query parameter of `listBounties`) hides the enum and the check still passes (exit 0). Changing another value (`rejected` → `rejected_x`) is caught (exit 1).
**Proposal (English).** Locate the enums by schema path (or a marker such as `x-enum-of: bounty_status`) instead of by member value.

### CI-035 | open | phase0 agent | conventions §9 / §1, `testdata/url_normalize.json`
**问题（中文）。** URL 规范化规则有几处没有写明，我做了确定性的选择并写进了 `testdata/url_normalize.json` 的 `rules`（36 个用例，含 `url_hash`/`domain_hash`）：根路径 `/` 去掉后为空（`https://example.com`）；去掉**所有**结尾 `/`；去掉**所有**前导 `www.`（保证规范化两次结果不变；副作用：`www.com` → `com`）；去掉 `user:pass@`；国际化域名转 punycode；跟踪参数的键不区分大小写；保留的参数原样保留，不解码也不重新编码，按字符串排序；只接受 http/https；规范化**结果**超过 2048 字符时报错 `too_long`（不截断，避免哈希碰撞）。
**建议（中文）。** 负责人确认或修改；Go 端（B）实现时以该文件为准。
**Problem (English).** Several points of URL normalisation are not specified. I made deterministic choices and wrote them into the `rules` of `testdata/url_normalize.json` (36 cases with `url_hash`/`domain_hash`): the root path `/` becomes empty (`https://example.com`); **all** trailing `/` are removed; **all** leading `www.` labels are removed (so normalising twice is stable; side effect: `www.com` → `com`); `user:pass@` is dropped; IDN hosts become punycode; tracking keys are matched case-insensitively; kept params stay raw (no decode or re-encode) and are sorted as strings; only http/https are accepted; a **result** longer than 2048 characters is an error `too_long` (no truncation, which would collide hashes).
**Proposal (English).** Owner confirms or changes these; the Go side (B) implements against that file.

### CI-036 | open | phase0 agent | brief item 5 (web routes), `.gitignore`
**问题（中文）。** (1) brief 要求按原型页面建路由，但原型不在仓库里；我从 `api/openapi.yaml` 的操作推出 29 个路由（`web/src/routes.tsx`），需要 C 或负责人对照原型调整。(2) `.gitignore`（负责人文件）缺少 `*.egg-info/`：`pip install -e ai-service` 会生成 `ai-service/yt_ai.egg-info/`，我没有提交它。
**建议（中文）。** (1) 把原型放进仓库或给出页面清单；(2) 在 `.gitignore` 中加入 `*.egg-info/`。
**Problem (English).** (1) The brief asks for routes for the prototype's pages, but the prototype is not in the repository. I derived 29 routes from the `api/openapi.yaml` operations (`web/src/routes.tsx`); C or the owner should align them with the prototype. (2) `.gitignore` (owner file) lacks `*.egg-info/`: `pip install -e ai-service` creates `ai-service/yt_ai.egg-info/`, which I did not commit.
**Proposal (English).** (1) Add the prototype or a page list to the repository. (2) Add `*.egg-info/` to `.gitignore`.

### CI-037 | open | agent a1 (fix-minio-images) | `docker-compose.yml`, `infra/`, AGENTS.md §4 (Infrastructure: MinIO)
**问题（中文）。** MinIO 已停止发布社区版镜像，Docker Hub 上的 `minio/minio:RELEASE.2024-12-18T13-15-44Z` 和 `minio/mc:RELEASE.2024-11-21T17-21-54Z` 无法再拉取，`make infra-up` 失败。负责人已批准（规则 7）临时改用 Chainguard 免费镜像 `cgr.dev/chainguard/minio:latest`（服务端）和 `cgr.dev/chainguard/minio-client:latest`（初始化任务），软件和 S3 API 相同，应用代码不变。这些镜像没有 shell、curl、wget，因此：`minio` 不再有健康检查；新增一次性任务 `minio-ready`（`mc ready local`，每 5 秒轮询直到服务可用）；`minio-init` 只执行一条 `mc mb --ignore-existing`；mc 通过环境变量 `MC_HOST_local` 获得别名；`server`、`worker` 以 `service_completed_successfully` 等待 `minio-init`。`infra/smoke.sh` 和 `infra/ns/*.sh` 改为在一次性 `minio-init` 容器中逐条运行 mc。镜像目前用 `latest` 标签，没有固定摘要。
**建议（中文）。** (1) 首次成功拉取后，负责人把两个镜像固定到摘要（`@sha256:…`）。(2) 后续任务：把对象存储服务端换成一个仍在维护的 S3 兼容实现，应用继续通过 `minio-go` 只使用 S3 API；届时需要改写 `infra/ns/` 中依赖 `mc admin`（用户、策略）的部分，并更新 AGENTS.md §4 的 MinIO 条目。
**Problem (English).** MinIO stopped publishing community images; `minio/minio:RELEASE.2024-12-18T13-15-44Z` and `minio/mc:RELEASE.2024-11-21T17-21-54Z` can no longer be pulled from Docker Hub, so `make infra-up` fails. The owner approved (rule 7) the interim Chainguard free images `cgr.dev/chainguard/minio:latest` (server) and `cgr.dev/chainguard/minio-client:latest` (init job): same software and S3 API, no application code change. These images have no shell, curl or wget, so: `minio` has no healthcheck any more; a new one-shot job `minio-ready` (`mc ready local`, polls every 5 s until the server answers); `minio-init` runs a single `mc mb --ignore-existing`; mc gets its alias from the `MC_HOST_local` environment variable; `server` and `worker` wait for `minio-init` with `service_completed_successfully`. `infra/smoke.sh` and `infra/ns/*.sh` now run one mc command per throwaway `minio-init` container. The images use the `latest` tag; digests are not pinned yet.
**Proposal (English).** (1) After the first successful pull, the owner pins both images by digest (`@sha256:…`). (2) Follow-up: replace the object-storage server with a maintained S3-compatible one, keeping the application on the S3 API through `minio-go`; that change must rewrite the parts of `infra/ns/` that use `mc admin` (users, policies) and update the MinIO line of AGENTS.md §4.
**负责人决定（中文）。** 2026-12-19：批准临时使用 Chainguard 镜像。PR #2 已在负责人主机上验证（infra-up、smoke、ns-create/ns-drop、桶级权限隔离）并合并；两个镜像已固定到摘要。后续换成仍在维护的 S3 兼容服务器的事项保持 open。
**Owner decision (English).** 2026-12-19: interim Chainguard images approved. PR #2 was verified on the owner's host (infra-up, smoke, ns-create/ns-drop, bucket-level isolation) and merged; both images are now pinned by digest. The follow-up to replace the server with a maintained S3-compatible one stays open.

### CI-038 | open | agent a1 (FR-AC-3) | `api/openapi.yaml` `TopupOrder.pay_url`, `TopupCallback`, `x-error-catalog`, conventions §6/§7
**问题（中文）。** (1) 模拟网关页面没有定义：`pay_url` 只写了“mock gateway page; clicking pay calls the callback”，但回调要用 `YT_GATEWAY_SECRET` 签名，前端不能持有密钥，所以页面必须在服务端，而契约里没有这个路由。(2) 回调没有规定签名编码（hex 还是 base64）和大小写。(3) 以下错误码没有中文 message（同 CI-030）：`LOGIN_REQUIRED` 用了规格 E14 的“完整功能请登录”；其余为草拟：`UNAUTHENTICATED` 登录已过期，请重新登录 · `FORBIDDEN` 没有权限执行该操作 / 回调签名校验失败 · `ILLEGAL_STATE_TRANSITION` 当前状态不允许该操作，请刷新后重试 / 充值订单已关闭，请重新下单 · `IDEMPOTENCY_KEY_REQUIRED` 请求缺少幂等键，请刷新页面后重试 · `REQUEST_IN_PROGRESS` 请求正在处理中，请稍候 · `IDEMPOTENCY_KEY_REUSED` 该幂等键已用于另一个请求 · E42 充值金额须为 10 到 5000 元之间的整数。(4) conventions §6 没说失败的请求是否保存到幂等键。(5) conventions §7 没写 JWT 签名算法。
**我的做法（中文）。** (1) `pay_url` = `YT_MOCK_GATEWAY_URL`（默认 `/mock-gateway/topup`）+ `/{order_id}`，页面本身没有实现；测试直接调用回调接口。(2) 签名为小写 hex 的 HMAC-SHA256（服务端比较前转小写）。(3) 按上面的措辞实现。(4) 只保存 2xx 响应；出错时幂等键与业务一起回滚，同一个键重试会重新执行。(5) `platform/auth` 校验 HS256、`aud=user`、`exp`、`sub`（ULID）、`kind`，并查 Redis 吊销表 `yt:jwt:revoked:<jti>`；B 签发令牌时须与此一致。
**补充（中文，评审发现）。** (6) `topupCallback` 的描述写“关闭的订单返回 409 ILLEGAL_STATE_TRANSITION”，但 responses 里没有 409；另外同一个 `gateway_ref` 被另一订单使用时我返回 400 `VALIDATION_FAILED`（`gateway_ref` 唯一），responses 有 400。建议在 responses 中加入 409。
**Addendum (English, from the review).** (6) The `topupCallback` description says "Closed orders (30 min) return 409 ILLEGAL_STATE_TRANSITION", but its responses list no 409; also, a `gateway_ref` already used by another order returns 400 `VALIDATION_FAILED` (`gateway_ref` is unique), which is listed. Proposal: add 409 to the responses.
**建议（中文）。** 负责人确认 (2)–(5)；为 (1) 增加一个仅开发环境可用的网关页面路由（例如 `GET /mock-gateway/topup/{order_id}`，服务端签名后调用回调），或决定由 Nginx/前端以其他方式提供。
**负责人决定（中文）。** 2026-12-20：确认 (2)、(4)、(5)；(1)、(3)、(6) 仍为 open。(2) 回调签名为小写 hex 的 HMAC-SHA256，服务端比较前转小写。(4) 只保存 2xx 响应；出错时幂等键与业务一起回滚，同一个键重试会重新执行。(5) JWT 使用 HS256，密钥为 `YT_JWT_SECRET`。访问令牌：`aud=user`，`kind` 为 `human` 或 `ai`，`sub` 为用户 ULID，`jti` 非空，`exp` 必填，签发方须把有效期控制在 15 分钟以内。刷新令牌：`aud=refresh`，有效期 7 天，不得被访问令牌校验器接受。吊销键为 `yt:jwt:revoked:<jti>`。Redis 不可用时：访问令牌校验放行并记录警告（可用性优先，风险窗口以 15 分钟有效期为界）；刷新失败关闭。架构文档 11.1、11.3 未规定 Redis 不可用时的鉴权行为，本决定补上这一点。B（a2）签发令牌须与此一致。
**Problem (English).** (1) The mock gateway page is not defined: `pay_url` only says "mock gateway page; clicking pay calls the callback", but the callback is signed with `YT_GATEWAY_SECRET`, which the frontend must not hold, so the page has to be server-side, and no such route is in the contract. (2) The callback does not fix the signature encoding (hex or base64) or case. (3) These codes have no Chinese message (as CI-030): `LOGIN_REQUIRED` uses the spec's E14 text "完整功能请登录"; the rest are drafts: `UNAUTHENTICATED` 登录已过期，请重新登录 · `FORBIDDEN` 没有权限执行该操作 / 回调签名校验失败 · `ILLEGAL_STATE_TRANSITION` 当前状态不允许该操作，请刷新后重试 / 充值订单已关闭，请重新下单 · `IDEMPOTENCY_KEY_REQUIRED` 请求缺少幂等键，请刷新页面后重试 · `REQUEST_IN_PROGRESS` 请求正在处理中，请稍候 · `IDEMPOTENCY_KEY_REUSED` 该幂等键已用于另一个请求 · E42 充值金额须为 10 到 5000 元之间的整数. (4) Conventions §6 does not say whether failed requests are stored under the key. (5) Conventions §7 does not name the JWT signing algorithm.
**What I did (English).** (1) `pay_url` = `YT_MOCK_GATEWAY_URL` (default `/mock-gateway/topup`) + `/{order_id}`; the page itself is not built; tests call the callback directly. (2) Signature = lower-case hex HMAC-SHA256 (the server lower-cases before comparing). (3) Implemented with the wording above. (4) Only 2xx responses are stored; on an error the key rolls back with the business change, and a retry with the same key runs again. (5) `platform/auth` checks HS256, `aud=user`, `exp`, `sub` (ULID), `kind`, and the Redis revocation list `yt:jwt:revoked:<jti>`; B must issue tokens to match.
**Proposal (English).** Owner confirms (2)–(5); for (1) adds a dev-only gateway page route (for example `GET /mock-gateway/topup/{order_id}`, signs server-side and calls the callback), or decides that Nginx/the frontend provide it another way.
**Owner decision (English).** 2026-12-20: items (2), (4) and (5) confirmed; (1), (3) and (6) stay open. (2) The callback signature is a lower-case hex HMAC-SHA256; the server lower-cases before comparing. (4) Only 2xx responses are stored; on an error the key rolls back with the business change and a retry with the same key runs again. (5) JWT uses HS256 with the key in `YT_JWT_SECRET`. Access token: `aud=user`, `kind` is `human` or `ai`, `sub` is the user ULID, `jti` is non-empty, `exp` is required and the issuer must keep it within 15 minutes. Refresh token: `aud=refresh`, 7-day life, never accepted by the access-token verifier. Revocation key: `yt:jwt:revoked:<jti>`. When Redis is unavailable, access-token verification lets the token through and logs a warning (availability first; the 15-minute life bounds the risk), while refresh fails closed. Architecture 11.1 and 11.3 do not say what auth does when Redis is down; this decision fills that gap. B (a2) issues tokens to match.

### CI-039 | open | agent a1 (FR-AC-3) | `infra/deps/` (offline cache), conventions §11/§13, `docs/phase1-a1-brief.md`
**问题（中文）。** (1) `github.com/testcontainers/testcontainers-go@v0.38.0` 在离线缓存中无法解析：`go get` 报 `golang.org/x/sync@v0.13.0` 的 `.mod` 文件不存在。因此“未设置 `YT_TEST_*` 时自动启动 Testcontainers”无法实现。(2) 离线 wheel 缓存中没有 PyYAML，沙箱里无法运行 `make contract-check`（`tools/contract_check.py` 需要 `yaml`、`jsonschema`、`referencing`）。(3) brief 让我用 `env | cut -d= -f1 | grep '^YT_'` 列出变量名，但 `guard.py` 拦截了它（“dumping the environment is not allowed”）；我改为逐个检查已知变量名是否为空，没有打印任何值。(4) `ns-create` 只写 `YT_TEST_REDIS_ADDR`，没有测试用的 Redis 用户名/密码；集成测试复用 `YT_REDIS_USERNAME`/`YT_REDIS_PASSWORD` 和 `YT_NS`。
**我的做法（中文）。** (1) `internal/platform/testenv` 在未设置 `YT_TEST_PG_DSN` 时跳过集成测试并说明原因（CI 的 `server` 任务本来只跑单元测试）。(2) 契约文件没有改动，由 CI 的 contract 任务检查。(3)(4) 如上。
**建议（中文）。** (1) 在 `infra/deps/go-modules.txt` 中加入 testcontainers-go 及其模块 `modules/postgres`、`modules/redis`，用 `infra/deps/warm.sh` 重新填充缓存（确保 `golang.org/x/sync@v0.13.0` 等传递依赖进入缓存）；之后我在 `testenv` 中补上 Testcontainers 分支。(2) 把 `pyyaml`、`jsonschema`、`referencing` 加入 wheel 缓存。(3) 在 brief 中改为允许的命令，或让 guard 放行只输出变量名的写法。(4) 在 conventions §13 写明测试用 Redis 凭据变量。
**Problem (English).** (1) `github.com/testcontainers/testcontainers-go@v0.38.0` does not resolve from the offline cache: `go get` fails because the `.mod` of `golang.org/x/sync@v0.13.0` is missing. So "start Testcontainers when `YT_TEST_*` is unset" cannot be built. (2) The offline wheel cache has no PyYAML, so `make contract-check` cannot run in the sandbox (`tools/contract_check.py` needs `yaml`, `jsonschema`, `referencing`). (3) The brief asks me to list variable names with `env | cut -d= -f1 | grep '^YT_'`, but `guard.py` blocks it ("dumping the environment is not allowed"); I checked known names one by one for empty/non-empty instead and printed no value. (4) `ns-create` writes only `YT_TEST_REDIS_ADDR`, no test Redis user/password; the integration tests reuse `YT_REDIS_USERNAME`/`YT_REDIS_PASSWORD` and `YT_NS`.
**What I did (English).** (1) `internal/platform/testenv` skips integration tests with that reason when `YT_TEST_PG_DSN` is unset (the CI `server` job runs unit tests only anyway). (2) No contract file changed; CI's contract job checks it. (3)(4) As above.
**Proposal (English).** (1) Add testcontainers-go and its `modules/postgres`, `modules/redis` to `infra/deps/go-modules.txt` and refill the cache with `infra/deps/warm.sh` (so transitive modules such as `golang.org/x/sync@v0.13.0` land in it); I then add the Testcontainers branch to `testenv`. (2) Add `pyyaml`, `jsonschema`, `referencing` to the wheel cache. (3) Change the brief to an allowed command, or let the guard allow a names-only form. (4) Name the test Redis credential variables in conventions §13.

### CI-040 | open | agent a1 (FR-BT-1) | AGENTS.md §3 (modules never read each other's tables), `internal/bounty/api.go`, `claims`, `users`
**问题（中文）。** 发布悬赏需要读说法（是否存在、是否折叠 E34、标题和领域用于 `BountyDetail.bounty.claim`）和发起人昵称（`bounty.poster.nickname`）。这两张表属于 B，B 目前没有 `claim/api.go`、`account/api.go`，契约也没有说 A 如何读取。
**我的做法（中文）。** 在 `internal/bounty/api.go` 声明 `Directory` 接口（`Claim`、`Nickname`）；`cmd/api/directory.go`（组合根，不属于任何模块）提供只读 SQL 的临时实现 `sqlDirectory`。bounty 包本身不读 B 的表，`make lint-deps` 通过。说法不存在 → 400 `VALIDATION_FAILED`（字段 `claim_id`），因为 `createBounty` 没有 404。
**建议（中文）。** B 在 `claim/api.go`、`account/api.go` 中提供等价的只读接口后，把 `sqlDirectory` 换成 B 的实现；请确认“说法不存在”用 400 还是在 OpenAPI 中加 404。
**Problem (English).** Publishing needs the claim (exists, folded for E34, title and domain for `BountyDetail.bounty.claim`) and the poster's nickname (`bounty.poster.nickname`). Both tables belong to B, B has no `claim/api.go` or `account/api.go` yet, and the contract does not say how A reads them.
**What I did (English).** `internal/bounty/api.go` declares a `Directory` interface (`Claim`, `Nickname`); `cmd/api/directory.go` (the composition root, not a module) holds a temporary read-only SQL implementation, `sqlDirectory`. The bounty package itself never reads B's tables; `make lint-deps` passes. Unknown claim → 400 `VALIDATION_FAILED` (field `claim_id`), because `createBounty` has no 404.
**Proposal (English).** Once B exposes equivalent read-only functions in `claim/api.go` and `account/api.go`, replace `sqlDirectory` with them. Please confirm 400 for an unknown claim, or add 404 to the OpenAPI operation.

### CI-041 | open | agent a1 (FR-BT-1) | PRD 13.4 (E47 "用 Redis 计数（建议）"), `docs/state-machines.md` §1 B1 ("Redis counter, E47"), conventions §2 (time), `x-error-catalog`
**问题（中文）。** (1) B1 写着“poster daily count < 20 (Redis counter)”，但 AGENTS.md §8 规定金钱和状态不依赖 Redis：Redis 计数不在 PG 事务里，回滚后计数已加 1，Redis 宕机时要么全部放行要么全部拒绝。(2) “每天”的边界没有定义（UTC 还是北京时间）。(3) `Retry-After` 的取值没有规定。(4) 以下中文措辞是草稿：`AI_UNAVAILABLE`“AI 暂不可用，请选择真人接单”、`CLAIM_FOLDED`“该说法已折叠，不能发布悬赏”、`DAILY_PUBLISH_LIMIT`“今天的发布次数已用完，请明天再发”、`INSUFFICIENT_BALANCE`“余额不足”，以及各字段的校验提示。
**我的做法（中文）。** (1) 在发布事务内对发起人加 `pg_advisory_xact_lock`，再用 `idx_bounties_poster` 数当天的 `bounties`；Redis 不参与。(2) 按北京时间（UTC+8，无夏令时）的自然日计算。(3) `Retry-After` = 距下一个北京午夜的秒数（向上取整）。(4) 措辞如上，写在 `internal/bounty/service.go`。
**建议（中文）。** 把 B1 的“Redis counter”改为“counted in PostgreSQL under a per-poster lock”；在 conventions §2 写明业务“天”按 Asia/Shanghai；确认措辞。
**Problem (English).** (1) B1 says "poster daily count < 20 (Redis counter)", but AGENTS.md §8 says money and state never depend on Redis: a Redis counter is outside the PG transaction (a rollback leaves it +1; a Redis outage lets everything through or blocks everything). (2) The day boundary is undefined (UTC or Beijing time). (3) The `Retry-After` value is unspecified. (4) The Chinese wording is a draft: `AI_UNAVAILABLE` "AI 暂不可用，请选择真人接单", `CLAIM_FOLDED` "该说法已折叠，不能发布悬赏", `DAILY_PUBLISH_LIMIT` "今天的发布次数已用完，请明天再发", `INSUFFICIENT_BALANCE` "余额不足", and the field validation messages.
**What I did (English).** (1) Inside the publish transaction, `pg_advisory_xact_lock` per poster, then count today's `bounties` through `idx_bounties_poster`; Redis is not involved. (2) Calendar day in Beijing time (UTC+8, no daylight saving). (3) `Retry-After` = seconds to the next Beijing midnight, rounded up. (4) Wording as above, in `internal/bounty/service.go`.
**Proposal (English).** Change "Redis counter" in B1 to "counted in PostgreSQL under a per-poster lock"; state in conventions §2 that business days use Asia/Shanghai; confirm the wording.

### CI-042 | open | agent a1 (FR-BT-1) | `events/schemas/domain-events.v1.json` (`bounty.status_changed`), `events/topics.yaml` (`telemetry-bridge`), `events/schemas/telemetry.v1.json` (`bounty_published`, `bounty_status_changed`), `docs/state-machines.md` §0.2
**问题（中文）。** `bounty.status_changed.from_status` 是必填枚举，不能为 null，所以 B1（无 → `open`）无法用它表达。`telemetry-bridge` 只消费 `bounty.status_changed`、`arbitration.opened`、`arbitration.closed`，因此 `bounty_status_changed(reason=published)` 和独立的 `bounty_published` 埋点都没有数据来源。
**我的做法（中文）。** B1 只写 `bounty.published` outbox 行（符合 schema）；`bounty_events` 行的 `from_status` 为 NULL。没有编造 `from_status`。
**建议（中文）。** 二选一：(a) 让 `bounty.status_changed.from_status` 可为 null，B1 同时写两条事件；或 (b) 在 `telemetry-bridge` 的事件列表中加入 `bounty.published`，由它生成 `bounty_published` 埋点。我倾向 (b)，B1 不需要第二条领域事件。
**Problem (English).** `bounty.status_changed.from_status` is a required enum without null, so B1 (none → `open`) cannot be expressed with it. `telemetry-bridge` consumes only `bounty.status_changed`, `arbitration.opened`, `arbitration.closed`, so neither `bounty_status_changed(reason=published)` nor the separate `bounty_published` telemetry event has a source.
**What I did (English).** B1 writes only the `bounty.published` outbox row (matching its schema); the `bounty_events` row has `from_status` NULL. No `from_status` is invented.
**Proposal (English).** Either (a) make `bounty.status_changed.from_status` nullable and have B1 write both events, or (b) add `bounty.published` to the `telemetry-bridge` event list so it produces the `bounty_published` telemetry event. I lean to (b): B1 needs no second domain event.

### CI-043 | open | agent a2 (FR-AC-1) | `api/openapi.yaml` (`refreshToken`, `logout`, `getMe` responses; `logout` request body), `x-error-catalog` wording, `docs/phase1-a2-brief.md` (logout), PRD 12 `user_registered`, `events/topics.yaml`
**问题（中文）。** (1) 负责人规定刷新在 Redis 不可用时“失败关闭”，但 `refreshToken` 的响应只有 200/400/401/429，没有 503；`logout` 在 Redis 不可用时无法吊销令牌，响应里也没有 503。(2) 规范要求封禁“以数据库为准”（conventions §7），但 `refreshToken` 和 `getMe` 的响应里没有 403 `ACCOUNT_BANNED`。(3) `logout` 的请求体是必填的 `RefreshRequest`（`refresh_token` 必填），而 a2 简报写的是“如果客户端发送了刷新令牌，也一并吊销”。(4) 以下中文措辞规格没有给出，是草稿：`INVALID_CREDENTIALS`“账号或密码错误”、`LOGIN_LOCKED`“登录失败次数过多，账号已锁定，请稍后再试”、`NICKNAME_TAKEN`“该昵称已被使用，请换一个”，以及注册字段提示（`internal/account/service.go`）。(5) E40 的“连续 5 次失败”没有定义计数窗口。(6) PRD 第 12 章的服务端埋点 `user_registered` 需要 `channel`（plugin、web），但 `users` 表没有这一列，`events/topics.yaml` 也没有注册相关的领域事件，服务端没有路径把它送到 `telemetry.events`。
**我的做法（中文）。** (1) 两者在 Redis 不可用时都返回 503 `SERVICE_UNAVAILABLE`（刷新不能假装已检查吊销，退出不能假装已吊销）。(2) 两者对已封禁账号返回 403 `ACCOUNT_BANNED`，与登录一致。(3) 按契约：缺少 `refresh_token` 返回 400；刷新令牌无效或属于他人时忽略，仍返回 200 并吊销访问令牌。(4) 措辞如上；“含字母和数字”按 ASCII 字母 A–Z/a–z 和数字 0–9 理解，邮箱只接受可打印 ASCII（保证 Go 与 PostgreSQL 的小写转换一致）。(5) 按账号计数（同一账号的邮箱和手机号共用一个计数，未知标识按标识计数）；计数窗口为第一次尝试起 15 分钟；尝试在校验密码**之前**计数，所以并发猜测最多 5 次到达密码校验；登录成功清零。(6) `channel` 只做校验，不存储、不发事件。
**建议（中文）。** 在 `refreshToken` 和 `logout` 的响应里加 503，在 `refreshToken` 和 `getMe` 里加 403 `ACCOUNT_BANNED`；决定 `logout` 请求体是否改为可选（我倾向可选，客户端丢失刷新令牌时也能退出）；确认措辞、字母和数字的含义以及计数窗口；为 `user_registered` 定一个来源（例如新增 `user.registered` 领域事件经 outbox 进 `telemetry-bridge`，或给 `users` 加 `channel` 列）。
**Problem (English).** (1) The owner ruled that refresh fails closed when Redis is unavailable, but `refreshToken` lists only 200/400/401/429, no 503; `logout` cannot revoke without Redis and has no 503 either. (2) Bans are read from the database (conventions §7), but `refreshToken` and `getMe` list no 403 `ACCOUNT_BANNED`. (3) `logout` requires a `RefreshRequest` body (`refresh_token` required), while the a2 brief says the refresh token is revoked "if the client sends it". (4) The spec gives no Chinese text for these, so they are drafts: `INVALID_CREDENTIALS` "账号或密码错误", `LOGIN_LOCKED` "登录失败次数过多，账号已锁定，请稍后再试", `NICKNAME_TAKEN` "该昵称已被使用，请换一个", and the register field messages (`internal/account/service.go`). (5) E40's "5 consecutive failures" defines no counting window. (6) The server telemetry event `user_registered` (PRD chapter 12) needs `channel` (plugin, web), but `users` has no such column and `events/topics.yaml` has no registration domain event, so the server has no path to `telemetry.events`.
**What I did (English).** (1) Both return 503 `SERVICE_UNAVAILABLE` when Redis is unavailable (refresh must not pretend it checked revocation; logout must not pretend it revoked). (2) Both return 403 `ACCOUNT_BANNED` for a banned account, as login does. (3) Followed the contract: a missing `refresh_token` is 400; an invalid or foreign refresh token is ignored, the call still returns 200 and revokes the access token. (4) Wording as above; "letters and digits" read as ASCII A–Z/a–z and 0–9, and emails accept printable ASCII only (so Go and PostgreSQL lower-case them the same way). (5) Counted per account (the email and phone of one account share one counter; unknown identifiers are counted by identifier); the window is 15 minutes from the first attempt; attempts are counted **before** the password check, so parallel guesses reach the password check at most 5 times; a successful login clears the count. (6) `channel` is validated only, not stored and not emitted.
**Proposal (English).** Add 503 to `refreshToken` and `logout`, and 403 `ACCOUNT_BANNED` to `refreshToken` and `getMe`; decide whether the `logout` body becomes optional (I lean to optional, so a client that lost its refresh token can still log out); confirm the wording, the meaning of letters and digits, and the counting window; choose a source for `user_registered` (for example a new `user.registered` domain event through the outbox into `telemetry-bridge`, or a `channel` column on `users`).

### CI-044 | open | agent a2 (FR-AC-8) | `api/openapi.yaml` (the guest-callable reads `getClaim`, `getHotClaims`, `searchClaims`, `listEvidences`, `listComments`, `listBounties`, `lookupClaims`: no 401 response), `server/internal/platform/auth` (only `Required`), conventions §7
**问题（中文）。** 这些接口访客可调用，但登录用户调用时要返回本人数据（例如 `getClaim` 的 `my_votes`、`allowed_actions`）。(1) `platform/auth` 只有 `Required`，没有“可选登录”的中间件：无令牌按访客处理、有效令牌放入调用者。按简报我不能在自己的包里复制一份。(2) 契约没有规定这些接口收到**过期或无效**令牌时怎么办：它们的响应里没有 401，所以只能当作访客处理；但这样登录用户的访问令牌过期后会静默地看到访客视图（`my_votes=null`），客户端不知道该刷新令牌。(3) `getUserProfile`（`/api/v1/users/{user_id}`）的 `security` 含 `{}`，`contract_check.py` 也把它列为访客接口，但 conventions §7 和 PRD FR-AC-8 的访客清单里没有它；它也有 (2) 的问题。(4) 后台接口（`/admin/api/v1`，`aud=admin`）无令牌时返回哪个错误码没有规定；`LOGIN_REQUIRED`“完整功能请登录”是给访客的提示，不一定适用。
**我的做法（中文）。** FR-AC-8 不需要它：本 PR 只检查网关（访客读接口不返回 `LOGIN_REQUIRED`，其他接口无令牌返回 401 `LOGIN_REQUIRED`）。FR-CL-3（`getClaim`）开始前需要决定。
**建议（中文）。** 由 A 在 `platform/auth` 加 `Optional(v)`：无 `Authorization` 头 → 访客；有效令牌 → 放入调用者；无效或过期令牌 → 401 `UNAUTHENTICATED`（与其他接口一致，客户端刷新后重试），并在上面 7 个接口和 `getUserProfile` 的响应里加 401；确认 `getUserProfile` 是否对访客开放，并同步 conventions §7；后台无令牌建议返回 401 `UNAUTHENTICATED`（后台客户端直接跳登录页，不弹访客提示）。目前测试对后台路由只断言 401 和“用户令牌不能通过”，不断言错误码。备选：无效令牌按访客处理、不改契约（代价是上面的静默降级）。
**Problem (English).** These operations are guest-callable, but a logged-in caller must get their own data (for example `my_votes` and `allowed_actions` in `getClaim`). (1) `platform/auth` has only `Required`, no optional-login middleware (no token → guest; valid token → caller in the context). The brief forbids a private copy in my package. (2) The contract does not say what these operations do with an **expired or invalid** token: they list no 401, so the only compliant answer is to treat the caller as a guest; then a logged-in user whose access token expired silently sees the guest view (`my_votes=null`) and the client does not know it should refresh. (3) `getUserProfile` (`/api/v1/users/{user_id}`) has `{}` in its `security` and `contract_check.py` lists it as guest-callable, but it is not in the guest lists of conventions §7 or PRD FR-AC-8; it has the question of (2) as well. (4) The no-token error code of the admin API (`/admin/api/v1`, `aud=admin`) is not specified; `LOGIN_REQUIRED` "完整功能请登录" is the guest prompt and may not fit.
**What I did (English).** FR-AC-8 does not need it: this PR checks only the gate (guest reads never answer `LOGIN_REQUIRED`; every other operation answers 401 `LOGIN_REQUIRED` without a token). It must be decided before FR-CL-3 (`getClaim`).
**Proposal (English).** A adds `Optional(v)` to `platform/auth`: no `Authorization` header → guest; valid token → caller in the context; invalid or expired token → 401 `UNAUTHENTICATED` (as everywhere else, the client refreshes and retries), and the seven operations above and `getUserProfile` get a 401 response; confirm whether `getUserProfile` is open to guests and align conventions §7; for the admin API without a token I propose 401 `UNAUTHENTICATED` (the admin client goes straight to its login page, no guest prompt). For now the tests assert only 401 and "a user token does not pass" on admin routes, not the code. Alternative: treat an invalid token as a guest and leave the contract unchanged (cost: the silent downgrade above).

### CI-045 | open | agent a1 (FR-BT-2) | `docs/state-machines.md` §1 B17, B3/B4; `bounties.ck_bounties_taker_state`; `x-error-catalog` (`VERSION_CONFLICT` wording)
**问题（中文）。** (1) B17 写着“除 `arbitrating` 外的任何非终态”都可以强制结束为 `completed`（`P-SETTLE` + `P-RELEASE`），但 `open` 状态没有接单人，`P-SETTLE`（`poster.frozen → taker.available`）没有收款方，`ck_bounties_taker_state` 也不允许没有 `taker_id` 的 `completed`。(2) 截止时间已过、但 B3 扫描还没处理的悬赏仍是 `open`，规格只写“仅待接单可取消”，没说截止后是否还能取消。(3) `VERSION_CONFLICT` 的中文措辞规格没有给出，是草稿：“数据已被更新，请刷新后重试”。
**我的做法（中文）。** (1) 状态表 `state.go` 与契约保持一致（仍列出这一行），但共用的转换函数 `Apply` 在没有接单人时拒绝 `P-SETTLE`，返回错误、什么都不写；测试 `TestFR_BT_2_FeeNeverRefundedAnyTerminal_Integration/B17_open_settle_refused` 覆盖。B17 属于 M7/P2，本 PR 不开放入口。(2) 仍允许取消（状态为 `open` 即合法），结果为 `cancelled`；资金结果与 B3 相同（退赏金、退保证金、发布费不退），只有终态名称不同。(3) 措辞如上，写在 `internal/bounty/transition.go`；转换前先 `FOR UPDATE` 锁行，所以经 API 实际上不会出现这个错误，并发的输家拿到的是 `ILLEGAL_STATE_TRANSITION`（`cancelBounty` 的 `x-errors` 只列了它）。
**建议（中文）。** (1) 把 B17 的 `force_complete` 限定为有接单人的状态（`in_progress`、`ai_precheck`、`pending_acceptance`、`rejected`），`open` 只能 `force_refund`。(2) 确认截止后、扫描前的取消按 B4 处理；或者在 B4 的守卫里加 `now < deadline`（那样发起人要等扫描）。(3) 确认措辞。
**Problem (English).** (1) B17 allows force-ending "any non-terminal except `arbitrating`" as `completed` (`P-SETTLE` + `P-RELEASE`), but an `open` bounty has no taker: `P-SETTLE` (`poster.frozen → taker.available`) has no payee, and `ck_bounties_taker_state` rejects a `completed` row without `taker_id`. (2) A bounty whose deadline has passed but which the B3 scan has not reached yet is still `open`; the spec says only "cancel only while open" and does not say whether a cancel after the deadline is allowed. (3) The spec gives no Chinese text for `VERSION_CONFLICT`; the wording is a draft: "数据已被更新，请刷新后重试".
**What I did (English).** (1) The state table `state.go` still mirrors the contract (the row is listed), but the shared transition function `Apply` refuses `P-SETTLE` without a taker, returns an error and writes nothing; covered by `TestFR_BT_2_FeeNeverRefundedAnyTerminal_Integration/B17_open_settle_refused`. B17 is M7/P2; this PR exposes no entry point for it. (2) The cancel is allowed (the bounty is `open`, so B4 is legal) and ends `cancelled`; the money result equals B3 (reward and hold back, fee kept), only the end state name differs. (3) Wording as above, in `internal/bounty/transition.go`. The row is locked `FOR UPDATE` before every transition, so the API does not return this error in practice: a concurrent loser gets `ILLEGAL_STATE_TRANSITION` (the only code in `cancelBounty`'s `x-errors`).
**Proposal (English).** (1) Restrict B17 `force_complete` to states with a taker (`in_progress`, `ai_precheck`, `pending_acceptance`, `rejected`); from `open` only `force_refund`. (2) Confirm that a cancel after the deadline and before the scan is B4; or add `now < deadline` to the B4 guard (the poster then waits for the scan). (3) Confirm the wording.

## New entries from 2026-12-20 on (one section per author)

IDs of new entries are `CI-<letter>-nnn`, numbered per author from 001: `CI-O-nnn` owner, `CI-A-nnn` agent A (a1), `CI-B-nnn` agent B (a2), `CI-D-nnn` agent D (a3). The numbers `CI-001` to `CI-045` above are history and keep their numbers; nobody adds a new `CI-nnn`.
To add an entry, put it **directly above your own marker line** (`<!-- new entries of agent X go above this line -->`) in your own section: never in another author's section, never at the end of the file. Do not renumber or edit another author's entry. If a merge of `origin/main` conflicts in this file, keep both sides' text.
`tools/contract_check.py` fails when an ID is used twice, when an entry sits in the wrong section, when a marker or section is missing, or when an old-style `CI-nnn` appears below this line.

## Entries - owner (CI-O-nnn)

<!-- new entries of the owner go above this line -->

## Entries - agent A, a1 (CI-A-nnn)

### CI-A-001 | open | agent a1 (FR-BT-3) | `docs/state-machines.md` §1 B2; `api/openapi.yaml` `takeBounty` (`x-errors`), `x-error-catalog` wording; PRD 13.4 (E50, E51, E59, E60)
**问题（中文）。** (1) B2 要求 `mode=ai ⇔ taker.kind=ai`，但只有“真人接 AI 专属悬赏”有错误码（`AI_ONLY_BOUNTY`，E60）；UTrust AI 去接真人悬赏没有错误码。(2) “taker not in `excluded_taker_ids`”也没有错误码，`takeBounty` 的 `x-errors` 里没有对应项。(3) E51 的上限按什么状态计数：B2 写的是 `in_progress`，PRD 写的是“进行中”；`ai_precheck`、`pending_acceptance`、`rejected`、`arbitrating` 的悬赏接单人仍在跟进，但现在不计数（索引 `idx_bounties_taker_active` 却包含它们）。(4) 截止时间已过、B3 扫描还没处理的悬赏仍是 `open`，B2 没有 `now < deadline` 守卫，所以仍能被接走，接单人随后马上被 B6 退款。(5) E50、E51、E59、E60 的中文提示只有 PRD 的方向，措辞是草稿：“信誉不足，还差 n 分”、“你已有 n 单进行中的悬赏，请先完成已接的悬赏”、“不能接自己发起的悬赏”、“该悬赏只有 UTrust AI 能接”；E49 用 conventions §4 的“已被接走”。(6) 门槛检查要读 B 的 `users.kind` 和 `user_domain_reputation`：我在 `bounty.Directory` 上加了 `Taker` 方法，由 `cmd/api` 的临时只读适配器实现（与历史条目里 `internal/bounty/api.go` 的 Directory 做法相同），在接单事务上读，不加锁。
**我的做法（中文）。** (1)(2) 返回 403 `FORBIDDEN`“没有权限执行该操作”。(3) 按契约只数 `status='in_progress'`；测试 `TestFR_BT_3_E51_TakerLimit_Integration` 证明悬赏进入 `ai_precheck` 后可以再接一单。(4) 按契约允许接单。(5) 措辞如上，在 `internal/bounty/take.go`。(6) 如上；B 提供 `account/api.go` 后换掉适配器。检查顺序：状态（E49 / `ILLEGAL_STATE_TRANSITION`）→ E59 → E60 和反向 → `excluded_taker_ids` → E50 → 每位接单人一把事务级 advisory lock 下计数 E51。
**建议（中文）。** (1)(2) 要么在 `x-errors` 里写明 `FORBIDDEN`，要么新增错误码（例如 `HUMAN_ONLY_BOUNTY`、`TAKER_EXCLUDED`，后者提示“你已接过这一单，不能再接”）。(3) 确认只数 `in_progress`，或改成接单人所有未结束的悬赏（与索引一致）。(4) 建议给 B2 加 `now < deadline` 守卫，并给 `takeBounty` 加 409 `BOUNTY_DEADLINE_PASSED`（E53 已有这个码）。(5) 确认措辞。
**Problem (English).** (1) B2 requires `mode=ai ⇔ taker.kind=ai`, but only "a human takes an AI-only bounty" has a code (`AI_ONLY_BOUNTY`, E60); UTrust AI taking a human bounty has none. (2) "taker not in `excluded_taker_ids`" has no code either, and `takeBounty`'s `x-errors` lists nothing for it. (3) Which statuses count toward the E51 limit: B2 says `in_progress`, the PRD says "进行中"; a taker still works on bounties in `ai_precheck`, `pending_acceptance`, `rejected` and `arbitrating`, which do not count now (yet the index `idx_bounties_taker_active` includes them). (4) A bounty past its deadline that the B3 scan has not reached yet is still `open`; B2 has no `now < deadline` guard, so it can still be taken, and B6 then refunds it at once. (5) For E50, E51, E59 and E60 the PRD gives only the gist; the Chinese wording is a draft: "信誉不足，还差 n 分", "你已有 n 单进行中的悬赏，请先完成已接的悬赏", "不能接自己发起的悬赏", "该悬赏只有 UTrust AI 能接"; E49 uses "已被接走" from conventions §4. (6) The threshold check reads B's `users.kind` and `user_domain_reputation`: I added a `Taker` method to `bounty.Directory`, implemented by the temporary read-only adapter in `cmd/api` (as the history entry on the Directory in `internal/bounty/api.go`), read on the take transaction without a lock.
**What I did (English).** (1)(2) 403 `FORBIDDEN` "没有权限执行该操作". (3) Count `status='in_progress'` only, as the contract says; `TestFR_BT_3_E51_TakerLimit_Integration` shows that a taker may take another one once a bounty moves on to `ai_precheck`. (4) Take is allowed, as the contract says. (5) Wording as above, in `internal/bounty/take.go`. (6) As above; replace the adapter once B ships `account/api.go`. Check order: status (E49 / `ILLEGAL_STATE_TRANSITION`) → E59 → E60 and its reverse → `excluded_taker_ids` → E50 → E51 counted under a transaction-scoped advisory lock per taker.
**Proposal (English).** (1)(2) Either name `FORBIDDEN` in `x-errors`, or add codes (for example `HUMAN_ONLY_BOUNTY`, and `TAKER_EXCLUDED` with "你已接过这一单，不能再接"). (3) Confirm counting `in_progress` only, or count every unfinished bounty of the taker (as the index does). (4) I propose a `now < deadline` guard on B2 and a 409 `BOUNTY_DEADLINE_PASSED` on `takeBounty` (E53 already has the code). (5) Confirm the wording.

<!-- new entries of agent A go above this line -->

## Entries - agent B, a2 (CI-B-nnn)

<!-- new entries of agent B go above this line -->

## Entries - agent D, a3 (CI-D-nnn)

<!-- new entries of agent D go above this line -->
