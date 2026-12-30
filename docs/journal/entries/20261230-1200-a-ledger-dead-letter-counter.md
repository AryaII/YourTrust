# 死信计数：只在死信主题确认后计一次，topic 与 lag 同值 / Dead-letter counter: counted once after the DLQ acknowledged, topic labelled like the lag
- agent: a-ledger
- feature: `docs/deferred.md` 第 24 行 / row 24 (no FR; CI-O-010 follow-up)
- type: trade-off
- context: 中文：`yt_kafka_dead_letters_total{group,topic}` 由 `platform/metrics` 导出；worker 里所有 Go 消费者（包括 telemetry 的慢路径）都经过 `kafka.Consumer.deadLetter`，没有需要别人改的调用点。English: `yt_kafka_dead_letters_total{group,topic}` is exported by `platform/metrics`; every Go consumer of the worker (telemetry's slow path too) dead-letters through `kafka.Consumer.deadLetter`, so no call site sits in another agent's file.
- problem / decision: 中文：何时计数？`topic` 填源主题还是 `.dlq`，带不带命名空间前缀？English: when to count, and does `topic` hold the source or the `.dlq` topic, with or without the namespace prefix?
- fix / choice: 中文：死信主题确认之后计一次；发布失败的重试不计，关停时从未确认的也不计。`topic` = 消费到的源主题，与 `kafka_consumer_lag` 同值（CI 和生产无前缀，开发环境带本进程固定的 `YT_NS`，仍是闭集），两个指标可以直接对照。没选去掉前缀：`Consumer` 不知道命名空间，名字只能在 `platform/ns` 里拼。English: count once after the dead-letter topic acknowledged; a refused publish that is retried is not counted, nor one never acknowledged before shutdown. `topic` = the source topic as consumed, the same value as `kafka_consumer_lag` (plain in CI and production, with the process's fixed `YT_NS` in dev, still a closed set), so the two metrics line up. Not chosen: stripping the prefix, since `Consumer` does not know the namespace and only `platform/ns` builds names.
- result: 中文：6 个新测试在 `-count=2` 下通过；去掉计数调用后其中 3 个失败。English: 6 new tests pass with `-count=2`; with the counting call removed, 3 of them fail.
- follow-up: 中文：告警规则归负责人；ai-service 自己发 `ai.tasks.dlq`（D，第 54 行）。English: the alert rule is the owner's; ai-service dead-letters `ai.tasks` itself (D, row 54).
