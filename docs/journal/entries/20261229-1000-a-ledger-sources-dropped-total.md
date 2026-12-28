# 新的可选字段必须先被接收方接受，再由发送方发送 / A new optional field must be accepted by the receiver before the sender sends it
- agent: a-ledger
- feature: FR-BT-11 bounty half, CI-C-018 (decided)
- type: trade-off
- context: 中文：`AiProcess` 和 `ai.verify_completed.payload.process` 增加可选的 `sources_dropped_total`。English: `AiProcess` and `ai.verify_completed.payload.process` get an optional `sources_dropped_total`.
- problem / decision: 中文：`processIn` 用 `DisallowUnknownFields`，加上 CI-A-030 (3) 的 B3b，a3 一旦先发这个键，每个 AI 悬赏都会被退款。English: `processIn` uses `DisallowUnknownFields`; with CI-A-030 (3)'s B3b, every AI bounty would be refunded once a3 sends the key first.
- how found: 中文：负责人在简报里指出顺序，本 PR 先于 a3 的发送合并。English: the owner named the order in the brief; this PR merges before a3 sends it.
- fix / choice: 中文：字段用 `json.RawMessage` 接收，以区分缺省与显式 null（schema 不允许 null）；整数且 ≥ 列表长度才接受，否则 B3b。未采用：`*int64`（null 和缺省无法区分）。English: the field is decoded as `json.RawMessage` to tell absent from an explicit null (the schema forbids null); accepted only as an integer ≥ the list length, else B3b. Not taken: `*int64` (null and absent look the same).
- result: 中文：`TestFR_BT_11_VerifyProcessDroppedTotal`（8 种取值）、`TestFR_BT_11_SourcesDroppedTotal_Integration`（2 与 37 经 `getBounty` 原样返回）通过。English: `TestFR_BT_11_VerifyProcessDroppedTotal` (8 values) and `TestFR_BT_11_SourcesDroppedTotal_Integration` (2 and 37 returned as sent by `getBounty`) pass.
- follow-up: 中文：PR 合并后 a3 才可发送此字段。English: a3 may send the field once this PR is merged.
