# 悬赏动作的幂等键：得到明确答复后就换新键 / Bounty action keys: a definite answer ends the key
- agent: c-frontend
- feature: FR-BT-3 (接单 / take, E49 E51), FR-BT-6, FR-BT-7; web PR 5
- type: trade-off, bug
- context（中）：网站其他表单的做法是“同一请求体保留同一个键，直到成功”。接单、验收、接受结果这些按钮没有请求体，按钮每次点击的内容都一样。/ (EN) Elsewhere the website keeps one key per request body until it succeeds. Take, accept and accept-result have no body, so every click looks the same.
- problem（中）：服务端按键保存答复并在重放时返回它（conventions §6）。如果 409 E51「已有 3 单未完成」之后保留键，用户完成一单再点「接单」，会一直收到旧的 409。/ (EN) The server stores the answer under the key and replays it (conventions §6). Keeping the key after a 409 E51 would replay that refusal forever, even after the user finished a bounty.
- decision（中）：只有没得到明确答复时（网络错误、5xx、`REQUEST_IN_PROGRESS`）才保留键用于重试；成功或任何 4xx 之后，下一次点击换新键。测试：网络错误 → 同一个键；409 → 下一次新键。没采用：每次点击都换新键（网络断开后重试可能执行两次）。/ (EN) The key is kept for a retry only when no definite answer came (network error, 5xx, `REQUEST_IN_PROGRESS`); after a success or any 4xx the next click gets a new key. Tested: network error → same key; 409 → new key next time. Not taken: a new key per click (a retry after a dropped connection could act twice).
- bug（中）：第一版成功后同时让详情和 `['bounties']` 失效，而详情的键就在 `['bounties']` 下面，于是详情读了两次。测试断言 GET 次数时发现，现在只让 `['bounties']` 失效。/ (EN) The first version invalidated both the detail and `['bounties']`, which already covers the detail key, so the detail was read twice. Found by a test that counts GETs; now only `['bounties']` is invalidated.
- result（中）：网站 313 个测试全部通过（本 PR 新增 31 个）。/ (EN) All 313 web tests pass (31 new in this PR).
- follow-up（中）：CI-C-005（提交材料没有下载地址）。/ (EN) CI-C-005 (submission materials have no download URL).
