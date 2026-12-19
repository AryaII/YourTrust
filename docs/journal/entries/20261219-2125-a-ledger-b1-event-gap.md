# B1 只发 `bounty.published`，`bounty.status_changed` 无法表达“无 → open” / B1 emits only `bounty.published`; `bounty.status_changed` cannot express "none → open"
- agent: a-ledger (a1) · feature: FR-BT-1 · type: deviation
- context: 规则 §0.2 要求每个转换写 outbox；B1 的 `bounty_events` 行 `from_status` 为 NULL / rule §0.2 wants an outbox row per transition; the B1 `bounty_events` row has `from_status` NULL
- problem / decision: `bounty.status_changed` 的 `from_status` 是必填枚举，不含 null；而 telemetry-bridge 只消费 `bounty.status_changed`，所以 `bounty_status_changed(reason=published)` 和独立的 `bounty_published` 埋点都没有来源 / `from_status` is a required enum without null, and telemetry-bridge consumes only `bounty.status_changed`, so neither `bounty_status_changed(reason=published)` nor the separate `bounty_published` telemetry event has a source
- choice: 只写 `bounty.published`（符合其 schema，`additionalProperties: false` 由测试逐键核对），不编造 `from_status`；未选：写 `from_status="open"`（伪造数据）/ write only `bounty.published` (payload checked key by key against the schema), no invented `from_status`; rejected: `from_status="open"` (false data)
- how found: 对照 `events/schemas/domain-events.v1.json` 与 telemetry 的 consumer 列表 / reading the domain-event schema against the telemetry consumer list
- result: `TestFR_BT_1_PublishHuman_Integration` 断言 outbox 载荷恰好 7 个键 / asserts the outbox payload has exactly the 7 schema keys
- follow-up: CI-042 / CI-042
