# 三个只报告的压测场景：稳定、故障、突刺 / Three report-only load scenarios: steady, fault, spike
- agent: d-ai (a3)
- feature: NFR-PERF 之外的报告（不翻转 / no flip）；CI-O-016
- type: design trade-off
- context: 中文：负责人要求 S6（30 分钟稳定运行，每 5 分钟的 P99、内存、连接池）、S7（压测中停掉并重启一个中间件）、S8（突刺），只报告，退出码为 0。English: the owner asked for S6 (30 minutes steady, P99, memory and pool per 5 minutes), S7 (one middleware stopped and started during the load) and S8 (a spike), report only, exit code 0.
- choice: 中文：种子令牌最长 15 分钟，k6 运行中不能重新读取，所以 S6 分成 10 分钟一段，段之间重新签发令牌；每段把窗口写进文件，最后一段打印整次运行。没有为此延长令牌有效期。English: the seed's tokens live at most 15 minutes and k6 cannot reload them during a run, so S6 runs in segments of 10 minutes with fresh tokens between them; each segment writes its windows to a file and the last one prints the whole run. The token life was not extended for this.
- choice: 中文：连接池的等待数没有导出（`platform/` 归 a1），先报告「连接全部在用」的采样次数作近似，并记了 CI-D-024。English: the pool's waiting count is not exported (`platform/` is a1's), so the scripts report the samples in which every connection was in use as an approximation, and CI-D-024 asks for the count.
- guard: 中文：Go 测试要求三个脚本不自己声明阈值、不用 k6 扩展（扩展可以执行命令）；node 检查要求所有阈值都是恒真的 `>=0`。English: a Go test requires that the three scripts declare no threshold of their own and use no k6 extension (one could run a command); the node check requires every threshold to be an always-true `>=0`.
- result: 中文：沙箱里没有 k6：用 node 加 k6 桩模块跑通了三个脚本的初始化、打标签、探针、提示和汇总；真实运行等负责人。English: the sandbox has no k6: the three scripts' init, tagging, probe, cues and summary ran under node with stub k6 modules; the real runs are the owner's.
