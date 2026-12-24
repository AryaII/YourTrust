# 打赏的幂等键要带上打赏人 id / The tip's idempotency key carries the tipper id
- agent: a-ledger
- feature: FR-CL-6
- type: trade-off
- context: 中文：做 `tipEvidence`（`P-TIP`，键 `tip:{idem}:pay`）。English: building `tipEvidence` (`P-TIP`, key `tip:{idem}:pay`).
- problem / decision: 中文：幂等键按用户划分，但 `tips.idem_key` 和过账键在全库唯一；直接用客户端的键，两个用户发同一个键就会冲突（500 或被当成重放）。English: idempotency keys are per user, but `tips.idem_key` and the posting key are unique over all users; with the raw client key, two users sending the same key would collide (a 500, or a false replay).
- how found: 中文：对照 conventions §6 的 `(user_id, key)` 和 0001 的 `uq_tips_idem`。English: comparing conventions §6 `(user_id, key)` with `uq_tips_idem` in migration 0001.
- fix / choice: 中文：`{idem}` = `<打赏人>.<键>`，同一个值写进 `tips.idem_key`，所以存储的响应过期（7 天）后，重试仍然只付一次（同一键、不同金额返回 422）。没有采用的做法：用随机的 tip id 当键，那样只有 `idempotency_keys` 这一层保护。English: `{idem}` = `<tipper>.<key>`, stored in `tips.idem_key` too, so a retry after the stored response expired (7 days) still pays once (same key with another amount → 422). Not taken: a random tip id as the key, which leaves `idempotency_keys` as the only guard.
- result: 中文：`TestFR_CL_6_TwoUsersSameKey`、`ReplayAfterStoredResponseExpired`、`ConcurrentSameKey`（2 个连接、12 个请求）都通过。English: `TestFR_CL_6_TwoUsersSameKey`, `ReplayAfterStoredResponseExpired` and `ConcurrentSameKey` (2 connections, 12 requests) pass.
- follow-up: CI-A-016
