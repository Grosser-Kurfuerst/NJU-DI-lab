# M3 前端体验优化实现方案（第 1、2、4、5 项）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.1（已按 Codex 评审 `01a28409` 修订） |
| **对应反馈** | [M3 使用反馈与优化清单](m3-feedback.md) 第 1、2、4、5 项（第 3 项“单独更新材料”另行设计与实施） |
| **基线提交** | `2d8c206` |
| **变更范围** | 纯前端（`web/`）与配套文档同步；**零后端改动、零数据库迁移、零 API 契约变更** |

---

## 一、目标与约束

### 1.1 目标
按最小修改原则一次落地四项高频前端体验优化：
1. **精简页面文案**：消除「受控 PDF」「强制建组」「跨组调人 / 调人」「批阅固化 / 固化客观分」「`run_seq`」等内部实现术语，精简登录页左侧介绍区，并补齐评测序号边界与客观分来源语义。
2. **对齐学生提交记录按钮**：修复「我的提交」表格中「文件」「自动评测」两列按钮换行错位、垂直未对齐与按钮挤折问题，且不新增表格横向滚动。
3. **补充实验管理批阅入口**：在「实验管理」列表每个实验操作栏补充「批阅与成绩」按钮，与实验大厅/详情页保持一致，且不额外拉宽整表总宽。
4. **批阅页改为左右布局**：桌面端将 `SubmissionReview.vue` 从上下堆叠改为左 PDF / 右评分面板双栏独立滚动，修复连续滚动模式放大/缩窄时的左侧裁切，窄屏（`≤ 1024px`）自动回退上下堆叠。

### 1.2 工程约束
- 不改动任何后端代码、接口字段名（如 `run_seq`、`valid_run_seq`、`graded_auto_score` 仅改展示文案）或路由鉴权规则。
- 复用现有设计系统变量（`var(--ink-primary)`、`var(--ink-muted)`、`var(--line-subtle)` 等）与 `PdfViewer.vue` 既有 `fill` 模式，**不改动 `PdfViewer.vue` 的渲染、懒加载、翻页与缩放 JS 逻辑**（仅补充 1 条 `fill` 模式 CSS 对齐规则；`fitWidth()` 保持点击时计算，不新增 `ResizeObserver`）。
- 保持 `MainLayout.vue` 的 `.shell.viewport-fit`（`height: 100vh; overflow: hidden;`）视口锁高机制，不引入新的外层滚动条。
- 同步更新 `web/scripts/verify-m3-ui.mjs` 中受文案调整影响的断言与描述，以及配套文档（`docs/student-guide.md`、`docs/implementation/phase-4-5.md`、`docs/requirements.md`、`docs/system-design.md`、`docs/optimization/m3-feedback.md`）；**保持 `docs/m3-acceptance.md` 历史验收记录原样**。
- **窄屏范围边界**：**不做完整手机端适配**，最小正式验收视口保持 `768×720`（平板/半屏）；仅通过 2 行 CSS 防止全站固定宽度 `<el-dialog>` 在 `< 768px`（如笔记本半屏 `600px` 或手机临时查看）下横向溢出裁切。

---

## 二、改动文件总览与规模预估

