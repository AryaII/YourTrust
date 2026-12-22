# 网站网址框：共用的网址用例表抓到两处遗漏 / Web URL box: the shared URL table caught two misses
- agent: c-frontend
- feature: FR-CL-2 (网址查询 / URL query); web PR 2
- type: bug, trade-off
- context（中）：网站的网址查询框先检查输入、算 `domain_hash`，再调用 `lookupClaims`。/ (EN) The website's URL box checks the input and computes `domain_hash` before calling `lookupClaims`.
- problem（中）：第一版要求以 `http://` 或 `https://` 开头，并用 `trim()` 去空白。/ (EN) The first version required `http(s)://` and used `trim()`.
- how found（中）：`src/lib/urlInput.test.ts` 跑 `testdata/url_normalize.json` 全部 70 个用例，有 2 个失败：`https:example.com/a`（WHATWG 能解析）和首尾带 C0 控制字符的输入。/ (EN) `src/lib/urlInput.test.ts` runs all 70 cases of `testdata/url_normalize.json`; 2 failed: `https:example.com/a` (WHATWG parses it) and input wrapped in C0 control characters.
- fix（中）：像 WHATWG 解析器一样去掉首尾 C0 控制字符和空白，只要求 `http:` 或 `https:` 开头。没采用的方案是从 `extension/` 引用 `normalizeUrl`：网站和插件是两个包，各有自己的构建。/ (EN) Strip C0 controls and whitespace as the WHATWG parser does, and require only an `http:`/`https:` scheme. Not taken: importing `normalizeUrl` from `extension/`; the two are separate packages with their own builds.
- result（中）：70 个用例全部通过，`domain_hash` 与插件、服务端一致。另一个取舍：喜爱度条没有分母，只显示点赞数（CI-C-002）。/ (EN) All 70 cases pass and `domain_hash` matches the extension and server. Another trade-off: the like bar has no base, so it shows a count (CI-C-002).
- follow-up（中）：CI-C-002。/ (EN) CI-C-002.
