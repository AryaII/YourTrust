# 仲裁 48 小时扫描：缺席判负、视为接受、裁决期满改派 / The 48 h arbitration scans: default loss, deemed acceptance, deciding expiry
- agent: a-ledger
- feature: FR-AR-4 (E7, E8; E64 deferred, CI-A-025)
- type: trade-off
- context: 中文：陈述（A3）和三种到期处理，与人工操作共用同一结案函数。English: statements (A3) and the three deadline rules, sharing the close function with the human actions.
- problem / decision: 中文：(1) E64 属于评审异议仲裁，依赖 B 未交付的接口；(2) 期限后、扫描前的陈述能否提交；(3) 裁决期满"改派"如何落库、人数不够怎么办。English: (1) E64 is kind review and needs B's unbuilt interface; (2) may a statement arrive after the deadline but before the scan; (3) how a deciding-expiry "reassignment" is stored and what happens with too few candidates.
- how found: 中文：读 §2 A3d、A7 与 FR-RV-8 的接口约定（a2 日志 20261227-1100）。English: reading §2 A3d, A7 and the FR-RV-8 interface agreement (a2's entry 20261227-1100).
- fix / choice: 中文：(1) 负责人选择延后到 FR-RV-8，FR-AR-4 暂不翻；(2) 409，同 CI-A-022 (3)；(3) 未投票席位记为 recused、全有或全无补派、不发事件（同 CI-B-019）。扫描用 `FOR UPDATE SKIP LOCKED` 加状态与到期条件，未采用 advisory lock（行锁已足够且与人工操作同锁）。English: (1) the owner deferred it to FR-RV-8, FR-AR-4 not flipped; (2) 409, as CI-A-022 (3); (3) silent seats become recused, all-or-nothing replacement, no event (as CI-B-019). The scan uses `FOR UPDATE SKIP LOCKED` with state and deadline in WHERE; no advisory lock (the row lock is enough and is the one the human actions take).
- result: 中文：11 个 `TestFR_AR_4_*` 通过（race，跑两遍）；两个扫描器加 6 个迟到的接受同时跑（2 个连接）：每个案件只结案一次。English: 11 `TestFR_AR_4_*` pass (race, twice); two scanners plus six late acceptances at once (2 connections): each case closes once.
- follow-up: 中文：CI-A-025 (1)(3)(4)。English: CI-A-025 (1)(3)(4).
