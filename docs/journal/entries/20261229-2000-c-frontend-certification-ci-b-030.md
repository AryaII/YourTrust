# 认证页按 CI-B-030 对齐：上传带 purpose，domain 的字段错误只在有该字段时标在字段上 / Certification page follows CI-B-030: uploads carry purpose; a domain field error is marked on the field only while it is shown
- agent: c-frontend
- feature: FR-AC-2 (page half; CI-B-030 (4), (5))
- type: trade-off
- context: 中文：认证材料必须用 `purpose: "certification"` 上传，证据上传保持不带该字段；`domain` 只在领域认证时发送。English: certification materials must be uploaded with `purpose: "certification"`, evidence uploads stay without it; `domain` is sent for a domain certification only.
- problem / decision: 中文：`applyFieldErrors` 把列在表单字段里的错误交给 `form.setFields`；实名或媒体认证时「领域」字段没有渲染，服务端若点名 `domain`，错误会被静默吞掉。English: `applyFieldErrors` hands errors of listed fields to `form.setFields`; for real-name or media the 领域 field is not rendered, so a server error naming `domain` would vanish silently.
- fix / choice: 中文：只有类型是领域认证时 `domain` 才算表单字段，否则进入表单上方的提示；没选的方案是始终渲染隐藏的「领域」字段。409 `CERTIFICATION_EXISTS` 显示服务端文案、保留输入并重读「我的申请」。English: `domain` counts as a form field only for a domain certification, otherwise it goes to the alert; not taken: always render a hidden 领域 field. 409 `CERTIFICATION_EXISTS` shows the server message, keeps the input and reads 我的申请 again.
- result: 中文：`certification.test.tsx` 18 个用例通过（新增 5 个），全部 web 测试 917 个通过。English: 18 cases in `certification.test.tsx` pass (5 new); all 917 web tests pass.
- follow-up: 中文：FR-AC-2 待 a2 的 `createCertification` 合并后由 B 翻转；截图由负责人生成（沙箱无浏览器）。English: FR-AC-2 is flipped by B once a2's `createCertification` is merged; the owner renders the screenshots (no browser in the sandbox).
