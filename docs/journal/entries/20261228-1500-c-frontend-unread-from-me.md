# 通知红点改读 getMe；未读筛选交给服务端 / The notification dot reads getMe; the 未读 filter asks the server
- agent: c-frontend (a4) · feature: FR-AC-5 (CI-C-016 (4)(5)) · type: trade-off
- context / 背景: 以前红点每分钟读一次通知第一页，未读数只数已加载的行，「未读」只筛已加载的行。/ The dot used to read the first notification page every minute, the count only counted loaded rows, and 「未读」 only filtered loaded rows.
- decision / 决定: 红点和计数取 `UserMe.unread_notifications`；页头仍每分钟读一次，但读的是 `getMe`（一行），不是一页通知；标为已读后 `['me']` 和通知列表都失效重读。缺这个字段的旧服务端：红点不显示（契约：缺省 = 0），通知页的计数退回到数已加载的行。/ Dot and count come from `UserMe.unread_notifications`; the header still re-reads once a minute, but `getMe` (one row) instead of a page; a mark invalidates `['me']` and the lists. An older server without the field: no dot (contract: absent = 0), and the page's count falls back to the loaded rows.
- choice / 选择: 行的链接按 `link.kind` 映射，`id` 不是 ULID 就不做链接，避免把服务端文本拼进路径；点开未读行顺带标为已读。/ Row links map `link.kind`; an `id` that is not a ULID gives no link, so server text never goes into a path; following an unread row marks it read.
- result / 结果: `describe('FR-AC-5'` 16 个测试通过。/ 16 tests under `describe('FR-AC-5'` pass.
- follow-up / 后续: none
