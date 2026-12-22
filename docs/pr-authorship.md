# PR 署名总表 / PR authorship

所有 agent 的 PR 都用同一个 GitHub 账号（ARYAII-AGENT）打开，早期报告开头没写身份，以本表为准。历史提交不改写（不 force push）。
All agent PRs are opened by one GitHub account (ARYAII-AGENT) and early reports did not name the agent; this table is the reference. History is not rewritten.

生成时间 / Generated: 2026-12-22（#1–#49）。之后的 PR 报告开头已写身份，不再追加。
Later PR reports name their agent in the first line, so this table is not extended.

| PR | 作者 / Author | 标题 / Title | 备注 / Note |
|---|---|---|---|
| #1 | a1（A：账本、悬赏） | Phase 0 (M0): repository skeleton — compose, Nginx, server, ai-service, web, extension, Makefile, CI | 阶段 0 骨架，当时用 a1 身份 |
| #2 | a1（A：账本、悬赏） | fix(infra): replace unavailable MinIO images with Chainguard minio and minio-client | 阶段 0 基础设施修复，a1 身份 |
| #3 | 负责人 / owner | chore(server): add go.sum and tidy go.mod (generated on host; the agent sandbox cannot reach proxy.golang.org) |  |
| #4 | 负责人 / owner | chore(server): add go.sum and tidy go.mod (generated on host; the agent sandbox cannot reach proxy.golang.org) |  |
| #5 | 负责人 / owner | ci: install the CI workflow proposed in infra/ci (owner reviewed) |  |
| #6 | 负责人 / owner | chore: pin MinIO images by digest, record CI-037 decision, add merge policy, sync docs after the MinIO swap |  |
| #7 | a1（A：账本、悬赏） | fix(infra): make infra-up exit 0 when one-shot jobs complete successfully | 阶段 0 基础设施修复，a1 身份 |
| #8 | 负责人 / owner | infra: offline dependency cache (yt-deps) for agent sandboxes |  |
| #9 | 负责人 / owner | infra: pin golangci-lint v1.62.2 to match CI (built once on host) |  |
| #10 | 负责人 / owner | docs: add PRD v1.4, architecture doc and milestone plan under docs/spec; point AGENTS.md section 0 at them |  |
| #11 | 负责人 / owner | docs: Phase 1 a1 brief; attach orphan exception numbers to features.json; docs/spec file modes |  |
| #12 | 负责人 / owner | docs: add Phase 1 brief for agent a2 |  |
| #13 | a1（A：账本、悬赏） | feat(ledger): FR-AC-3 top-up and wallet, with the ledger core |  |
| #14 | 负责人 / owner | docs: owner decisions for CI-038 (items 2, 4, 5); a2 brief update: use platform/*, token contract |  |
| #15 | a1（A：账本、悬赏） | feat(bounty): FR-BT-1 publish bounty (B1, P-PUBLISH), bounty state table; refuse secrets under 32 bytes |  |
| #16 | a1（A：账本、悬赏） | fix(ledger): FR-AC-3 read top-up params before the transaction (no second pool connection) |  |
| #17 | a2（B：账号、内容） | feat(account): FR-AC-1 register, login, refresh, logout, getMe |  |
| #18 | 负责人 / owner | docs: add /next-feature command; AGENTS.md rules for pool connections and agent-opened PRs |  |
| #19 | 负责人 / owner | docs: add Phase 1 brief for a3 (agent D, ai-service) |  |
| #20 | a2（B：账号、内容） | feat(api): FR-AC-8 guest mode gate, contract-driven route matrix (E14) |  |
| #21 | a1（A：账本、悬赏） | feat(bounty): FR-BT-2 cancel (B4), shared transition function, publish fee never refunded |  |
| #22 | 负责人 / owner | fix(ci): ignore one gitleaks false positive (test placeholder secret) |  |
| #23 | 负责人 / owner | fix(ci): ignore gitleaks false positive in the #20 squash commit |  |
| #24 | 负责人 / owner | docs: per-author contract-issue IDs, sections and an ID check |  |
| #25 | a1（A：账本、悬赏） | feat(bounty): FR-BT-3 take (B2) with E49/E50/E51/E59/E60 guards and a per-taker in-progress lock |  |
| #26 | a2（B：账号、内容） | feat(claim): FR-CL-2 keyword search and createClaim (E30, E36) |  |
| #27 | a1（A：账本、悬赏） | feat(auth): Optional, RequireActive and Admin gates for every module (CI-044, CI-B-001) |  |
| #28 | 负责人 / owner | docs(contract): record decisions on CI-040 to CI-045, CI-A-001, CI-B-… |  |
| #29 | a1（A：账本、悬赏） | feat(bounty,auth): RequireActive on A's writes, FR-BT-3 follow-up to CI-A-001 |  |
| #30 | 负责人 / owner | docs(contract): record decisions on CI-A-002 and CI-A-003, update the a1 and a2 briefs |  |
| #31 | a1（A：账本、悬赏） | feat(bounty): FR-BT-4 submit evidence (B5) and deadline refund scan (B3, B6) |  |
| #32 | a2（B：账号、内容） | feat(vote): FR-CL-4 castVote and removeLike (E33, E34); createClaim behind RequireActive; optional logout body (CI-043) |  |
| #33 | a3（D：AI 服务） | feat(ai): task engine for ai.tasks -> ai.results, FR-BT-5 part 1 |  |
| #34 | 负责人 / owner | docs(agents): every report starts by saying who wrote it |  |
| #35 | 负责人 / owner | docs(contract): record decisions on CI-A-004, CI-B-003, CI-D-001 |  |
| #36 | a3（D：AI 服务） | feat(ai): pre-check handler, prompts and injection suite, FR-BT-5 part 2 |  |
| #37 | a2（B：账号、内容） | feat(claim): FR-CL-3 claim page with two independent bars, listComments, createComment |  |
| #38 | a1（A：账本、悬赏） | feat(bounty): FR-BT-6 accept (B10), reject (B11) and the 48 h auto-accept scan (E55) |  |
| #39 | 负责人 / owner | docs(contract): record decisions on CI-A-005 and CI-B-004, fix CI-A-004 English |  |
| #40 | a3（D：AI 服务） | feat(ai): summary handler, FR-PL-3 (E57, E58 ai-service part) |  |
| #41 | a1（A：账本、悬赏） | feat(bounty): FR-BT-7 accept the rejection (B12) and the 48 h no-reply scan |  |
| #42 | a2（B：账号、内容） | fix(vote): E33 flake from shared PostgreSQL connection slots; creators see their claim's stats (CI-B-004 (7)) |  |
| #43 | a1（A：账本、悬赏） | feat(bounty): ClaimBountyIDs, a claim's open and recently ended bounties (CI-B-004 (2)) |  |
| #44 | a2（B：账号、内容） | feat(claim): FR-CL-5 listEvidences, createEvidence and MaterialVerifier (materials refused until MinIO, CI-B-006) |  |
| #45 | a3（D：AI 服务） | feat(ai): search adapter and eval runner (PR 4) |  |
| #46 | a4（C：网站、插件） | feat(web): app shell, register, login, token refresh, logout, guest gate | 提交署名误写成 a3（负责人建 a4 的脚本复制了 a3 的身份），实际作者是 a4 / commits are signed a3 by mistake; written by a4 |
| #47 | 负责人 / owner | ci: run integration tests; record decisions on CI-A-006 and CI-B-006 |  |
| #48 | a1（A：账本、悬赏） | test(bounty): NFR-CONC concurrency suite: 100 takes, contested-state matrix, same-key bursts, lock order |  |
| #49 | a2（B：账号、内容） | feat(claim): FR-CL-5 presignUpload and MinIO verifier; migration 0003 |  |
