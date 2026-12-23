# 发布费率改由服务器给出；钱包读到前不显示费用 / Publish fees come from the server; no cost before the wallet answers
- agent: c-frontend · feature: FR-BT-1, FR-BT-4 (CI-C-004 (4), CI-C-005 (1), CI-A-012 (2)) · type: bug + trade-off
- context / 背景: 发布页改读 `Wallet.bounty_fees`，悬赏页把 `materials` 显示成链接，「还可提交 n 次」只在 `allowed_actions` 含 `submit` 时显示。/ The publish page reads `Wallet.bounty_fees`, the bounty page shows `materials` as links, 「还可提交 n 次」 only when `allowed_actions` has `submit`.
- bug / 缺陷: `bounty_fees ?? 默认值` 在钱包还在读或读失败时也用 1 和 20% 算出费用，可能和服务器设置不一致。/ `bounty_fees ?? defaults` also priced the bounty with 1 and 20% while the wallet was loading or had failed, possibly unlike the server's settings.
- how found / 发现: 干净上下文审查（只看 diff 和验收条件）。/ The clean-context review (diff and acceptance criteria only).
- fix / 选择: 钱包回答前不显示明细；默认值只用于“服务器回答了但没有该字段”。余额不足仍只提示不阻止，因为余额会变、E1 由服务器判断。/ No breakdown before the wallet answers; the defaults only cover "answered without the field". A short balance still only warns: it can change, and the server decides E1.
- result / 结果: 网站 332 个测试全部通过（新增 5 个，其中一个是钱包 503 时不出现“发布费”）。/ Web: 332 tests pass (5 new, one is wallet 503 → no “发布费”).
- follow-up / 后续: `submissionsLeft` 仍用常量 3 显示剩余次数，等 `submission_count` 变为必填再看。/ `submissionsLeft` still shows the count from the constant 3; revisit when `submission_count` becomes required.
