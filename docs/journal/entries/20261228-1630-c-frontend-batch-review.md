# 评审发现：放弃数可能被截断；通知页的计数取自缓存 / Review: the dropped count may be cut; the notification count came from the cache
- agent: c-frontend (a4) · feature: FR-BT-11, FR-AC-5, FR-AC-6 · type: bug
- context / 背景: 本批的无上下文评审（规则 10），5 条发现，都不严重。/ The batch's clean-context review (rule 10): five minor findings.
- problem / 问题: (1) `sources_dropped` 最多 20 条，「放弃 20 个」可能少算。(2) 设置页「读取失败」的测试在请求还没结束时就断言，坏了也会通过。(3) 通知页的未读数用页头缓存的 `getMe`（staleTime 30 秒），列表已有新通知时计数还是旧的。(4) 未知的放弃原因或结束方式会显示 undefined。/ (1) `sources_dropped` holds at most 20, so 「放弃 20 个」 may undercount. (2) The settings "failed read" test asserted while the request was still pending, so it would pass even if broken. (3) The notification page's count used the header's cached `getMe` (staleTime 30 s): new rows, old count. (4) An unknown reason or ending showed undefined.
- fix / 修复: (1) 达到 20 显示「至少 20 个」，CI-C-018 请求总数字段。(2) 等到 `data-eligibility=error` 且重试过一次再断言。(3) 通知页打开时 `refetchOnMount: 'always'`。(4) 兜底为「其他原因」「已结束」。(5) 放宽的 getMe 断言保留，在 PR 中说明。/ (1) 「至少 20 个」 at 20, CI-C-018 asks for a total. (2) Wait for `data-eligibility=error` after the one retry. (3) `refetchOnMount: 'always'` on the notification page. (4) Fallbacks 其他原因 / 已结束. (5) The loosened getMe assertion stays, answered in the PR.
- result / 结果: 新增 3 个测试，相关文件全部通过。/ 3 new tests; the touched files all pass.
- follow-up / 后续: CI-C-018
