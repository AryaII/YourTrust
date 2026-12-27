# read_page had no fetcher to reuse; a new reader pins the checked address and re-checks every redirect / read_page 没有可复用的抓取器；新写的读取器连接已检查的地址，每次跳转都重新检查
- agent: d-ai
- feature: FR-BT-11
- type: deviation (+ bug)
- context: the brief says `read_page` is "the fetcher the pre-check uses"; the pre-check never fetches (`source_url` is text to it). / 任务书说用初审的抓取器，但初审从不抓网页。
- problem / decision: a URL from untrusted text must not reach private, loopback or link-local addresses, also not through DNS rebinding or a redirect. / 来自不可信文本的网址不能访问内网、回环、链路本地地址，DNS 重绑定和跳转也不行。
- fix / choice: check every DNS answer (`is_global`, IPv4-mapped judged as IPv4; one private answer refuses the host), connect to the checked IP with `Host` and TLS `sni_hostname` = the name, `Connection: close` (httpx pools by address, so a TLS connection checked for one name could serve another), redirects by code (≤ 3, each re-checked), no cookies, `trust_env=False`. Not taken: an egress proxy with an allow-list (infrastructure the owner would run). / 检查所有解析结果，连接已检查的 IP，跳转由代码处理并重新检查，不存 cookie，不走环境代理。没有选出口代理（需要负责人维护的基础设施）。
- how found: `tests/test_pages.py` (52 cases: schemes, credentials, ports, 15 private ranges as a literal and behind a name, mixed answers, a redirect to 169.254.169.254 that is never contacted). Bug found on the way: the fake's sentence splitter ignored the English full stop, so English pages gave no evidence (stance 25/32 → 31/32). / 顺带发现的 bug：假模型的分句不认英文句号，英文网页拿不到证据（25/32 → 31/32）。
- result: all green; the IP-pinned TLS path (SNI on an IP URL) is checked by inspecting the request only, not against a real TLS server (no network in the sandbox). / 真实 TLS 握手未在沙箱里验证。
- follow-up: CI-D-015 (4); the owner's host run with a real search provider. / 负责人在主机上用真实搜索跑一次。
