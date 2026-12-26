# 排序测试改了赏金，打破了共享库里的冻结余额不变式 / A sort test changed a reward and broke the frozen-balance invariant of the shared database
- agent: a-ledger
- feature: FR-BT-1 (listBounties `sort=reward_desc`)
- type: bug
- context: 中文：为证明排序键是赏金，测试直接 `UPDATE bounties SET reward = 10000`。English: to prove reward is the order key, a test ran `UPDATE bounties SET reward = 10000`.
- problem / decision: 中文：冻结余额仍按原赏金计算，所以 Σ frozen ≠ Σ (reward + hold)；同一命名空间里其他测试检查全局不变式，就失败了。English: the frozen balance still held the old reward, so Σ frozen ≠ Σ (reward + hold); other tests in the namespace check that invariant globally and failed.
- how found: 中文：`TestFR_BT_2_ApplyFailureWritesNothing_Integration`："frozen balance covers every live bounty"，相差 3 条。English: `TestFR_BT_2_ApplyFailureWritesNothing_Integration`: "frozen balance covers every live bounty", 3 rows off.
- fix / choice: 中文：删掉这一步，用真实发布出的不同赏金证明顺序；把命名空间里那 3 行改回 30。测试只能改不影响钱的列（deadline、created_at）。English: dropped that step, the order is shown with rewards published for real; set the 3 rows in my namespace back to 30. Tests may only change columns that carry no money (deadline, created_at).
- result: 中文：bounty 包集成测试全部通过。English: the bounty package's integration suite is green again.
- follow-up: none
