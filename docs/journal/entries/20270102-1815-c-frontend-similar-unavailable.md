# 相关说法暂不可用时不说"没找到" / "Related claims unavailable" is not "nothing found"

- 中文：type trade-off；CI-B-036 (1)。`lookupClaims` 可能回 200 加 `similar_unavailable=true`（相似闸门满或超时，`candidates` 为空）。
- 中文：取舍：`none` 加这个标记时，插件和网站都显示「可能相关暂时不可用，请稍后重试」，不显示「暂无说法」，网站的引导框不描边；`can_create` 不变，所以发起入口保留，只去掉邀请句。这样的答案插件不做 5 秒复用，网站发起页不缓存 60 秒，否则「重新查询」/重试会拿到同一个缺口。`exact` 加标记照常显示、照常复用（它本来就不显示相关说法）。
- 中文：服务端还没设这个字段（a2 做），测试都是假的答案；主页的网址查询也用同一个答案，所以一起改了。
- English: type trade-off; CI-B-036 (1). `lookupClaims` may answer 200 with `similar_unavailable=true` (the similarity gate is full or timed out, `candidates` empty).
- English: trade-off: on a `none` answer with the flag, the panel and the website show 「可能相关暂时不可用，请稍后重试」, not 「暂无说法」, and the website's guide box is not outlined; `can_create` is unchanged, so the entry to start a claim stays, without the invite line. Such an answer is not reused for 5 s in the panel nor kept for 60 s on the create page, or 「重新查询」 / retry would return the same gap. An `exact` answer with the flag shows and is reused as before (it never shows related claims).
- English: the server does not set the field yet (a2 builds it), so the tests use fake answers; the home page's URL query uses the same answer, so it follows too.
