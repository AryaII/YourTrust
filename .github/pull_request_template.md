<!--
这份模板会在你新建 PR 时自动填进描述框。中文在前、英文在后，两边写同样的事实；代码、命令、编号保持原样。
This template fills the PR description box automatically. Chinese first, English second, same facts; code, commands and ids stay as they are.
这个描述就是「七项汇报」：它显示在 GitHub 的 PR 页面上，合并后仍然保留。 / This description IS the seven-point report: it shows on the GitHub pull-request page and stays after the merge.
-->

## 七项汇报 / Seven-point report

### 1. 需求是什么 / What was asked
<!-- 对应的 features.json 编号、里程碑、验收条件 / feature ids, milestone, acceptance criteria -->
- 中文：
- English:

### 2. 整体流程是什么 / The overall flow
<!-- 这个功能从用户操作到数据落库、事件、界面的完整路径 / the whole path from user action to database, events and UI -->
- 中文：
- English:

### 3. 我负责哪一部分，代码逻辑是什么 / My part and how the code works
<!-- 改了哪些目录和文件，关键函数各做什么 / folders and files touched, what the key functions do -->
- 中文：
- English:

### 4. 为什么选这个方案 / Why this approach
<!-- 备选方案、取舍、与契约的关系 / alternatives, trade-offs, link to the contract -->
- 中文：
- English:

### 5. 遇到什么问题 / Problems met
- 中文：
- English:

### 6. 怎么定位和解决 / How I found and fixed them
- 中文：
- English:

### 7. 最后结果怎么样 / The result
<!-- 粘贴测试命令和输出的最后几行；列出没做完或没验证的部分 / paste the test command and the last lines of its output; list what is not done or not verified -->
- 中文：
- English:

```text
（测试输出 / test output）
```

## 完成定义检查 / Definition of done
- [ ] `make contract-check` 通过 / passes
- [ ] 单元测试和集成测试已新增并通过 / unit and integration tests added and passing
- [ ] `features.json` 里对应条目的 `passes` 和 `evidence` 已更新（只改这两个字段）/ `passes` and `evidence` updated (only those two fields)
- [ ] 没有改动契约文件；若需要改动，已在 `docs/contract-issues.md` 提出 / no contract file changed; change requests are in `docs/contract-issues.md`
- [ ] 没有提交密钥、`.env`、令牌 / no secrets, `.env` files or tokens committed
- [ ] 若改了一个「事实」（状态码、错误码、主题、字段），已按 `docs/doc-sync-map.md` 同步所有位置 / if a fact changed (code, topic, field), every place in `docs/doc-sync-map.md` is updated
- [ ] 已写开发日志（`docs/journal/entries/`）/ journal entry written
- [ ] 影响性能的改动（索引、热点查询、批量、缓存、声称更快）已附改前改后的数字，并在 `docs/perf/entries/` 加了一份；不涉及就写「不涉及」（`docs/conventions.md` §15）/ a change that affects performance (index, hot query, batch, cache, a claim of "faster") carries before-and-after numbers and one file in `docs/perf/entries/`; write "not applicable" otherwise (`docs/conventions.md` §15)

## 需要负责人决定的事 / Decisions needed from the owner
<!-- 没有就写「无 / none」 -->
- 无 / none
