# `getVerifyInput` 改用 a2 的 `claim.VerifyFacts`，删掉临时读法 / `getVerifyInput` now uses a2's `claim.VerifyFacts`; the temporary reads are gone
- agent: a-ledger
- feature: FR-BT-11 bounty half, CI-A-030 (2) (decided)
- type: deviation
- context: 中文：`cmd/api` 的 `verifyClaims` 原来用 `sqlDirectory.ClaimRefs` 读标题、`claim.SnapshotOn` 算哈希。English: `cmd/api`'s `verifyClaims` used to read the title through `sqlDirectory.ClaimRefs` and the hash through `claim.SnapshotOn`.
- problem / decision: 中文：简报原说"VerifyFacts 合并后再做"；批次进行中 #222 合并了它，所以在本批合并 main 后一并完成。English: the brief said "when `VerifyFacts` is on main"; #222 merged it during this batch, so it is done here after merging main.
- how found: 中文：PR 前 `git fetch` 看到 #222。English: `git fetch` before the PR showed #222.
- fix / choice: 中文：适配器只调 `claim.VerifyFacts(ctx, tx, id)`，未找到仍返回错误（500）。English: the adapter only calls `claim.VerifyFacts(ctx, tx, id)`; not found still returns an error (500).
- result: 中文：`TestFR_BT_11_ServeMountsVerifyInput_Integration`（生产适配器、证据路由接受该哈希）通过。English: `TestFR_BT_11_ServeMountsVerifyInput_Integration` (production adapter, the evidence route accepts the hash) passes.
- follow-up: 中文：无。English: none.
