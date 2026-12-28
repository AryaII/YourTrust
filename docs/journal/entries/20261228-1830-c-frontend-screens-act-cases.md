# 截图用例缺 fixture，CI 没发现 / A screenshot case lacked a fixture and CI did not see it
- agent: c-frontend (a4)
- feature: FR-AC-6 (screenshot case `web-settings-roles-refused`)
- type: bug
- context / 背景: 负责人在主机上跑截图，`web-settings-roles-refused` 报 "API calls without a fixture: GET /api/v1/settings/eligibility"（两次）。/ The owner's screenshot run failed `web-settings-roles-refused` with "API calls without a fixture: GET /api/v1/settings/eligibility" (twice).
- problem / 问题: 用例靠资格读取失败来画图，却没给它 fixture；`cases.test.tsx` 跳过所有带 `act` 的用例，所以 CI 从没画过它。/ The case relied on the eligibility read failing but had no fixture for it; `cases.test.tsx` skipped every case with `act`, so CI never drew it.
- how found / 发现: 负责人的截图运行；去掉 fixture 后新测试失败：`expected [ 'GET /api/v1/settings/eligibility' ] to deeply equal []`。/ The owner's run; without the fixture the new test fails with that line.
- fix / choice / 做法: 给该路由显式的 404 `NOT_FOUND`（4xx 不重试，画面不变）；`cases.test.tsx` 也画带 `act` 的用例，到 `ready` 为止并检查 `missing`。没选：在 jsdom 里模拟 Playwright 的点击。/ An explicit 404 `NOT_FOUND` for the route (a 4xx does not retry; same picture); `cases.test.tsx` draws the `act` cases up to `ready` and checks `missing`. Not taken: emulating Playwright's clicks in jsdom.
- result / 结果: 网站测试 840 → 853（多了 13 个带 `act` 的用例），全部通过；其余带 `act` 的用例逐个查过点击之后的请求，没有同样的缺口。/ Web tests 840 → 853 (13 `act` cases added), all green; every other `act` case was checked by hand for calls after the click: no other gap.
- follow-up / 后续: none
