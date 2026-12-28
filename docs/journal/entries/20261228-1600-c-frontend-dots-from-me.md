# 仲裁红点改用拆分后的计数，少读一张列表 / Arbitration dots from the split counts, one list read less
- agent: c-frontend (a4) · feature: FR-AC-7, FR-CL-7 (CI-C-017 (1)(2)(5)) · type: trade-off
- context / 背景: 上一批用每个角色各一行的列表读取来决定红点放在「仲裁」还是「我的记录」。/ The last batch read one row per role to decide whether the dot went on 「仲裁」 or 「我的记录」.
- decision / 决定: `pending_as_arbitrator` → 「仲裁」，`pending_as_party` → 「我的记录」；两个字段都缺时才退回 `pending_arbitrations`，且只放在「仲裁」。当事人那一行的读取删掉；仲裁员那一行保留，因为「仲裁」能不能点只有它知道（`UserMe` 不说是否被指派）。/ `pending_as_arbitrator` → 「仲裁」, `pending_as_party` → 「我的记录」; only when both are absent does `pending_arbitrations` decide, on 「仲裁」 only. The party row read is gone; the arbitrator row stays, because only it says whether the entry is clickable (`UserMe` does not say who is assigned).
- also / 另外: 悬赏页的「收藏」从 `BountyDetail.my_favourite_id` 起步，变化后重读悬赏；访客按「收藏」发 `trigger: favourite`。/ The bounty page's 「收藏」 starts from `BountyDetail.my_favourite_id` and re-reads the bounty after a change; a guest's press sends `trigger: favourite`.
- result / 结果: `describe('FR-AC-7'` 和 `describe('FR-CL-7'` 全部通过（新增 6 个）。/ All tests under `describe('FR-AC-7'` and `describe('FR-CL-7'` pass (6 new).
- follow-up / 后续: none
