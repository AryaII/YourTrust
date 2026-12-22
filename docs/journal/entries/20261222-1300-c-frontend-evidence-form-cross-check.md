# 证据表单：“链接或材料至少一个”放在字段规则里会读到旧值 / Evidence form: "link or material" as a field rule read a stale value
- agent: c-frontend
- feature: FR-CL-5 (提交证据 / submit evidence, E31); web PR 3
- type: bug, trade-off
- context（中）：证据的来源是链接或材料，至少一个（E31）。第一版把这个跨字段检查写在“来源链接”字段的校验规则里，规则里读材料字段的当前值。/ (EN) The source is a link or materials, at least one (E31). The first version put this cross-field check into the source-link field's rule, which read the materials field's current value.
- problem（中）：选了文件再提交，表单仍报「请填写来源链接或上传材料」，或者校验被丢弃（`errorFields` 为空），证据发不出去。Ant Design 的 Upload 在异步的 `beforeUpload` 之后才把文件写进表单，提交时的校验和这次写入交错，表单把校验判为过期。/ (EN) After picking files, submit still said 「请填写来源链接或上传材料」, or the validation was discarded (`errorFields` empty) and nothing was sent. Ant Design's Upload writes the files into the form after its async `beforeUpload`; the submit's validation interleaved with that write and the form marked it out of date.
- how found（中）：带材料的两个测试连续失败 3 次；加日志看到 `onFinishFailed` 的 `errorFields` 为空。另有一处是测试工具的问题：`mockFetch` 把所有请求体当 JSON 解析，文件 PUT 因此失败。/ (EN) The two material tests failed 3 runs in a row; a log showed `onFinishFailed` with empty `errorFields`. A second cause was in the test helper: `mockFetch` parsed every body as JSON, so the file PUT failed.
- fix（中）：字段规则只查链接格式；“至少一个”在 `onFinish` 里用提交的值检查，结果写回来源字段。测试等文件出现在列表里再提交；`mockFetch` 只解析 JSON 请求体。没采用：给规则加 `dependencies`（仍然和 Upload 的异步写入交错）。/ (EN) The field rule checks the link's form only; "at least one" is checked in `onFinish` from the submitted values and written back to the source field. Tests wait for the files to appear in the list before submitting; `mockFetch` parses JSON bodies only. Not taken: `dependencies` on the rule (still races the Upload's async write).
- result（中）：网站 240 个测试全部通过（本 PR 新增 31 个）。/ (EN) All 240 web tests pass (31 new in this PR).
- follow-up（中）：CI-C-003。/ (EN) CI-C-003.
