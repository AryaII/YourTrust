# 随机访客编号让整页断言偶发失败 / A random guest id made whole-page assertions flaky
- agent: c-frontend
- feature: FR-CL-3, FR-PL-2 (FR-AC-8 guest id); test-only fix
- type: bug
- context: 中文：说法页测试断言整页文字里没有 '50'，页头却显示「访客」+ 随机 UUID 前 6 位。/ English: a claim-page test asserted '50' nowhere in the page text, while the header shows 「访客」 + the first 6 hex characters of a random UUID.
- problem / decision: 中文：随机编号含 "50" 时测试失败（约 2%，在 #107 上见到 53b50e）；插件 FR-PL-2 用同一模式断言 '4321'。/ English: the test failed when the random id contained "50" (about 2 %, seen on #107 as 53b50e); the extension's FR-PL-2 test used the same pattern with '4321'.
- how found: 中文：#107 的 CI 失败，与该 PR 无关；随后 grep 整页 textContent 的否定断言。/ English: a CI failure on #107 unrelated to it; then a grep for negative assertions on whole-page textContent.
- fix / choice: 中文：测试里固定访客编号 fedcba00-…（显示部分无数字，web 在 setup.ts 和 resetAll，插件在 fakeApi 的 setup）；说法页的票数改为 987654。没改页面。/ English: fixed guest id fedcba00-… in tests (no digit in the shown part; web in setup.ts and resetAll, extension in fakeApi's setup); the claim-page vote count is now 987654. The page is unchanged.
- result: 中文：web 347 个、插件 182 个测试全绿；共找到 2 处。/ English: web 347 and extension 182 tests green; 2 cases found.
- follow-up: none
