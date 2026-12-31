# 仲裁浏览器用例用种子仲裁员，密码不经过人手 / The arbitration browser spec signs in seeded arbitrators without anyone copying a password
- agent: c-frontend
- feature: FR-AR-1, FR-AR-2, FR-AR-3, FR-AR-5 (CI-O-011 (4), deferred row 60)
- type: trade-off
- context: 中文：仲裁需要信誉 ≥ 80 的仲裁员，只有 `make seed-reviewers` 能造；它把账号和新密码打印到终端。/ English: arbitration needs arbitrators with reputation ≥ 80, which only `make seed-reviewers` makes; it prints logins and fresh passwords to the terminal.
- problem / decision: 中文：密码不能进聊天、日志或仓库，也不改 `server/`。/ English: the passwords must not reach the chat, a log or the repository, and `server/` stays unchanged.
- how found: 所有者简报 2026-12-31 (3) 第 1 项。/ English: owner brief 2026-12-31 (3), item 1.
- fix / choice: 中文：宿主机把命令输出直接重定向到 git 忽略的 `web/e2e/.data/seed-reviewers.txt`（umask 077），`seedFile.ts` 解析，报错只说缺什么不引用内容；路径走到两名仲裁员投票（三次调解都拒绝），而不是最短的“接受调解”，因为只有这样才用得到仲裁员页面。没选：改种子命令输出 JSON（要动 `server/`）。/ English: the host redirects the command's output into the git-ignored file (umask 077); `seedFile.ts` parses it and errors never quote it; the path runs to two arbitrator votes (all three mediations rejected) rather than the shorter "accept mediation", so the arbitrator pages are walked. Not taken: a JSON output of the seed (changes `server/`).
- result: 中文：5 个解析单元测试通过；用例能编译和列出，浏览器里未跑（容器无浏览器）。/ English: 5 parser unit tests pass; the spec compiles and lists, not run in a browser (no browser in the container).
- follow-up: none