| 文件路径 | 改动类型 | 对应项 | 预估行数 |
| --- | --- | --- | ---: |
| `web/src/views/Login.vue` | 精简 `hero-badge` 与左侧 `hero-panel`、移除 `feature-list` 及未用图标/样式 | 1 | +6 / -56 |
| `web/src/views/MyGroup.vue` | 调整引导文案 | 1 | +1 / -1 |
| `web/src/views/admin/GroupManage.vue` | 调整副标题、按钮、弹窗标题与调人提示文案 | 1 | +4 / -4 |
| `web/src/views/SubmissionList.vue` | 调整文案 + 列宽（`150px + 192px`）与按钮对齐/长文件名截断 | 1、2 | +32 / -12 |
| `web/src/views/admin/SubmissionProgress.vue` | 调整客观分副文案 | 1 | +1 / -1 |
| `web/src/components/JudgeResultModal.vue` | 调整 `sourceNote` 三字段边界、来源提示与切换按钮文案 + `.score-head` 允许折行 | 1、5 | +15 / -10 |
| `web/src/utils/judgePolling.ts` | 调整 `scoreView` 批阅分说明文案 | 1 | +1 / -1 |
| `web/src/utils/review.ts` | 调整 `reviewScoreView` 中的 `run_seq` 展示文案 | 1 | +3 / -3 |
| `web/scripts/verify-m3-ui.mjs` | 同步第 219、368 行断言及第 204、385 行测试描述 | 1 | +4 / -4 |
| `web/src/views/admin/ExperimentManage.vue` | 调整副标题 + 操作列新增「批阅与成绩」按钮与对齐样式（保持 `width="400"`） | 1、4 | +22 / -4 |
| `web/src/views/admin/SubmissionReview.vue` | 调整文案与 `scoreView` 空值判断 + 改为左右布局、长报错限高与成员系数网格 | 1、5 | +110 / -58 |
| `web/src/layouts/MainLayout.vue` | 微调 `.main-inner.full-width` 内边距以释放更多阅卷高度 | 5 | +1 / -0 |
| `web/src/components/PdfViewer.vue` | 仅为 `fill` 模式 `.scroll-stack` 设置 `align-items: safe center` | 5 | +3 / -0 |
| `web/src/styles/theme.css` | 为 `.el-dialog` 补充 `max-width: calc(100vw - 24px)` 防止窄屏溢出 | 5 | +1 / -0 |
| `docs/student-guide.md` | 同步去除“批阅固化 / 固化分值 / 已固化的批阅成绩”等术语 | 1 | +3 / -3 |
| `docs/implementation/phase-4-5.md` | 同步 `ExperimentManage.vue` 入口与 `SubmissionReview.vue` 布局/文案描述 | 1、4、5 | +10 / -10 |
| `docs/requirements.md` | 在 `FR-07.2` 补充一句 M3 验收后布局调整说明 | 5 | +1 / -1 |
| `docs/system-design.md` | 在 `2.4` 补充一句 M3 验收后布局调整说明 | 5 | +1 / -1 |
| `docs/optimization/m3-feedback.md` | 实施完成后更新第 3 行状态（第 1、2、4、5 项已完成，保留第 3 项待实施） | 1、2、4、5 | +1 / -1 |
| **合计** | **14 个代码/测试文件 + 5 个同步文档** | — | **约 +220 / -170** |

---

## 三、逐项详细改动设计

### 3.1 第 1 项：精简页面文案

