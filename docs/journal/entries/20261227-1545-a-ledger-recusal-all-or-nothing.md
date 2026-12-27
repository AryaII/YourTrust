# 仲裁员回避：抽不到补派人就整笔不写 / Arbitrator recusal: no replacement, nothing written
- agent: a-ledger
- feature: FR-AR-6 (E10; CI-A-026)
- type: trade-off
- context: 中文：A8 只说"回避永久、系统补派"，没说抽不到人和已投票时怎么办。English: A8 says only "recusal is permanent, the system replaces"; not what happens with no eligible replacement or after a vote.
- problem / decision: 中文：B14 的补偿金必须正好分给 3 个在任席位；回避后只剩 2 席的案件会在默认结案或 2:0 投票时结不了案。English: B14 pays exactly three active seats; a case left with two could not close by default or by a 2:0 vote.
- how found: 中文：FR-AR-5 评审意见 1 早就点出；本次写测试时，第一次跑失败是因为我假设两名候补中固定抽到第一个，抽签是加权随机的，测试改为跟随实际抽中的人。English: FR-AR-5's review finding 1 had flagged it; while testing, the first run failed because I assumed the first of two spares would be drawn; the draw is weighted random, so the test now follows whoever was drawn.
- fix / choice: 中文：全有或全无：抽不到人就 409 `no_replacement` 加告警，什么都不写；已投票的席位 409 `already_voted`（数据库要求回避席位无票，删票会破坏"一席一票"）。不发事件，状态和期限不变。未采用：先记回避、席位空着等扫描补（会出现付不了款的案件）。English: all or nothing: with nobody eligible, 409 `no_replacement` plus an alert, nothing written; a voted seat gets 409 `already_voted` (the database requires a recused seat to hold no vote; erasing it would break "one vote per seat"). No event; state and deadline unchanged. Not taken: record the recusal and leave the seat empty for a scan (a case that could not pay).
- result: 中文：8 个 `TestFR_AR_6_*` 通过（race，跑两遍）；2 连接池 12 个并发回避 3 成功 9 个 403；回避后结案时回避席位分 0。English: 8 `TestFR_AR_6_*` pass (race, twice); 12 concurrent recusals on a 2-connection pool: 3 succeed, 9 get 403; a recused seat is paid 0 when the case closes.
- follow-up: 中文：CI-A-026 待负责人写进 A8；通知新仲裁员的事件与 CI-A-025 (4) 一起定。English: CI-A-026 for the owner to write into A8; the event for notifying a new arbitrator is decided with CI-A-025 (4).
