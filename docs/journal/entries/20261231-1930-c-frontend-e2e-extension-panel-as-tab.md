# 插件侧边栏的浏览器用例：把侧边栏页面当标签页打开 / The extension browser spec opens the side panel's page as a tab
- agent: c-frontend
- feature: FR-PL-1, FR-PL-2 (CI-O-011 (4), deferred row 60)
- type: trade-off
- context: 中文：用 Playwright 加载未打包的插件，对 `make up` 的网站打开侧边栏。/ English: load the unpacked extension in Playwright and open the side panel against the site of `make up`.
- problem / decision: 中文：Playwright 点不到工具栏图标，`chrome.sidePanel.open` 又要用户手势；没有点击就没有 `activeTab` 授权。/ English: Playwright cannot click the toolbar icon, `chrome.sidePanel.open` needs a user gesture, and without that click there is no `activeTab` grant.
- how found: 读 `extension/src/sidepanel/deps.ts`（`readActiveTab` 查本窗口的活动标签页）和 manifest。/ English: reading `readActiveTab` (active tab of its own window) and the manifest.
- fix / choice: 中文：在同一窗口第二个标签页打开 `sidepanel.html`，把网站标签页切到前台后重新加载侧边栏页；被读的网页放在插件唯一的 host 权限 `https://localhost:8443` 上。没选：在测试里替换 `chrome.tabs.query`（测的就不是真插件了）。/ English: open `sidepanel.html` in a second tab of the same window, bring the site's tab to the front and reload the panel page; the page it reads is on the extension's one host permission. Not taken: stubbing `chrome.tabs.query` in the test (then it no longer tests the real extension).
- result: 中文：用例能编译和列出；按 `VITE_API_BASE_URL=https://localhost:8443` 的构建在容器里通过；浏览器里未跑。/ English: the spec compiles and lists; the build for that address passes here; not run in a browser.
- follow-up: 中文：若宿主机的 Playwright 镜像无头加载不了插件，再写 `CI-C` 条目。/ English: a `CI-C` entry if the host's Playwright image cannot load the extension headless.
