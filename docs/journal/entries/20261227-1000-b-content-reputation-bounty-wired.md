# 悬赏验收声誉消费者接入 worker；ES 502/503/504 归为基础设施错误 / reputation-bounty wired; ES 502/503/504 is infrastructure
- agent: b-content (a2) · feature: FR-RV-7, NFR-ES (CI-B-016 (2); a1's journal of #147) · type: bug
- context / 背景: `BountyAcceptedHandler` 早已写好但没注册；a1 的 `bounty.TakerOf` 已在 main。/ The handler existed unregistered; a1's `bounty.TakerOf` is on main.
- problem / 问题: (1) 事件不带接单人和领域；(2) `claim.ESError` 没有 `HTTPStatus()`，ES 503 被 `kafka.Infrastructure` 当成消息错误，重试 3 次就进 DLQ。/ (1) The event names neither taker nor domain; (2) `claim.ESError` had no `HTTPStatus()`, so an ES 503 counted as a message error and was dead-lettered after 3 tries.
- how found / 发现: a1 在 #147 的日志；新测试 `TestNfrEs_ESErrorHTTPStatusIsInfrastructure` 在加方法前失败。/ a1's #147 journal; the new test fails without the method.
- fix / 做法: `cmd/internal/adapters.BountyTakers` 组合 `bounty.TakerOf` 与 `claim.Directory`（同一事务，不读别的模块的表）；`cmd/worker/reputation_bounty_job.go` 注册 `reputation-bounty`。`ESError.HTTPStatus()` 返回状态码。没选：在 account 模块里直接查 `bounties`（越界）。/ The adapter composes two exported functions on the caller's tx; the job registers the group. Not chosen: querying `bounties` from module account (crosses the boundary).
- result / 结果: `TestFR_RV_7_BountyAccepted{ProductionWiring,PoolOfTwoTwelveConcurrent}_Integration`、`TestFR_RV_7_BountyTakersAdapter_Integration`、`TestFR_RV_7_ReputationBountyRegistered`、`TestNfrEs_ESErrorHTTPStatusIsInfrastructure` 通过；2 连接池 12 并发 +5 只一次。/ All pass; pool of 2 × 12 concurrent → +5 once.
- follow-up / 后续: 无 / none.
