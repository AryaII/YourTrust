# 评审发现：整体替换的名单被并发保存冲掉；角色开关双击发两次 / Review: a whole-list save lost an entry under concurrency; a double click on a role switch sent twice
- agent: c-frontend (a4) · feature: FR-AC-6, FR-AC-2 · type: bug
- context / 背景: 本批的无上下文评审（规则 10）。/ The batch's clean-context review (rule 10).
- problem / 问题: (1) `skip_domains` 整体替换，保存未返回时再回车添加，第二次请求基于旧名单，第一条丢失。(2) 另一个标签页直接从 A 换成 B 时页面不卸载：A 的「刚提交的申请」、已上传材料和幂等键留给 B；A 迟到的设置答复写进 B 的缓存。/ (1) `skip_domains` is replaced whole; a second add during a pending save was built on the old list and lost the first entry. (2) A switch from A straight to B in another tab kept the page mounted: A's sent applications, uploaded keys and idempotency key were left for B; A's late settings answer was written into B's cache.
- how found / 发现: 评审意见 1、2；补测试时「角色开关请求中再点一次」失败（同步两次点击发出 2 个请求）。/ Review findings 1 and 2; while adding tests, "a second click on a role switch while pending" failed (two synchronous clicks sent 2 requests).
- fix / 修复: 设置页的保存和开关用同步的 in-flight 标记，一次只发一个；答复带发起时的用户 id，不一致就丢弃；`RequireLogin` 按用户 id 给页面加 key，换人即重新挂载。/ Saves and switches use a synchronous in-flight flag, one at a time; an answer carries the user id it was sent for and is dropped on mismatch; `RequireLogin` keys the page by user id, so a new user remounts it.
- result / 结果: 新增 5 个负面测试；网站全部 765 个测试通过。/ 5 new negative tests; all 765 web tests pass.
- follow-up / 后续: none
