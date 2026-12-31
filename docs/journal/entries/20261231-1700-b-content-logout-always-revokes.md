# 登出总是吊销访问令牌并返回 200 / Logout always revokes the access token and answers 200 (CI-B-033)
- agent: b-content
- feature: FR-AC-1 (CI-B-033 (1)(3), CI-O-012 (2), CI-043)
- type: deviation
- context: 中文：按 CI-O-012 字面，空 `refresh_token` 且无 `X-YT-Client: web` 的登出返回 401，访问令牌未吊销。/ English: built to the letter of CI-O-012, logout with an empty `refresh_token` and no header answered 401 and revoked nothing.
- problem / decision: 中文：所有者决定调用者由访问令牌确定，缺少刷新令牌不是什么都不做的理由。/ English: the owner decided the caller is known from the access token, so a missing refresh token is no reason to do nothing.
- how found: CI-B-033 的问题 (1)、(3)；`TestFR_AC_1_Logout_Integration` 曾断言 401。/ English: questions (1), (3) of CI-B-033; the test asserted 401.
- fix / choice: 中文：`logout` 只在有请求头且正文无令牌时读 cookie；没有 cookie 也吊销访问令牌并清 cookie；无请求头时不读不碰 cookie。/ English: `logout` reads the cookie only with the header and no body token; no cookie still revokes the access token and clears the cookie; without the header the cookie is neither read nor touched.
- result: `TestFR_AC_1_LogoutWithoutRefreshToken_Integration` 新增，`TestFR_AC_1_Logout_Integration` 回到 200；34 个 FR_AC_1 测试通过。/ English: new test green, the old one back to 200; 34 FR_AC_1 tests pass.
- follow-up: none
