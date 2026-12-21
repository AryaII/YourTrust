# 评审发现：Go 的 net/url 和浏览器的 WHATWG 解析结果不同，url_hash 会对不上 / Review: Go's net/url and the browser's WHATWG parser disagree, so url_hash would not match
- agent: b-content (a2) · feature: FR-CL-2（为 FR-PL-1 准备的网址规范化 / URL normalisation for FR-PL-1） · type: bug
- context: 插件和网站用 `new URL`（WHATWG），服务端用 Go 算 `url_hash`；精确匹配要求三端结果逐字节相同 / the extension and site use `new URL` (WHATWG), the server computes `url_hash` in Go; exact match needs byte-identical results
- problem: `idna.Lookup` 开启 STD3 和连字符检查，`my_host`、`ab--cd` 被拒；`EscapedPath` 把 `|` `^` 编成 `%7C` `%5E`；`%zz` 和 `\` 被拒。36 个共享用例都没覆盖，所以测试全绿 / `idna.Lookup` rejects `my_host` and `ab--cd`; `EscapedPath` encodes `|` `^`; `%zz` and `\` were refused. None of the 36 shared cases covered this, so tests were green
- how found: 干净上下文评审（规则 10）写探针程序对比 / clean-context review (rule 10) with probe programs
- fix: 按 WHATWG 状态机手写拆分（特殊协议、反斜杠、点段、百分号编码集合、主机解码、IPv4/IPv6）；idna 用 WHATWG 参数。未选：继续用 `net/url` 再打补丁（每个差异一个补丁，永远补不完）/ hand-written split following the WHATWG state machine; idna with WHATWG parameters. Rejected: patching `net/url` case by case (never complete)
- result: 36 个共享用例和 35 个新 WHATWG 用例通过 / 36 shared cases and 35 new WHATWG cases pass
- lesson: 跨语言的“同一个算法”要靠共享的用例文件保证；用例只覆盖正常路径时，分歧在边角里。新用例已在 CI-B-002 提议加入共享文件 / a "same algorithm" across languages is only as good as its shared cases; proposed adding the new ones (CI-B-002)