#### A. 评测序号与三字段边界规则
因后端 [judge_worker.go:218-225](../../internal/service/judge_worker.go#L218-L225) 的 `ResetOrphans` 自动恢复卡死任务也会递增 `run_seq`，该序号未必严格等于用户主动点击测试的次数，统一使用 **「第 N 轮评测」**（不出现「第 0 轮」或混淆 `null` 与 `0`）：

| 字段 | 取值 | 展示规则 |
| --- | --- | --- |
| `run_seq` | `0` | 隐藏轮次（由状态标签「未测试」表达） |
| `run_seq` | `> 0` | `第 N 轮评测`（或简写 `第 N 轮`） |
| `valid_run_seq` | `null` | `暂无有效结果`（不显示序号） |
| `valid_run_seq` | `> 0` | 仅在与当前 `run_seq` 不一致或重测/异常提示中标明 `第 N 轮` |
| `graded_run_seq` | `null` / `undefined` | 隐藏批阅来源序号 |
| `graded_run_seq` | `0` | `纯人工批阅` |
| `graded_run_seq` | `> 0` | `来自第 N 轮评测` |

#### B. 术语替换对照表
明确区分 **“当前有效客观分”** 与 **“批阅时的客观分”**（避免在重测异常保留旧分时误将历史分标成“最近一次评测得分”），且不与 **“最终成绩”** 混用：

| 文件与行号 | 原文案 | 新文案 / 逻辑 |
| --- | --- | --- |
| `web/src/views/admin/ExperimentManage.vue:292` | `发布与维护各阶段实验文档，独立上传或替换受控 PDF 与附件压缩包` | `发布和编辑实验，上传或替换 PDF 指导书和附件。` |
| `web/src/views/MyGroup.vue:141` | `你可以直接前往「小组管理」查看全班分组、强制建组、跨组调人、锁定小组或批量导入 Kafka 水印。` | `你可以前往「小组管理」查看全班分组，创建小组、调整成员、锁定或解锁小组，导入 Kafka 水印。` |
| `web/src/views/admin/GroupManage.vue:158` | `查看全班实验小组与成员明细，支持强制建组、跨组调人、锁定状态控制与 Kafka 水印导入` | `查看全班分组，创建小组、调整成员、锁定或解锁小组，导入 Kafka 水印。` |
| `web/src/views/admin/GroupManage.vue:171` | `强制建组`（主按钮） | `创建小组` |
| `web/src/views/admin/GroupManage.vue:277` | `title="强制建组"`（弹窗标题） | `title="创建小组"` |
| `web/src/views/admin/GroupManage.vue:300` | `助教/管理员调人可越过小组锁定状态，但目标小组仍受最大人数限制。` | `助教和管理员可调整已锁定小组的成员，目标小组仍受人数上限限制。` |
| `web/src/views/SubmissionList.vue:179` | `本组提交历史与正式计分版本；客观分在评测完成后更新，批阅固化分由助教批阅后确定` | `查看本组历次提交和计分版本。重新评测会更新测试结果，不会改变本次提交已批阅的成绩。` |
| `web/src/views/SubmissionList.vue:234` | `run_seq {{ row.run_seq }}` | 仅在 `v-if="row.run_seq > 0"` 时渲染：`第 {{ row.run_seq }} 轮评测` |
| `web/src/views/SubmissionList.vue:252` | `固化客观分 {{ row.graded_auto_score ?? '-' }} · 主观分 {{ row.manual_score ?? '-' }}` | `批阅时客观分 {{ row.graded_auto_score ?? '-' }} · 主观分 {{ row.manual_score ?? '-' }}` |
| `web/src/views/admin/SubmissionProgress.vue:169` | `固化 {{ row.final_submission.graded_auto_score }}` | `批阅时 {{ row.final_submission.graded_auto_score }}` |
| `web/src/views/admin/SubmissionReview.vue:222` | `评分已保存并固化为正式版` | `评分已保存，当前版本已设为正式版` |
| `web/src/views/admin/SubmissionReview.vue:354` | `客观分`（卡片标题） | `当前有效客观分` |
| `web/src/views/admin/SubmissionReview.vue:357-359` | `当前 run_seq {{ current?.run_seq }} · 有效版本 {{ current?.valid_run_seq ?? '无' }}` | **直接删除**（由第 356 行 `scoreView?.objectiveNote` 统一说明来源，避免重复展示及出现「第 0 轮」） |
| `web/src/views/admin/SubmissionReview.vue:361` | `v-if="scoreView?.graded !== null"` | `v-if="scoreView && scoreView.graded !== null"`（避免 `scoreView === null` 时渲染空卡片） |
| `web/src/views/admin/SubmissionReview.vue:362` | `批阅固化客观分` | `批阅时的客观分` |
| `web/src/views/admin/SubmissionReview.vue:364` | `固化版本 run_seq {{ current?.graded_run_seq }}` | 仅在 `current?.graded_run_seq !== null && current?.graded_run_seq !== undefined` 时渲染：`0` 显示 `纯人工批阅`，`> 0` 显示 `来自第 {{ current.graded_run_seq }} 轮评测` |
| `web/src/components/JudgeResultModal.vue:60-69` | `sourceNote`（含 `批阅固化明细` 与 `run_seq`） | 见下方 `sourceNote` 完整实现 |
| `web/src/components/JudgeResultModal.vue:79` | `` `本次重测仍在进行，当前展示的是 run_seq ${current.valid_run_seq} 的有效成绩` `` | `` `本次重测仍在进行，当前展示的是第 ${current.valid_run_seq} 轮评测的有效得分` `` |
| `web/src/components/JudgeResultModal.vue:82` | `` `最新重测系统异常，已保留 run_seq ${current.valid_run_seq} 的有效成绩 ${current.auto_score} 分` `` | `` `最新重测系统异常，已保留第 ${current.valid_run_seq} 轮评测的有效得分 ${current.auto_score} 分` `` |
| `web/src/components/JudgeResultModal.vue:154` | `批阅固化明细` | `批阅时的明细` |
| `web/src/utils/judgePolling.ts:107` | `` `最新评测（批阅固化 ${record.graded_auto_score}）` `` | `` `最近一次评测（批阅时 ${record.graded_auto_score}）` `` |
| `web/src/utils/review.ts:59` | `` `评测进行中，展示 run_seq ${record.valid_run_seq} 的历史有效成绩` `` | `` `评测进行中，展示第 ${record.valid_run_seq} 轮评测的有效得分` `` |
| `web/src/utils/review.ts:81` | `` `最新重测系统异常，按 run_seq ${record.valid_run_seq} 的历史有效成绩批阅` `` | `` `最新重测系统异常，按第 ${record.valid_run_seq} 轮评测的有效得分批阅` `` |
| `web/src/utils/review.ts:90` | `` `最新有效评测（run_seq ${record.valid_run_seq}）` `` | `` `最近一次有效评测（第 ${record.valid_run_seq} 轮）` `` |

**`web/src/components/JudgeResultModal.vue:60-69`（`sourceNote` 完整实现）**：
模板第 163–165 行已在 `!showingGraded` 时拼接 `· {{ statusLabel[result.test_status] }}`，因此 `run_seq <= 0` 时返回 `'评测明细'`，渲染为 `评测明细 · 未测试`（避免重复状态文案）：
```ts
const sourceNote = computed(() => {
  if (showingGraded.value) {
    if (props.gradedRunSeq === null || props.gradedRunSeq === undefined) return '批阅时的评测明细'
    if (props.gradedRunSeq === 0) return '批阅时的评测明细（纯人工批阅）'
    return `批阅时的评测明细（第 ${props.gradedRunSeq} 轮评测）`
  }
  const current = result.value
  if (!current) return ''
  if (current.run_seq <= 0) return '评测明细'
  const validPart =
    current.valid_run_seq === null
      ? '，暂无有效结果'
      : current.valid_run_seq !== current.run_seq
        ? `，有效结果来自第 ${current.valid_run_seq} 轮`
        : ''
  return `评测明细（第 ${current.run_seq} 轮${validPart}）`
})
```

#### C. 同步校验脚本与学生文档
- **`web/scripts/verify-m3-ui.mjs`**：
  - 第 204 行：日志标题中 `批阅固化分` 改为 `批阅时客观分`；
  - 第 219 行：将 `check('批阅固化分与最新评测分分开标注', scoreView(reviewed).note.includes('批阅固化 28'))` 改为 `check('批阅时客观分与最近一次评测分分开标注', scoreView(reviewed).note.includes('批阅时 28'))`；
  - 第 368 行：将 `review_retesting.objectiveNote.includes('历史有效成绩')` 改为精确断言 `review_retesting.objectiveNote === '评测进行中，展示第 1 轮评测的有效得分'`；
  - 第 385 行：测试描述 `固化分与实时分分开返回` 改为 `批阅时客观分与实时分分开返回`；
  - 第 221 行（`note === '最新评测'`）与第 364 行（`objectiveNote === '有效评测 0 分'`）**保持不变**。
- **`docs/student-guide.md:107, 120, 121`**：
  - 将「批阅固化的客观分 / 固化结果 / 固化分值 / 已固化的批阅成绩 / 批阅固化记录」同步替换为「批阅时的客观分 / 已批阅结果 / 批阅时的分值 / 已批阅的成绩 / 已批阅记录」。

#### D. 登录页左侧精简（`web/src/views/Login.vue`）
- **已确定方案（保留精简品牌区）**：
  - 第 69 行：将 `hero-badge` 从 `南京大学 · 软件学院课程实验平台` 精简为 `南京大学 · 软件学院`（避免与下方 `hero-title` 重复「实验平台」）；
  - 保留 `hero-title`（`数据集成实验平台`）与 `hero-footer`（`NJU-DI Lab · Data Integration Course`）；
  - 第 71–73 行：将 `hero-desc` 精简为单句 `面向《数据集成》课程的实验教学与评测平台。`；
  - 删除第 75–97 行的整个 `<ul class="feature-list">...</ul>`；
  - 删除第 5 行未再使用的图标导入 `import { Collection, DataAnalysis, Document } from '@element-plus/icons-vue'`；
  - 删除第 262–299 行对应的 `.feature-list`、`.feature-list li`、`.feature-icon`、`.feature-title`、`.feature-sub` CSS 规则；
  - 将 `.auth-page`（第 206 行）列宽比例微调为 `minmax(340px, 0.9fr) 1.1fr`，视觉重心略向右侧登录卡片倾斜。

---

### 3.2 第 2 项：对齐学生提交记录中的按钮（`web/src/views/SubmissionList.vue`）

#### 根因与宽度核算
- [SubmissionList.vue:382-386](../../web/src/views/SubmissionList.vue#L382-L386) 的 `.file-cell` 使用 `display: flex; flex-wrap: wrap; gap: 6px;`，但未覆盖 Element Plus 默认的 `.el-button + .el-button { margin-left: 12px }`，导致按钮换行后第二行首按钮右偏 12px。
- `<el-table>` 单元格默认 `vertical-align: middle`，当「文件」列出现长文件名换行或 `last_error` 行而「自动评测」列仅有一行按钮时，两列按钮垂直基准不一致。
- `MainLayout.vue` 普通页面最大宽度 `1240px`，扣除页面与卡片内边距及边框后表格最大可用宽 **`1178px`**。原「自动评测」列 `170px` 不足，若改为 `188px` 仍无法容纳「重新测试（带播放图标）88 + 评测明细 72 + 间距 6 + 单元格左右内边距 24 = **190px**」，且会让整表最小总宽升至 `1188px` 超出 `1178px`。
- **调整方案**：将「评测状态」列（第 231 行）由 `170` 收窄至 **`150`**，「自动评测」列（第 273 行）由 `170` 放宽至 **`192`**；整表最小总宽 `240 + 150 + 200 + 190 + 200 + 192 = 1172px ≤ 1178px`，两按钮稳定同排且不新增横向滚动。

#### 具体改动
1. 第 231 行 `<el-table-column label="评测状态" width="150">`，第 273 行 `<el-table-column label="自动评测" width="192">`。
2. 两个文件下载按钮（第 263、267 行）的文本 `<span>` 增加类 `file-btn-name` 与 `:title="row.report_filename || '报告'"` / `:title="row.code_filename || '源码'"`。
3. 统一在 `<style scoped>` 中对本表单元格设置顶边对齐（无需新增 `class-name`），允许 Element Plus 按钮内部 `span` 收缩以防图标与文件名合计溢出，并通过 `.file-cell + .sub-meta` 给「文件」列的 `last_error`（第 270 行）和「自动评测」列的 `排队中 / 评测中`（第 289–291 行）留出上边距（注：第 235 行「自动刷新中…」位于「评测状态」列，无需移动）：
   ```css
   .table-wrap :deep(.el-table td.el-table__cell) {
     vertical-align: top;
   }

   .file-cell {
     display: flex;
     flex-wrap: wrap;
     align-items: center;
     gap: 6px;
   }

   .file-cell :deep(.el-button) {
     margin-left: 0;
     max-width: 100%;
   }

   .file-cell :deep(.el-button > span) {
     min-width: 0;
   }

   .file-btn-name {
     display: inline-block;
     max-width: 140px;
     overflow: hidden;
     text-overflow: ellipsis;
     white-space: nowrap;
     vertical-align: bottom;
   }

   .file-cell + .sub-meta {
     margin-top: 4px;
   }
   ```

---

### 3.3 第 4 项：在实验管理列表增加批阅入口（`web/src/views/admin/ExperimentManage.vue`）

#### 宽度核算
- 现有列宽总和 `220 + 160 + 200 + 180 + 150 + 90 + 400 = 1400px`，已超出普通页面 `.main-inner` 可用 `1178px`。
- 清除默认按钮 `margin-left: 12px` 后，6 个小按钮在 `gap: 6px` 下约需 `84 + 48 + 72 + 46 + 48 + 46 + 5 × 6 = 374px`，恰好落入 `width="400"` 单元格实际可用 `376px` 内。因此 **保留 `width="400"`**（不再扩至 `470`），避免额外增加 70px 表格横向滚动；若真实机房字体略宽，由 `.row-actions` 自动折行兜底。

#### 具体改动
1. 在 `<script setup>` 顶部引入路由：
   ```ts
   import { useRouter } from 'vue-router'
   const router = useRouter()
   ```
2. 修改操作列（第 364–372 行），保留 `width="400"`，内部 6 个按钮用 `<div class="row-actions">` 包裹；「批阅与成绩」置于首位，文案与跳转路径与 `ExperimentList.vue:150`、`ExperimentDetail.vue:131` 完全一致：
   ```html
   <el-table-column label="操作" width="400" align="right">
     <template #default="{ row }">
       <div class="row-actions">
         <el-button size="small" type="primary" plain @click="router.push(`/admin/experiments/${row.id}/submissions`)">
           批阅与成绩
         </el-button>
         <el-button size="small" plain @click="openEdit(row)">编辑</el-button>
         <el-button size="small" plain @click="openRule(row)">绑定规则</el-button>
         <el-button size="small" plain @click="openUpload(row, 'pdf')">PDF</el-button>
         <el-button size="small" plain @click="openUpload(row, 'attachment')">附件</el-button>
         <el-button size="small" type="danger" text @click="remove(row)">删除</el-button>
       </div>
     </template>
   </el-table-column>
   ```
3. 在 `<style scoped>` 补充：
   ```css
   .row-actions {
     display: flex;
     flex-wrap: wrap;
     justify-content: flex-end;
     align-items: center;
     gap: 6px;
   }

   .row-actions :deep(.el-button + .el-button) {
     margin-left: 0;
   }
   ```
4. 权限保持不变：`/admin/experiments` 仅 `ADMIN` 可见，目标路由 `/admin/experiments/:id/submissions` 仍为 `TA`/`ADMIN`。

---

### 3.4 第 5 项：批阅页改为左右布局（`SubmissionReview.vue`、`MainLayout.vue`、`PdfViewer.vue`）

#### 布局结构（桌面端 `> 1024px`）
```txt
┌──────────────────────────────────────────────────────────────────────┐
│ .review-toolbar（返回进度 | 第 X 组 · 名称 | 正式版/已批阅 | 评测明细 源码包）│
├──────────────────────────────────────────────────────────────────────┤
│ .review-alert（仅异常/不可批阅提示时按需出现；长 last_error 限高内滚）        │
├──────────────────────────────────────────┬───────────────────────────┤
│ .review-body（flex: 1; min-width: 0）     │ .review-side（360px 宽）   │
│                                          │  · 版本选择下拉（100%宽）   │
│   <PdfViewer :pdf-url="pdfUrl" fill />   │  · 设为正式版 / 重新测试    │
│   （顶部翻页/缩放栏固定，                  │  · 分数汇总（2 列卡片）     │
│     PDF 内容区独立垂直/水平滚动）          │  · 主观分 / 加分（2列网格） │
│                                          │  · 评语（4 行 textarea）    │
│                                          │  · 展开/收起个人系数        │
│                                          │  · 保存评分（100% 宽按钮）  │
│                                          │  （面板自身独立垂直滚动）   │
└──────────────────────────────────────────┴───────────────────────────┘
```

#### 具体改动
1. **`web/src/layouts/MainLayout.vue:403-409`**：
   - 在 `.main-inner.full-width` 中追加 `padding: 14px 20px 16px;`（原继承 `.main-inner` 的 `26px 24px 48px`），为批阅页释放 44px 纵向内边距。
2. **`web/src/components/PdfViewer.vue`（`<style scoped>` 第 509 行后）**：
   - 现有 `.scroll-stack { align-items: center; }` 在连续滚动模式下，当 PDF 宽度大于容器宽度时会把左侧内容溢出到 `scrollLeft = 0` 左侧导致无法滚动查看；改为仅对 `fill` 模式追加 `safe center`：
     ```css
     .pdf-viewer.fill .scroll-stack {
       align-items: safe center;
     }
     ```
3. **`web/src/views/admin/SubmissionReview.vue` 模板调整（第 269–445 行）**：
   - `.review-toolbar` 保留精简上下文与辅助操作：
     - 左侧：`返回进度`、`第 X 组 · 名称`、`正式版` / `已批阅` 标签；
     - 右侧：`评测明细`、`源码包` 按钮。
   - 第 331–337 行 `current?.last_error` 告警补充类名 `review-error-alert`（后端报错最长可达 2000 字节，避免把 PDF 压扁；普通告警保持原样，不新增折叠状态）。
   - 新增容器 `<div class="review-main">`，包裹 `.review-body` 与 `<aside class="review-side surface-card">`（取代原 `.review-scorebar`）：
     - **左侧 `.review-body`**：保持 `<PdfViewer v-if="current" :pdf-url="pdfUrl" fill />` 与 `<el-empty v-else ... />` 不变。
     - **右侧 `.review-side`** 按自上而下顺序放置（**原样保留既有 `switchVersion`、轮询、草稿保留、`40910` 刷新与 `40911` 冲突裁定逻辑**）：
       1. `.side-section.version-section`：区块标题「提交版本」+ `<el-select>`（`style="width: 100%"`）+ `.side-btn-row`（「设为正式版」、「开始测试 / 重新测试」保留 `v-if="!progress?.pure_manual"`）；
       2. `.score-grid`：2 列网格展示「当前有效客观分」「批阅时的客观分」（`v-if="scoreView && scoreView.graded !== null"`）「小组总评」（跨 2 列 `class="score-block wide"` 突出显示，带封顶提示）；每个 `.score-block` 改为 `flex-direction: column; align-items: flex-start; gap: 2px;`；
       3. `.score-fields`：2 列等宽网格，每列为 `<div class="field-item">`（标签在上、`<el-input-number style="width: 100%" />` 在下），分别放置「主观分（满分 X）」与「加分」；
       4. 评语 `<el-input type="textarea" :rows="4" ... />`；
       5. 「展开/收起个人系数」按钮与 `.adjustments` 列表：每名成员改为两行紧凑卡片——第一行 `.adjust-head`（姓名 + 学号），第二行复用 `.score-fields` 放置「权重」「加减分」两个 `.field-item`（`el-input-number` 均设 `style="width: 100%"`，避免 320px 侧栏下默认 120px 宽度导致标签挤折）；
       6. `.side-footer`：「保存评分」主按钮（`type="primary" style="width: 100%"`）+ 缺项提示文案。
4. **`web/src/views/admin/SubmissionReview.vue` 样式调整（第 464–588 行）**：
   - 替换原 `.review-body`（**移除原有 `width: 100%`**）与 `.review-scorebar`，关键规则如下：
     ```css
     .review-error-alert {
       max-height: 96px;
       overflow-y: auto;
       align-items: flex-start;
     }

     .review-error-alert :deep(.el-alert__content),
     .review-error-alert :deep(.el-alert__title) {
       overflow-wrap: anywhere;
       word-break: break-word;
     }

     .review-main {
       flex: 1;
       min-height: 0;
       display: flex;
       gap: 12px;
     }

     .review-body {
       flex: 1;
       min-width: 0;
       min-height: 0;
       display: flex;
       flex-direction: column;
     }

     .review-side {
       width: 360px;
       flex-shrink: 0;
       min-height: 0;
       overflow-y: auto;
       padding: 14px;
       display: flex;
       flex-direction: column;
       gap: 12px;
     }

     .side-section {
       display: flex;
       flex-direction: column;
       gap: 8px;
     }

     .side-btn-row {
       display: flex;
       gap: 8px;
     }

     .side-btn-row :deep(.el-button) {
       flex: 1;
       margin-left: 0;
     }

     .score-grid {
       display: grid;
       grid-template-columns: repeat(2, minmax(0, 1fr));
       gap: 8px;
     }

     .score-block {
       display: flex;
       flex-direction: column;
       align-items: flex-start;
       gap: 2px;
     }

     .score-block.wide {
       grid-column: 1 / -1;
     }

     .score-fields {
       display: grid;
       grid-template-columns: repeat(2, minmax(0, 1fr));
       gap: 10px;
     }

     .field-item {
       display: flex;
       flex-direction: column;
       gap: 4px;
       min-width: 0;
     }

     .adjust-row {
       display: flex;
       flex-direction: column;
       gap: 6px;
       padding-top: 6px;
       border-top: 1px solid var(--line-subtle);
     }

     .adjust-head {
       display: flex;
       align-items: baseline;
       justify-content: space-between;
       gap: 8px;
     }

     @media (max-width: 1279px) {
       .review-side {
         width: 320px;
       }
     }

     @media (max-width: 1024px) {
       .review-main {
         flex-direction: column;
       }
       .review-side {
         width: 100%;
         max-height: 45%;
       }
     }
     ```
   - 典型可视区参考（含顶部栏 54px 边框，并扣除 `PdfViewer` 工具栏；以阶段 2 浏览器验收矩阵实测为准）：
     - `1920×1080`：PDF 容器约 `1508×922px`（实际滚动区约 `870px`）；
     - `1366×768`：PDF 容器约 `954×610px`（实际滚动区约 `558px`）；
     - `1280×720`：PDF 容器约 `868×562px`（实际滚动区约 `510px`）；
     - `≤ 1024px`：自动回退为上下堆叠布局（`review-side` 限高 `45%` 且独立滚动）。
5. **全站弹窗窄屏防溢出（不做完整移动端适配）**：
   - **`web/src/styles/theme.css:198-201`**：在 `.el-dialog` 中追加 `max-width: calc(100vw - 24px);`（该文件在 `main.ts:5` 晚于 Element Plus 默认样式引入，全站 13 个固定宽 `500px`～`900px` 弹窗统一受限，桌面端宽于弹窗时无影响）；
   - **`web/src/components/JudgeResultModal.vue:239-245`**：在 `.score-head` 中追加 `flex-wrap: wrap;`，避免极窄视口下分数与通过/未通过标签挤在一起。
6. **配套文档同步**：
   - **`docs/implementation/phase-4-5.md`**：同步第 `91` 行（`「批阅进度」` → `「批阅与成绩」`）、第 `94` 行、第 `418–420` 行（入口与全宽说明）、第 `423–427` 行（文案与左右布局、版本/测试按钮位置）、第 `455–456` 行（子步 M3-3 验收描述）；
   - **`docs/requirements.md:124`**：在 `FR-07.2` 末尾补充简短备注（M3 验收后已调整为桌面端左 PDF / 右侧常驻批阅栏，窄屏回退上下堆叠）；
   - **`docs/system-design.md:159`**：在 `2.4` 补充相同简短备注；
   - **`docs/optimization/m3-feedback.md:3`**：两阶段均完成后更新状态为“第 1、2、4、5 项已实施，仅第 3 项待讨论”。

---

## 四、分阶段实施规划与验收标准

分 **2 个独立提交** 完成，每步验证通过即提交：

### 阶段 1：文案精简、提交记录对齐与实验管理批阅入口（第 1、2、4 项）
- **改动点**：`Login.vue`、`MyGroup.vue`、`GroupManage.vue`、`SubmissionList.vue`、`SubmissionProgress.vue`、`JudgeResultModal.vue`、`judgePolling.ts`、`review.ts`、`verify-m3-ui.mjs`、`ExperimentManage.vue`、`SubmissionReview.vue`（仅文案与 `scoreView` 空值判断）、`docs/student-guide.md`。
- **实现需求**：消除内部术语、补齐三字段序号边界与客观分来源语义、精简登录页、修复「我的提交」按钮对齐且不增宽表格、补齐「实验管理」批阅入口。
- **验收条件**：
  1. `grep -rnE '受控|强制建组|跨组调人|调人|固化|run_seq' web/src docs/student-guide.md` 作为人工核查清单：确认所有命中项仅剩代码注释、API 字段/标识符与非展示文本，无面向用户的残留术语；
  2. **六种评测状态核查**（未测试、纯人工、有效 0 分、重测中、重测系统异常、批阅后重测）：均不出现「第 0 轮评测」，历史有效分与批阅时客观分来源清晰，未批阅与纯人工批阅不混淆；
  3. 登录页 `1366×768` 与 `1920×1080` 下无 `feature-list`，品牌信息简洁、无 TypeScript 未使用导入警告；
  4. 「我的提交」在 `1280`、`1366`、`1920px` 下「自动评测」两按钮稳定同排、整表不新增横向滚动；在未测试、已测试、可重测、含 `last_error`、下载中 loading 图标、超长文件名状态下，「文件」与「自动评测」两列**顶边对齐、换行后首按钮无 12px 缩进、长文件名省略且悬停显示全名、按钮不横向溢出**；
  5. 「实验管理」整表总宽保持 `1400px` 不变，「批阅与成绩」位于操作列首位，横向滚动表格可完整访问全部 6 个操作；`ADMIN` 可点击跳转 `/admin/experiments/:id/submissions`，`TA` 原有实验大厅/详情入口正常，`STUDENT` 仍无法访问批阅页；
  6. 在 **Node 24** 环境下 `npm --prefix web run verify:m3-ui && npm --prefix web run build` 通过（全部 112 项校验含第 219、368 行断言通过）。
- **建议提交信息**：`style(web): 精简页面文案、对齐提交按钮并补充实验管理批阅入口`

### 阶段 2：批阅页左右布局改造与文档同步（第 5 项）
- **改动点**：`SubmissionReview.vue`、`MainLayout.vue`、`PdfViewer.vue`、`web/src/styles/theme.css`、`JudgeResultModal.vue`（`.score-head` 折行）、`docs/implementation/phase-4-5.md`、`docs/requirements.md`、`docs/system-design.md`、`docs/optimization/m3-feedback.md`。
- **实现需求**：桌面端改为左 PDF / 右侧常驻批阅栏双栏独立滚动，修复连续模式左侧裁切，限高长报错告警，优化成员系数输入框布局，窄屏回退上下堆叠，并同步配套文档。
- **验收条件**：
  1. 在 **Node 24** 环境下 `npm --prefix web run verify:m3-ui && npm --prefix web run build` 通过；
  2. **最小浏览器验收矩阵**：
     | 测试视口 | 重点检查项 |
     | --- | --- |
     | `1920×1080` | 大屏阅读、适应宽度、右侧评分面板无外层滚动条 |
     | `1366×768` | 常见笔记本、展开 4 名成员系数、单页/连续模式均可见完整页尾 |
     | `1280×720` | 两条告警同时出现、超长 `last_error`（限高内滚不压扁 PDF）、保存按钮可达 |
     | `1279×720` | `320px` 侧栏下主观分/加分及成员系数输入框无标签挤折 |
     | `1025×720` | PDF 工具栏折行无遮挡、连续滚动默认缩放与放大 |
     | `1024×720`、`768×720` | 自动回退上下堆叠，上下两区域独立滚动、无横向溢出 |
  3. **核心功能回归**：
     - 单页与连续模式放大后，或窗口从 `1280` 缩窄至 `1025` 后，PDF **左右边缘均可通过内部滚动查看**，点击「适应宽度」按当前左侧栏宽度正确缩放；
     - 展开/收起个人系数前后，左侧 PDF 容器的 `clientHeight` 与 `scrollTop` 保持不变；
     - 右侧内容超出时可独立滚动至「保存评分」按钮，内容未超出时不出现多余滚动条；
     - 切换版本与 `F5` 刷新后，PDF、评分表单、保存目标属于同一提交；
     - 重测轮询与 `40910` 刷新保留评分草稿，不自动重新提交；
     - 保存评分与切换正式版两条路径的 `40911` 冲突裁定弹窗均正常工作；
     - 抽查 `600px` 宽视口打开「评测明细」与「裁定成绩归属」弹窗：弹窗不横向溢出视口、头部不挤压、内部表格可横向滚动；
  4. 配套文档已按 3.4 第 6 条同步，`docs/m3-acceptance.md` 未被修改。
- **建议提交信息**：`feat(web): 将批阅页改为桌面端左右分栏独立滚动布局`

---

## 五、部署与回归命令

```bash
# 1. 前端逻辑校验与生产构建（需 Node 24，因 verify-m3-ui.mjs 直接导入 TypeScript 文件）
npm --prefix web run verify:m3-ui
npm --prefix web run build

# 2. 若需同步到测试机验证（192.168.254.106；已有 backend 运行且仅更新前端时，在仓库根目录执行）
# (cd deploy && docker compose -p deploy up -d --no-deps --build nginx)
```
