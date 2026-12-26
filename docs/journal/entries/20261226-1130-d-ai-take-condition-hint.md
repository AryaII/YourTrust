# 接单条件只是提示，分数取登录时的资料 / The take condition is a hint built from the profile read at sign-in
- agent: d-ai
- feature: FR-BT-3 悬赏详情（CI-D-007 (4) 负责人决定）/ bounty page (owner decision on CI-D-007 (4))
- type: trade-off
- context: 中文：接单前显示「接单条件：<领域>信誉 N，门槛 M，满足 / 不满足」，不加新字段。English: before taking, show 「接单条件：<领域>信誉 N，门槛 M，满足 / 不满足」 without a new field.
- decision: 中文：N 取会话里的 `UserMe.reputation`（登录或刷新时读到），不再发请求；没有该领域的记录按 0；N ≥ M 为满足，与 E50 一致。代价：登录后信誉变了，提示会过期，直到下次刷新令牌。接单仍由服务端判断（E50），所以过期只影响提示，不影响积分或状态。English: N comes from the session's `UserMe.reputation` (read at sign-in or refresh), no extra request; a missing domain is 0; N ≥ M is 满足, as E50. Cost: if the score changes after sign-in, the hint is stale until the next token refresh. The server still decides on 接单 (E50), so staleness affects only the hint, never points or state.
- result: 中文：`bountyDetailPrototype.test.tsx` 新增 7 个测试（满足、不满足、发起人、门槛 0、`mode=ai`、接单后、访客）；`web` 全部 509 个测试通过；截图用例 `web-bounty-visitor-condition`。English: 7 new tests in `bountyDetailPrototype.test.tsx` (满足, 不满足, poster, threshold 0, `mode=ai`, after taking, guest); all 509 `web` tests pass; screenshot case `web-bounty-visitor-condition`.
- optimise: 中文：若要实时，可在打开悬赏页时重读 `getMe`，或给 `BountyDetail` 加读者分数（CI-D-007 (4) 的选项 (b)）。English: for a live value, re-read `getMe` when the page opens, or add the reader's score to `BountyDetail` (option (b) of CI-D-007 (4)).
