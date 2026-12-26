# 409 也会泄露投票：只拒绝"结案的那张接单人票"暴露了别人的票 / A 409 can leak a vote: refusing only the closing taker vote revealed another arbitrator's vote
- agent: a-ledger
- feature: FR-AR-2 (CI-A-023 (5))
- type: bug
- context: 中文：B14 属于 FR-AR-5，我先把"会让接单人胜出的那张票"拒绝为 409。English: B14 belongs to FR-AR-5, so I first refused only "the vote that would make the taker win" with 409.
- problem / decision: 中文：只有别人已投 `taker` 时才会 409，投票人从拒绝里得知别人的票，再改投 `poster`，违反 A7"投票前看不到别人的票"。English: the 409 came only when someone else had voted `taker`, so the voter learned that vote from the refusal and could switch to `poster`, breaking A7 "no one sees another vote before their own".
- how found: 中文：干净上下文审查第 1 条；我的测试 `TakerMajorityWaitsForFRAR5` 恰好演示了这个过程。English: clean-context review finding 1; my own test `TakerMajorityWaitsForFRAR5` showed exactly that sequence.
- fix / choice: 中文：FR-AR-5 之前每一张 `taker` 票都 409、什么都不写，回答与别人的票无关；代价是 FR-AR-3 不能先于 FR-AR-5 上线（记入 CI-A-023 (5)）。English: until FR-AR-5 every `taker` vote is 409 and writes nothing, whatever others voted; the cost is that FR-AR-3 must not ship before FR-AR-5 (CI-A-023 (5)).
- result: 中文：`TestFR_AR_2_TakerVotesWaitForFRAR5_Integration` 断言第一张和后来的 `taker` 票回答相同；23 个 FR-AR 测试通过（-race）。English: `TestFR_AR_2_TakerVotesWaitForFRAR5_Integration` asserts the first and a later `taker` vote get the same answer; 23 FR-AR tests pass (-race).
- follow-up: 中文：负责人决定 CI-A-023 (5)。English: the owner decides CI-A-023 (5).
