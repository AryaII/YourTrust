# 评测说明自己的答案 / The evaluations explain themselves (owner brief 2026-12-31 (2))
- agent: d-ai (a3)
- feature: 评测工具（不翻转功能）/ evaluation tooling (no feature flip); FR-BT-5, FR-BT-11 evals
- type: trade-off
- context: 中文：首次真实调用（`qwen-flash`）显示模型在初审和核实中都过于谨慎，但报告不打印理由，看不出原因。English: the first real calls (`qwen-flash`) showed the model too careful in pre-check and verify, but the report prints no reasons, so nobody can see why.
- problem / decision: 中文：打印理由会打破"从不打印样本文本或理由"的规则；"合成文件"怎么判定？按路径或文件名会让换进来的真实数据被误认。English: printing reasons breaks the rule "never sample text or reasons"; how does a file count as synthetic? A path or file name would let real data dropped in its place pass.
- fix / choice: 中文：标记写在文件里：开头注释中有一行恰好是 `# yt-eval: synthetic`；未标记的文件用 `--explain` 直接退出 2，不调用模型。核实步骤来自 trace 与 history（`VerifyHandler` 可选 `observe`，生产不用）和原始输出（`Recorder`，一步恰好一次成功调用）。`--ids` 对未知 id 报错，避免拼错时少跑样本。English: the mark lives in the file: a leading comment line exactly `# yt-eval: synthetic`; `--explain` on an unmarked file exits 2 before any model call. Verify steps come from the trace and history (optional `observe` on `VerifyHandler`, unused in production) and the raw outputs (`Recorder`: one step is exactly one successful call). `--ids` rejects unknown ids so a typo never runs fewer samples.
- result: 中文：`pytest` 2250 通过（新增 26 个，两种引擎都测）；README 记录首轮真实数字与假模型基线并列。English: `pytest` 2250 passed (26 new, both engines); the README records the first real figures next to the fake baseline.
- follow-up: 中文：负责人用 `--explain --ids` 重跑 12 个失败样本，再一起决定改样本、提示词还是步数上限。English: the owner reruns the 12 failed samples with `--explain --ids`; then we decide together on samples, prompts or the step limit.
