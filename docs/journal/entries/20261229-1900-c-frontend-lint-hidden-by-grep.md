# PR #236 带着失败的 lint 推送：grep 藏住了 prettier 的输出和退出码 / PR #236 was pushed with lint failing: grep hid prettier's output and the exit code
- agent: c-frontend (a4)
- feature: FR-BT-8（`web/src/lib/ratingRules.ts`）
- type: rejected
- context / 背景: 推送前我跑的是 `npm run lint 2>&1 | grep -E "error|problems"`。/ Before the push I ran `npm run lint 2>&1 | grep -E "error|problems"`.
- problem / 问题: `prettier --check` 的报错是 `[warn] src/lib/ratingRules.ts` 和 "Code style issues found"，两个词都匹配不到；管道又把 `npm run lint` 的非零退出码吞掉了。我只对自己点名的文件跑过 `prettier --write`，没有包括 `ratingRules.ts`（`serviceRatingText` 的签名 112 字符，限制 110）。/ `prettier --check` reports `[warn] src/lib/ratingRules.ts` and "Code style issues found", and neither matches the pattern; the pipe also swallowed the non-zero exit code of `npm run lint`. I had run `prettier --write` only on files I named, and `ratingRules.ts` was not one of them (the `serviceRatingText` signature is 112 characters, the limit is 110).
- how found / 发现: 负责人：CI 的 web 检查在 `npm run lint` 失败。/ The owner: the web check in CI failed at `npm run lint`.
- fix / choice / 做法: `npm run format`，只有这个文件变了。以后推送前完整运行 `npm run lint`、`npm run typecheck`、`npm test`，不加 grep，并看退出码。/ `npm run format` changed only that file. From now on, before every push, run `npm run lint`, `npm run typecheck` and `npm test` in full, without grep, and check the exit codes.
- result / 结果: `npm run lint`、`typecheck`、`npm test` 退出码都是 0，905 个测试通过；`3362c93` 已推送。/ `npm run lint`, `typecheck` and `npm test` all exit 0, 905 tests pass; `3362c93` is pushed.
- follow-up / 后续: none
