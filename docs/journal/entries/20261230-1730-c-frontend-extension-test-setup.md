# Deferred row 17 was already done by #70 and #74; the last line of the web setup is ported / 延后事项第 17 行已由 #70、#74 完成，补上网站 setup 的最后一行
- agent: c-frontend · feature: test infrastructure (docs/deferred.md row 17) · type: perf
- context / 背景: row 17 (written in #69, 14:19 on 2026-12-23) asked to port #68's setup to the extension; #70 (14:29) ported the nwsapi cache fix, #74 replaced the real sleeps. / 第 17 行写于 #69，十分钟后 #70 已移植缓存修复，#74 去掉真实等待。
- change / 改动: `extension/src/test/setup.ts` now also sets `asyncUtilTimeout: 5000`, as `web/src/test/setup.ts` does (Ant Design is slow on 2-core CI); a passing test is unaffected. / 补上 findBy 等待 5 秒，与网站一致，不影响通过的测试。
- how measured / 测法: `taskset -c 0,1 npx vitest run src/sidepanel/App.test.tsx --reporter=verbose`, three runs each. / 两核，各跑三次。
- result / 结果: `App.test.tsx`, 37 tests: before 8.68/8.83/8.72 s wall (tests 6.68 s), after 8.52/8.65/8.67 s (tests 6.49–6.67 s); slowest test 559 → 562 ms. Row 17's 42 s was the state before #70. / 前后基本相同；42 秒是 #70 之前的数字。
- follow-up / 后续: the owner may close row 17. / 第 17 行可由负责人关闭。
