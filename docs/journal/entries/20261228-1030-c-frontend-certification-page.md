# 认证申请：两个输入框并成一个 detail，「我的申请」只列本次提交 / Certification: two inputs become one detail, 「我的申请」 lists this visit's applications only
- agent: c-frontend (a4) · feature: FR-AC-2 (CI-C-016 (6)) · type: deviation, contract gap
- context / 背景: 按 `Certify.dc.html` 做认证申请页，接 `createCertification`（材料 1 到 5 个，需幂等键）。/ Built the certification page as `Certify.dc.html` on `createCertification` (1 to 5 materials, Idempotency-Key).
- decision / 决定: 契约只有 `detail`：原型的姓名和材料说明并成一个可选输入框，标签随类型变；没有读取本人申请的操作，右栏只列 `UserMe.certifications` 和本次刚提交的；材料复用证据的 `presignUpload` 上传。/ The contract has one `detail`, so the prototype's name and proof note are one optional box labelled by type; there is no read of one's applications, so the side column lists `UserMe.certifications` and what was just sent; materials reuse the evidence `presignUpload`.
- why / 原因: 不自造字段和接口；重试时同一请求体复用幂等键、已上传的材料不重传，网络错误后重提不会建两条申请。/ No invented fields or operations; a retry reuses the key for the same body and skips uploaded files, so a resend after a network error never creates two applications.
- result / 结果: 7 个 `FR-AC-2` 测试通过（访客、类型提示、领域申请完整请求、缺领域和缺材料不发送、网络失败后重试同键不重传、409 消息、400 材料过期）。/ 7 `FR-AC-2` tests pass (guest, type hints, the full domain request, missing domain and materials not sent, a retry after a network failure keeps the key and does not upload again, a 409 message, a 400 on expired materials).
- follow-up / 后续: CI-C-016 (6)
