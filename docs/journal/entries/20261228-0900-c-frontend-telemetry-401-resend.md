# 埋点 401 后去掉令牌重发一次：同一批原样发，不补 anon_id / A 401 on postEvents resends the batch once without the token: same body, no anon_id added
- agent: c-frontend (a4) · feature: NFR-EVT (CI-D-013 (7)), FR-PL-6 (CI-C-014, CI-B-022 (1)) · type: trade-off
- context / 背景: 负责人选 (a)：`postEvents` 回 401 时客户端去掉令牌重发。网站和插件的会话 fetch 已经先刷新一次。/ The owner chose (a): on 401 from `postEvents` the client resends without the token. The web and extension session fetch already refresh once first.
- decision / 决定: 只有带令牌的一批、刷新后仍是 401 才重发，且只重发一次；请求体原样（`event_id`、`event_time` 不变），不补 `anon_id`。/ Only a signed-in batch that is still 401 after the refresh is resent, once; the body is unchanged (`event_id`, `event_time` kept) and no `anon_id` is added.
- why / 原因: 服务端按 (event_id, event_time) 去重；给已登录时的事件补上 anon_id 会把匿名标识和账号的 session_id 连起来（12.4）。不带两者的事件只损失归属，不泄露关联。/ The server dedupes by (event_id, event_time); adding an anon_id to a signed-in event would link it to the account's session_id (12.4). An event with neither only loses attribution and links nothing.
- result / 结果: 网站 3 个、插件 3 个 `NFR-EVT` 测试（重发一次且原样；访客 401 不重发；429 不重发）通过；`ai_judge` 触发和 `url_hash` 各有 `FR-PL-6` 测试。/ 3 web and 3 extension `NFR-EVT` tests (one unchanged resend; guest 401 not resent; 429 not resent) pass; `ai_judge` and `url_hash` each have an `FR-PL-6` test.
- follow-up / 后续: none
