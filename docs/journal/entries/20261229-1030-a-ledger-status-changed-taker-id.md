# `bounty.status_changed` 带上事件发生时的接单人，另导出只读的 `PartiesOf` / `bounty.status_changed` carries the taker at the time of the event; a read-only `PartiesOf` is exported
- agent: a-ledger
- feature: FR-AC-5 support (a2's notifications), CI-B-028 (3) (decided)
- type: trade-off
- context: 中文：a2 的通知消费者在消费时读当前接单人，延迟或回放的消息在 B8、B2 之后会发给下一个接单人；没有接单人的悬赏读不到发起人。English: a2's notification consumer read the current taker at consume time, so a late or replayed message after B8 and B2 reached the next taker; a bounty without a taker gave no poster.
- problem / decision: 中文：B8 会清空接单人，事件里的值应当是哪一个。English: B8 clears the taker; which value goes into its event.
- how found: 中文：a2 在 CI-B-028 (3) 提出；负责人决定"被 B8 移除的就是那个接单人"。English: raised by a2 in CI-B-028 (3); the owner decided "the taker removed by B8 is that taker".
- fix / choice: 中文：在 `apply` 里取新的接单人，为空时取转换前的接单人（只在 B8 时不同），`omitempty` 让没有接单人时字段缺省。未采用：写 null（schema 允许，但缺省让旧的整载荷比较在无接单人时不变）。English: `apply` takes the new taker, falling back to the one before the transition (only B8 differs); `omitempty` leaves the field out when there is none. Not taken: writing null (allowed, but absent keeps the no-taker payload unchanged).
- result: 中文：18 个比较整载荷的测试按新字段更新；新测试覆盖 B2、B5、B7、B8、B8b 带 taker_id，B3b（open）和 B4 不带；`bounty`、`cmd/api`、`cmd/worker` 集成测试全部通过。English: 18 whole-payload tests updated for the new field; new tests cover taker_id on B2, B5, B7, B8, B8b and its absence on B3b from open and B4; `bounty`, `cmd/api` and `cmd/worker` integration tests all pass.
- follow-up: 中文：a2 用 `taker_id` 和 `PartiesOf` 补上 `no_taker`、`reopened`、`ai_failed`、`precheck_failed`。English: a2 adds `no_taker`, `reopened`, `ai_failed` and `precheck_failed` with `taker_id` and `PartiesOf`.
