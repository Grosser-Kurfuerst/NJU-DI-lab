# M3 增量更新提交材料实现方案（第 3 项）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.1（已按 Codex 评审 `01a28409` 第 2 轮修订） |
| **对应反馈** | [M3 使用反馈与优化清单](m3-feedback.md#3-允许单独更新报告源码或-csv已确认规则待实施) 第 3 项（方案 B：单表增量更新） |
| **基线提交** | `8e7a82c`（Go 1.23 / PostgreSQL 16 / Vue 3 + TS + Element Plus） |
| **变更范围** | 1 个新增迁移（`0005`）、`filestore` 安全克隆与读取、提交/评测/批阅/导出后端服务、前端提交/历史/批阅视图及测试与文档同步 |

---

## 一、目标、已确认业务规则与工程约束

### 1.1 目标
允许学生在已有提交的基础上**单独替换报告（PDF）、源码包、水印、ClickHouse 凭据或单个离线 CSV 槽位**（也可切换评测模式），确认后生成一个**完整、独立的新提交版本**，同时：
- 仅替换非评测材料（报告和/或源码）且满足规则与水印一致性时，**免重测并沿用基准版本的有效客观分及逐项明细**；
- 助教端能区分“批阅之后提交了新报告/新源码”与“仅更新了评测材料（如 CSV）”，避免只传 CSV 时打扰助教批阅；
- 顺带统一“自动评测实验切换为纯人工”后的选版、批阅与导出客观分口径（保留已批阅正式成绩，未批阅与新批阅统一按 `0` 客观分处理）。

### 1.2 已确认业务规则（不可擅自更改）
1. **单表独立版本**：沿用 `submissions` 单表，新增可选 `base_submission_id`。服务端在新建的独立提交目录 `submissions/{exp}/{group}/{sub}/` 下通过**硬链接（不支持/跨设备时回退同目录原子复制）**复用未改动文件，旧版文件、评测记录与批阅成绩保持完全不变。
2. **免重测范围**：仅替换报告（PDF）和/或源码包（未改动 `used_eval_mode`、水印、ClickHouse 凭据及任何 CSV 槽位），且满足本文 3.4 节的全部继承条件时，跳过自动评测并沿用有效客观分；只要改动任一评测材料，即作为 `NOT_TESTED` 按常规流程由学生手动触发评测。
   - *在线模式快照语义*：在线继承复用的是**提交当时复制的历史有效成绩快照**（不重新检查容器内 ClickHouse 实时表数据是否变化，根提交后续重测也不会反向修改已继承版本）。
3. **入口与空提交拦截**：
   - `SubmitDialog.vue` 在本组已有历史提交时，默认选中「基于历史版本更新」（默认基准为**本组最近一次提交**，可切换为「全新提交」或改选其他历史版本）；
   - `SubmissionList.vue` 每行增加「基于此版更新」快捷按钮；
   - 未替换任何文件/凭据/评测模式时，后端返回 `400` 拦截。
4. **基准版本在途或无有效终态**：
   - 若基准版本处于 `QUEUED` 或 `TESTING`，**直接禁止基于该版本进行增量更新**（无论修改什么材料，统一返回 `409`，复用 `CodeJudgeBusy = 40909`，提示等待评测完成后再更新）；
   - 若基准版本未在途且无有效终态（`NOT_TESTED` 或 `SYSTEM_ERROR`），新版本以 `NOT_TESTED` 起步，复用选版规则，由学生手动点击「开始测试」。
5. **当前正式版已批阅与助教提示**：保护对象始终是**当前已批阅或手动指定的正式版**（`is_final = TRUE AND (final_manual_selected = TRUE OR reviewed_at IS NOT NULL)`）；增量更新绝不自动覆盖已批阅成绩，已批阅的历史基准也不会自动夺回另一条当前正式版；助教端按批阅时间展示轻量提示（「有新报告」/「有新源码」/「仅更新评测材料」），由助教按需查看并决定是否重评。
6. **按最新规则校验**：每次增量更新仍须按当前实验与规则单元最新定义校验；规则变化（如切换评测模式、新增必传水印或 CSV 槽位、新增必选列、收紧行数上限）导致沿用材料不满足要求时，明确提示需要补交的材料。

### 1.3 与其他优化方案的关系
- **与第 1、2、4、5 项纯前端优化**：[M3 前端体验优化实现方案](m3-frontend-polish-plan.md) 已落地（`01d4040`、`b9b95f6`），本方案引用的前端旧行号仅作参考，实施时请以当前 `HEAD` 实际符号和上下文为准。
- **与第 6 项轻量主客观分离计分**：推荐**先实施** [M3 轻量主客观分离计分实现方案](m3-separate-scoring-plan.md)，再实施本方案。两者衔接规则：
  - 批阅后增量更新（如仅换 CSV 生成 `v2`）仍**不会替换**已批阅 `v1` 的 `is_final`、`graded_*` 与主观分/评语；只有当 `v2` 评测出**超过当前生效客观分**（`max(graded_auto_score, 截止前全组最高有效客观分)`）的分数时，才按新的最高有效客观分重算总评、`my_final_score` 与导出成绩（例如已有 `v3 = 80`，`v2` 从 `20` 提至 `60` 不会将 `80` 替换为 `60`）。
  - 继承分提交本身也是独立的有效候选：即使根提交后续重测降分，继承版本仍保留原高分；规则收紧后如需降分，需一并重测相关继承提交（受规则兼容性 `40005` 限制）。
  - **纯人工切换分工**：`review_service.go` 与 `grade_export_service.go` 的纯人工 `0` 分计分修复及进度 `effective_auto_score = 0` 已提前到第 6 项阶段 1；本方案阶段 2 仅保留 `submission_final.go` 的纯人工自动选版修复与增量回归测试，避免重复修改。
- `SubmissionList.vue` 的「基于此版更新」按钮放置在「文件」列 `.file-cell` 下方独立行 `.sub-actions`，**不新增表格列**（前端优化后总宽 `1172px ≤ 1178px`）；`SubmissionProgress.vue` 实施第 6 项后总宽为 `1100px`，本方案调整批阅状态列 `120 → 148` 后为 `1128px ≤ 1178px`。
- `judgePolling.ts` 与 `review.ts` 仅在 `score_inherited_from_id != null` 时追加来源说明，不改动无继承时的文案断言；本方案新增 UI 文案统一采用「第 N 轮评测」「当前有效客观分」「批阅时的客观分」，不新引入「固化」「`run_seq`」等内部术语。

### 1.4 工程约束
- **保持全局锁序**：`Submit` 事务保持 `experiments`（`FOR UPDATE`）→ `lab_groups`（`FOR UPDATE`）→ `submissions`（`base` 行 `FOR UPDATE`）。**已持有实验行锁时，读取 `test_units` 必须使用当前事务 `tx` 的普通 `First`，严禁追加 `FOR UPDATE` 或 `FOR SHARE`**（避免与 `TestUnit.Update` / `BindExperiment` / `Experiment.Update` 的 `test_units → experiments` 锁序相反）。事务内所有数据库访问必须使用 `tx`，防止连接池上限为 1 时死锁。
- **不新增冗余错误码**：复用既有 `CodeBadRequest (40001)`、`CodeForbidden (40301)`、`CodeDeadlineExceeded (40303)`、`CodeNotFound (40401)`、`CodeEnvNotReady (40402)`、`CodeOwnershipConflict (40903)`、`CodeJudgeBusy (40909)`、`CodeReviewStale (40910)`、`CodeFileTooLarge (41301)`。
- **零凭据泄漏**：`SubmissionDTO` 仅暴露布尔值 `has_ch_auth`，绝不返回 ClickHouse 密文或明文（含数据库名/用户名/密码）。
- **纯 TS 工具模块零运行时导入**：[web/tsconfig.json](../../web/tsconfig.json) 未开启 `allowImportingTsExtensions`，且 `verify-m3-ui.mjs` 在 Node 24 下直接导入 `.ts` 文件。新建 `web/src/utils/submissionUpdate.ts` **只允许 `import type`**，禁止 `@/` 运行时导入或无扩展名相对运行时导入。
- **保持现有 API 向后兼容**：`POST /api/experiments/:id/submit` 不传 `base_submission_id` 时行为与基线完全一致；DTO 与响应仅做向后兼容的字段增量添加。

---

## 二、改动文件总览与规模预估

### 2.1 后端与迁移（11 个核心文件 + 7 个测试文件）

| 文件路径 | 改动类型 | 阶段 | 预估行数 |
| --- | --- | --- | ---: |
| `migrations/0005_incremental_submissions.sql` | 新建：为 `submissions` 增加 3 列与 4 条 `CHECK` 约束 | 1 | +22 / -0 |
| `internal/pkg/filestore/filestore.go` | 新增 `validateSubmissionFile`、`OpenSubmissionFile`、`CloneSubmissionFile` 与同目录 `copyFileAtomic` | 1 | +75 / -0 |
| `internal/model/judge.go` | `Submission` 新增 3 字段；`BeforeSave` 初始化 `ChangedFields` | 1 | +8 / -0 |
| `internal/api/judge_handler.go` | 解析可选 `base_submission_id`（出现须为正整数）并记录 `CHAuthProvided` | 1 | +20 / -0 |
| `internal/service/submission_upload.go` | 支持 `base` 的预解析、复核、变更计算、继承判定（含无序水印比较）与文件发布/克隆（移除第 442 行 `len(up.OfflineCSV) > 0` 限制） | 1 | +200 / -48 |
| `internal/service/submission_service.go` | 接入增量预检、锁内校验、免重测继承与条件化 CH 端点校验 | 1 | +95 / -18 |
| `internal/service/submission_query.go` | `SubmissionDTO` 新增 `base_submission_id`、`changed_fields`、`has_ch_auth`、`score_inherited_from_id` | 1 | +14 / -0 |
| `internal/service/judge_run.go` | `JudgeResultDTO` 新增 `score_inherited_from_id` | 1 | +3 / -1 |
| `internal/service/judge_worker.go` | `WriteOutcome` 写回有效终态时清空 `score_inherited_from_id` | 1 | +2 / -1 |
| `internal/service/review_progress.go` | `GroupProgressDTO` 新增 `post_review_update` 与 `latest_report_submission_id`（按 `lastReviewedAt` 派生） | 2 | +45 / -2 |
| `internal/service/submission_final.go` | 纯人工实验跳过 `valid_run_seq` 排序，直接按 `created_at DESC, id DESC` 选版 | 2 | +6 / -2 |
| `migrations/migrations_test.go` | 新增 `0004 → 0005` 升级与约束测试 | 1 | +105 / -0 |
| `internal/pkg/filestore/filestore_test.go` | 新增克隆、复制回退与失败清理、unlink 独立、符号链接/跨目录/越界测试 | 1 | +110 / -0 |
| `internal/service/submission_service_test.go`、`internal/api/submission_flow_test.go` | 新增增量更新全场景、规则/水印变更与双确定性并发测试 | 1 | +340 / -0 |
| `internal/service/review_service_test.go`、`internal/api/review_flow_test.go`、`internal/service/grade_export_service_test.go` | 新增批阅后更新四组时间线、链式提交、切版与自动转纯人工回归测试 | 2 | +160 / -0 |

### 2.2 前端与配套文档（10 个核心文件 + 1 个脚本 + 3 个同步文档）

| 文件路径 | 改动类型 | 阶段 | 预估行数 |
| --- | --- | --- | ---: |
| `web/src/api/types.ts` | 扩展 `SubmissionRecord`、`JudgeResult`、`GroupProgress`，新增 `PostReviewUpdate` | 3 | +10 / -0 |
| `web/src/utils/submissionForm.ts` | 支持 `baseSubmissionId`、可选 `report`/`code`、`sendCHAuth` | 3 | +14 / -6 |
| `web/src/utils/submissionUpdate.ts` | 新建：零运行时导入纯函数（模式夹紧、凭据复用/发送判定、变更计算、缺项校验、文案与徽章） | 3 | +150 / -0 |
| `web/src/utils/judgePolling.ts`、`web/src/utils/review.ts` | 全有效分分支（含重测中与系统异常）统一展示 `score_inherited_from_id` 来源 | 3 | +24 / -10 |
| `web/src/components/SubmitDialog.vue` | `immediate: true` 监听、增量/全新切换、基准下拉与刷新、加载失败兜底、沿用/替换与清除、CH 凭据复选框与三类摘要 | 3 | +195 / -32 |
| `web/src/views/SubmissionList.vue` | 展示变更/沿用信息；「文件」列新增「基于此版更新」快捷按钮（加载期互斥）并挂载 `SubmitDialog` | 3 | +70 / -4 |
| `web/src/components/JudgeResultModal.vue` | 非批阅明细的来源栏展示「沿用自 #Y」 | 3 | +8 / -2 |
| `web/src/views/admin/SubmissionProgress.vue` | 批阅状态列 `120 → 148`，展示 `有新报告` / `有新源码` / `仅更新评测材料`（纯人工 `0` 分已由第 6 项 `effective_auto_score` 处理） | 3 | +18 / -2 |
| `web/src/views/admin/SubmissionReview.vue` | 已批阅正式版后出现新报告时显示提示条与一键跳转；版本下拉附简短变更标签 | 3 | +25 / -3 |
| `web/scripts/verify-m3-ui.mjs` | 新增增量表单、`submissionUpdate.ts` 纯函数、继承分全分支文案与 `postReviewBadgeView` 校验 | 3 | +115 / -2 |
| `docs/student-guide.md`、`docs/implementation/phase-4-5.md`、`docs/optimization/m3-feedback.md` | 同步增量更新使用说明、表结构/接口增量与完成状态 | 3 | +28 / -8 |

> **总规模预估**：新增约 **1,700–2,000 行**、删除约 **130–180 行**（其中核心业务约 `+1,009 / -134`、测试与校验约 `+830 / -2`、文档约 `+28 / -8`）。**不改动** `ExperimentDetail.vue`、`ChPingButton.vue`、`submissionUpload.ts`、`backup_restore.sh`。

---

## 三、后端详细设计

### 3.1 数据库迁移（`migrations/0005_incremental_submissions.sql`）
[migrations/embed.go](../../migrations/embed.go) 会按文件名自动加载并执行 `0005_incremental_submissions.sql`（长度 32 ≤ `schema_migrations.version VARCHAR(64)`）。因暂无按 `base_submission_id` 查询的业务路径且提交永不删除，暂不建额外部分索引：

```sql
-- 增量更新提交材料：记录基准提交、本次改动字段与免重测客观分来源。
ALTER TABLE submissions
    ADD COLUMN base_submission_id      BIGINT REFERENCES submissions(id) ON DELETE RESTRICT,
    ADD COLUMN changed_fields          JSONB  NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN score_inherited_from_id BIGINT REFERENCES submissions(id) ON DELETE RESTRICT,
    ADD CONSTRAINT chk_submissions_base_not_self
        CHECK (base_submission_id IS NULL OR base_submission_id <> id),
    ADD CONSTRAINT chk_submissions_changed_fields
        CHECK (
            jsonb_typeof(changed_fields) = 'array' AND (
                (base_submission_id IS NULL AND jsonb_array_length(changed_fields) = 0) OR
                (base_submission_id IS NOT NULL AND jsonb_array_length(changed_fields) >= 1)
            )
        ),
    ADD CONSTRAINT chk_submissions_inherited_not_self
        CHECK (score_inherited_from_id IS NULL OR score_inherited_from_id <> id),
    ADD CONSTRAINT chk_submissions_inherited_requires_valid
        CHECK (
            score_inherited_from_id IS NULL OR (
                base_submission_id IS NOT NULL
                AND valid_run_seq IS NOT NULL
            )
        );
```

- **既有数据兼容性**：所有 `0004` 历史行自动获得 `base_submission_id = NULL`、`changed_fields = '[]'::jsonb`、`score_inherited_from_id = NULL`，全部满足 4 条 `CHECK` 约束。
- **不新增 `test_status` 约束**：继承分版本在后续重测中（`QUEUED`/`TESTING`）或重测 `SYSTEM_ERROR` 时仍需保留 `score_inherited_from_id`。
- **`changed_fields` 元素枚举（固定格式，由服务层保证）**：表示**相对于所选基准 `base` 的本次上传行为**（不做文件内容比对）：
  - `"report"`：替换了实验报告 PDF
  - `"code"`：替换了源码压缩包
  - `"mode"`：切换了评测模式（`ONLINE` ↔ `OFFLINE`）
  - `"watermark"`：替换了水印文件
  - `"ch_auth"`：替换了 ClickHouse 凭据（在线模式下）
  - `"csv:<slot_key>"`：替换了指定离线 CSV 槽位（按 `slot_key` 字典序 `slices.Sort` 排列）
- **`score_inherited_from_id` 语义**：
  - 非 `NULL` 表示该提交**当前**生效的 `auto_score` 与 `validation_results` 沿用自指定提交（指向**根实测提交**：若 `base.ScoreInheritedFromID != nil` 则沿用 `base.ScoreInheritedFromID`，否则取 `base.ID`）。
  - 一旦该提交后续被手动重测并产出有效终态（`PASSED` / `PARTIAL_PASSED` / `FAILED`），`WriteOutcome` 立即将其置为 `NULL`；若重测落入 `SYSTEM_ERROR`，则保持不变。

### 3.2 模型与文件存储
1. **`internal/model/judge.go:74-131`**：
   - `Submission` 结构体新增 3 列：
     ```go
     BaseSubmissionID     *int64   `gorm:"column:base_submission_id"`
     ChangedFields        []string `gorm:"column:changed_fields;type:jsonb;serializer:json"`
     ScoreInheritedFromID *int64   `gorm:"column:score_inherited_from_id"`
     ```
   - `BeforeSave` 补充 `if s.ChangedFields == nil { s.ChangedFields = []string{} }`。
2. **`internal/pkg/filestore/filestore.go`（`PublishSubmissionFile` 结束于第 271 行之后）**：
   - **内部路径与符号链接校验**：
     ```go
     func (s *Store) validateSubmissionFile(dir SubmissionDir, relPath string) (string, error)
     ```
     1. 校验 `dir.ExpID > 0 && dir.GroupID > 0 && dir.SubID > 0`。
     2. 计算期望前缀 `prefix := filepath.Join("submissions", expID, groupID, subID) + string(os.PathSeparator)`，要求 `filepath.Clean(relPath)` 以 `prefix` 开头（严格限定为指定基准提交目录，防止跨组/跨实验/跨出 `submissions/`）。
     3. 用 `s.absPath(relPath)` 得到 `abs`。
     4. 调用 **`os.Lstat(abs)`**（禁止 `os.Stat`）：不存在返回 `ErrFileNotFound`；若 `info.Mode()&os.ModeSymlink != 0` 或 `!info.Mode().IsRegular()`，返回 `ErrUnsafePath` / `ErrFileNotFound`。
     5. 返回 `abs, nil`。
   - **安全读取基准提交文件**（供事务外预解析沿用 CSV 使用）：
     ```go
     func (s *Store) OpenSubmissionFile(dir SubmissionDir, relPath string) (io.ReadCloser, error)
     ```
     先调用 `s.validateSubmissionFile(dir, relPath)`，再 `os.Open(abs)`。
   - **安全克隆基准提交文件**：
     ```go
     func (s *Store) CloneSubmissionFile(dstDir, srcDir SubmissionDir, srcRelPath, name string) (string, error)
     ```
     1. 校验 `dstDir.ExpID > 0 && dstDir.GroupID > 0 && dstDir.SubID > 0 && name != "" && !strings.ContainsAny(name, "/\\")`，否则返回 `ErrUnsafePath`。
     2. 调用 `srcAbs, err := s.validateSubmissionFile(srcDir, srcRelPath)`。
     3. 构造 `rel := filepath.Join("submissions", dstExp, dstGroup, dstSub, name)` 与 `dstAbs, err := s.absPath(rel)`。
     4. `os.MkdirAll(filepath.Dir(dstAbs), 0o750)`；若 `os.Lstat(dstAbs)` 已存在，返回 `fmt.Errorf("提交文件已存在，禁止覆盖: %s", rel)`。
     5. 调用 `os.Link(srcAbs, dstAbs)` 创建硬链接（提交文件发布后严格只读，零额外磁盘占用，删除任一硬链接互不影响）。
     6. 若 `os.Link` 失败，使用 `errors.Is`（解包 `*os.LinkError`）判断是否命中 `syscall.EXDEV`、`syscall.EPERM`、`syscall.EOPNOTSUPP` 或 `syscall.EMLINK`；命中则调用 `copyFileAtomic(srcAbs, dstAbs)`，否则直接返回原错误。
   - **同目录原子复制回退**：
     ```go
     func copyFileAtomic(srcAbs, dstAbs string) error
     ```
     - **必须在 `filepath.Dir(dstAbs)` 下创建临时文件**（`os.CreateTemp(filepath.Dir(dstAbs), ".clone-*")`），禁止使用 `s.tmp`（否则 `s.tmp` 与目标目录跨文件系统时 `os.Rename` 仍会报 `EXDEV`）。
     - `io.Copy`、关闭目标文件、`os.Rename(tmpPath, dstAbs)` 任一步失败均 `os.Remove(tmpPath)` 并返回错误。
     - *(注：现有 `PublishSubmissionFile` 仍依赖 `s.tmp → submissions/` 的 `os.Rename`，故系统仍假设部署在同一 Docker `files` 卷内，不宣称支持任意跨文件系统部署。)*

### 3.3 HTTP 入口与 `SubmissionUpload`
1. **`internal/service/submission_upload.go:84-96`**：
   - `SubmissionUpload` 新增 2 个字段（合并原三个 `HasCH*` 布尔值为单一标记）：
     ```go
     BaseSubmissionID *int64
     CHAuthProvided   bool
     ```
   - 辅助方法（兼顾既有直接构造结构体且未设 `CHAuthProvided` 的单测，以及客户端显式传空串的拦截）：
     ```go
     func (up *SubmissionUpload) HasCHAuth() bool {
         return up.CHAuthProvided || up.CHDatabase != "" || up.CHUsername != "" || up.CHPassword != ""
     }
     ```
2. **`internal/api/judge_handler.go:102-130`（`consumeSubmissionPart`）**：
   - 在 `ch_database`、`ch_username`、`ch_password` 分支均置 `up.CHAuthProvided = true`（不改变原有读取与密码不裁剪逻辑）。
   - 新增 `case "base_submission_id":`（**字段可省略，但一旦出现必须是正整数且不可重复**，防止先传空串再传有效 ID 绕过重复检查）：
     ```go
     case "base_submission_id":
         if up.BaseSubmissionID != nil {
             return response.BadRequest("base_submission_id 重复")
         }
         value, err := readPartText(part, 32)
         if err != nil {
             return err
         }
         id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
         if err != nil || id <= 0 {
             return response.BadRequest("base_submission_id 必须为正整数")
         }
         up.BaseSubmissionID = &id
     ```
3. **在线凭据与环境校验行为表**：

| 请求场景 | 处理结果 |
| --- | --- |
| 在线增量，完全未传 `ch_*`，基准为 `ONLINE` 且已有凭据 | 复用 `base.CHAuthParamsEnc`，`ch_auth` 不计入 `changed_fields` |
| 显式传空 `ch_database` 或空 `ch_username` | `40001`（缺少数据库名与用户名） |
| 仅传空 `ch_password`（未传 `ch_database`/`ch_username`） | `40001`（缺数据库名和用户名） |
| `ch_database`、`ch_username` 合法，`ch_password` 为空 | 允许替换，按空密码加密保存，`ch_auth` 计入 `changed_fields` |
| `ch_password` 包含前后空格 | 原值加密保存 |
| 切换至 `OFFLINE` 或纯人工 | 不保存旧凭据（`ch_auth_params_enc = ''`） |
| `ONLINE` 且 `inheritScore == true`，托管容器 `STOPPED` | 允许提交（跳过 `ResolveClickHouseEndpointTx`） |
| `ONLINE` 且 `inheritScore == false`，托管容器 `STOPPED` 或未开通 | `40402`（由 `ResolveClickHouseEndpointTx` 校验；不执行实时 CH 连通性探测） |

### 3.4 关键后端函数签名与 `Submit` 两阶段流程

#### A. 明确的函数签名（`submission_upload.go` & `submission_service.go`）
1. `loadSubmissionSpecTx(tx *gorm.DB, exp *model.Experiment) (*SubmissionSpecDTO, *model.TestUnit, error)`（由原 `submissionSpecTx` 重命名并多返回 `*model.TestUnit`；**内部只用 `tx.First(&unit, *exp.TestUnitID)`，禁止 `FOR UPDATE` / `FOR SHARE`**）。
2. `func (s *SubmissionService) loadBaseSubmission(db *gorm.DB, experimentID, groupID, baseID int64, lock bool) (*model.Submission, error)`
   - `lock == true` 时追加 `clause.Locking{Strength: "UPDATE"}`；
   - 不存在 → `40401` `基准提交不存在`；
   - `base.GroupID != groupID` → `40301` `无权基于其他小组的提交更新`；
   - `base.ExperimentID != experimentID` → `40001` `基准提交不属于当前实验`；
   - `base.TestStatus == QUEUED || base.TestStatus == TESTING` → `40909`（`CodeJudgeBusy`）`基准提交正在排队或评测中，请等待本次评测完成后再更新`。
3. `func inspectOfflineCSVReader(slotKey string, r io.Reader) (csvInspection, error)`（从原 `inspectOfflineCSVFile` 抽离；内部 `io.ReadAll(io.LimitReader(r, MaxOfflineCSVTotalBytes+1))`，超限返回 `41301` `离线 CSV 合计超过 20MB 上限`，其余 BOM/UTF-8/NUL/CSV 解析不变）。
4. `func (s *SubmissionService) inspectReusedCSV(baseDir filestore.SubmissionDir, slotKey, relPath string) (csvInspection, error)`（独立小函数，调用 `s.store.OpenSubmissionFile(baseDir, relPath)` 并 `defer rc.Close()`，确保**每个文件读完立即关闭句柄**，不把 `defer` 放进循环）。
5. `func (s *SubmissionService) inspectUpload(spec *SubmissionSpecDTO, mode string, up *SubmissionUpload, base *model.Submission) (*uploadInspection, error)`（由原包级函数改为服务方法，以便调用 `s.inspectReusedCSV`）。
6. `func diffSubmissionChanges(base *model.Submission, spec *SubmissionSpecDTO, mode string, up *SubmissionUpload) ([]string, bool)`（**不返回 `error`**；返回 `(changedFields, evalChanged)`，由调用方 `Submit` 检查 `base != nil && len(changed) == 0` 并返回 `40001`）。
7. `func verifyUploadContent(ins *uploadInspection, spec *SubmissionSpecDTO, mode string, up *SubmissionUpload, base *model.Submission) error`（**仍只返回 `error`**，不接收 `chEncrypted`；校验通过后由 `Submit` 决定最终 `encrypted`）。
8. `func sameWatermarks(a, b []string) bool`（对 `a`、`b` 分别 `slices.Clone` 后 `slices.Sort` 再 `slices.Equal`，避免因 `ImportWatermarks` 保留导入顺序而误判需要重测，且不修改原切片）。
9. `func canInheritScore(base *model.Submission, exp *model.Experiment, unit *model.TestUnit, spec *SubmissionSpecDTO, group *model.LabGroup, evalChanged bool) bool`。
10. `func (s *SubmissionService) publishSubmissionFiles(tx *gorm.DB, dir filestore.SubmissionDir, submissionID int64, mode string, spec *SubmissionSpecDTO, up *SubmissionUpload, base *model.Submission) (publishedFiles, error)`。

#### B. 事务外预检（`submission_service.go:80-108`）
1. `exp, unit, err := s.loadExperimentAndUnit(...)`；`spec := buildSubmissionSpec(exp, unit)`（`nil` 时保持原 `40001`）。
2. 若 `up.BaseSubmissionID != nil`：
   - 调用 `basePre, err = s.loadBaseSubmission(s.db.WithContext(ctx), experimentID, groupID, *up.BaseSubmissionID, false)`（在解析 CSV 前尽早拦截 `404`/`403`/`400`/`409`）。
   - `rawMode := up.UsedEvalMode`；若 `rawMode == "" && !spec.PureManual`，取 `rawMode = basePre.UsedEvalMode`。
3. `mode, err := resolveSubmissionMode(spec, rawMode)`。
4. `inspection, err := s.inspectUpload(spec, mode, up, basePre)`：
   - **报告与源码**：`basePre == nil` 时保持原必传校验；`basePre != nil` 时允许省略，要求 `up.Report != nil || basePre.ReportPath != ""` 与 `up.Code != nil || basePre.CodePath != ""`（否则 `40001`）。
   - **纯人工**：保持原逻辑（拒绝 `up.Watermark != nil` 与 `len(up.OfflineCSV) > 0`）。
   - **水印**：若 `up.Watermark != nil`，调用 `inspectWatermarkFile(up.Watermark)`。
   - **在线模式**：拒绝 `len(up.OfflineCSV) > 0`。需要新凭据的条件：`needNewCHAuth := basePre == nil || up.HasCHAuth() || basePre.UsedEvalMode != model.EvalModeOnline || basePre.CHAuthParamsEnc == ""`；仅当 `needNewCHAuth` 为真时校验 `strings.TrimSpace(up.CHDatabase) != "" && strings.TrimSpace(up.CHUsername) != ""`（否则 `40001`）。
   - **离线模式**：
     - 解析本次新上传的 `up.OfflineCSV` 写入 `inspection.Slots[slotKey]`（仅保留表头集合与行数）。
     - 若 `basePre != nil && basePre.UsedEvalMode == model.EvalModeOffline`：对 `spec.OfflineSlots` 中**已声明**且本次未新上传、且 `basePre.OfflineFiles[slot.SlotKey]` 存在的槽位，调用 `s.inspectReusedCSV(baseDir, slot.SlotKey, prev.Path)` 写入 `inspection.Slots[slot.SlotKey]`（已从规则删除的旧槽位直接忽略，不阻塞更新）。
5. **凭据加密**：仅当 `!spec.PureManual && mode == model.EvalModeOnline && up.HasCHAuth() && strings.TrimSpace(up.CHDatabase) != ""` 时调用 `s.encryptCHAuth(up)`。
6. 读取提交人 `submitter.RealName`（不变）。

#### C. 事务内锁定与校验（`submission_service.go:117-205`）
1. 锁 `experiments`（`FOR UPDATE`）。
2. **先调用 `checkSubmissionOpen(&locked, time.Now())`**（避免解引用草稿实验的 `nil` `currentSpec`），再调用 `currentSpec, currentUnit, err := loadSubmissionSpecTx(tx, &locked)`。
3. 若 `currentSpec.PureManual != spec.PureManual`，返回 `40903` `实验评测模式已变更，请刷新后重新提交`（防止纯人工与普通离线同为 `OFFLINE` 漏检）。
4. 锁 `lab_groups`（`FOR UPDATE`），复核 `stillMember > 0`（保持 `40903`）。
5. 若 `up.BaseSubmissionID != nil`，调用 `base, err = s.loadBaseSubmission(tx, experimentID, groupID, *up.BaseSubmissionID, true)`（`FOR UPDATE`）。
6. 复核 `txMode`：
   - `rawTxMode := up.UsedEvalMode`；若 `base != nil && rawTxMode == "" && !currentSpec.PureManual`，取 `base.UsedEvalMode`。
   - `txMode, err := resolveSubmissionMode(currentSpec, rawTxMode)`；**若 `err != nil`（预检已通过、锁内模式不再受支持）或 `txMode != mode`，统一返回 `40903` `实验评测模式已变更，请刷新后重新提交`**。
7. 调用 `changed, evalChanged := diffSubmissionChanges(base, currentSpec, txMode, up)`：
   - `base == nil` 返回 `[]string{}, true`。
   - `base != nil` 按固定顺序收集：`"report"`（`up.Report != nil`）、`"code"`（`up.Code != nil`）；若 `!currentSpec.PureManual`，再依次收集 `"mode"`（`txMode != base.UsedEvalMode`）、`"watermark"`（`up.Watermark != nil`）、`"ch_auth"`（`txMode == ONLINE && up.HasCHAuth()`）、以及 `slices.Sort` 后的 `"csv:" + slotKey`（`txMode == OFFLINE`）；这四项任一出现即置 `evalChanged = true`。
   - 调用方检查：若 `base != nil && len(changed) == 0`，返回 `40001` `未修改任何材料，请至少替换一项文件、凭据或评测模式`。
8. 调用 `verifyUploadContent(inspection, currentSpec, txMode, up, base)`：
   - 若 `base != nil`，复核 `up.Report != nil || base.ReportPath != ""` 与 `up.Code != nil || base.CodePath != ""`（否则 `40001`）。
   - 纯人工分支不变（拒绝 `up.Watermark` 与 `up.OfflineCSV`）。
   - 水印：`hasWatermark := up.Watermark != nil || (base != nil && base.WatermarkPath != "")`；`currentSpec.RequiresWatermark && !hasWatermark` → `40001` `该实验要求提交水印文件`。
   - 在线模式：拒绝 `len(up.OfflineCSV) > 0`；若 `needNewCHAuth`（同预检条件）为真，复核 `strings.TrimSpace(up.CHDatabase) != "" && strings.TrimSpace(up.CHUsername) != ""`（否则 `40001`）。
   - 离线模式：
     - 构建 `declared` 映射；仅对**本次新上传**的 `up.OfflineCSV` 拒绝未声明槽位（`40001`）。
     - 遍历 `currentSpec.OfflineSlots`，仅累加**最新规则下实际发布的文件**（替换槽位只算一次）：
       - `saved := up.OfflineCSV[slot.SlotKey]` 非空 → `effectiveTotal += saved.Size`；
       - 否则若 `base != nil && base.UsedEvalMode == model.EvalModeOffline` 且 `prev, ok := base.OfflineFiles[slot.SlotKey]; ok` → `effectiveTotal += prev.Size`；
       - 否则：若 `slot.Required` 加入 `missing`，`continue`。
       - 取 `parsed, ok := inspection.Slots[slot.SlotKey]`；**若 `!ok`（并发期间规则新增了该槽位且 `base` 恰好有同名旧文件未被预解析），返回 `40903` `评测规则已更新，请刷新后重新提交`，严禁持锁重新读文件**。
       - 调用 `checkOfflineSlotContent(slot, parsed)`。
     - `len(missing) > 0` → `40001` + `details.missing_slots`。
     - `effectiveTotal > MaxOfflineCSVTotalBytes` → `41301` `离线 CSV 合计超过 20MB 上限`。
   - 在 `Submit` 内确定最终密文 `encrypted`：仅当 `txMode == ONLINE && !currentSpec.PureManual` 时，若 `needNewCHAuth` 则 `encrypted = chEncrypted`（且若 `encrypted == ""` 返回 `40001`），否则 `encrypted = base.CHAuthParamsEnc`；其他模式为 `""`。
9. 判定 `inheritScore := canInheritScore(base, &locked, currentUnit, currentSpec, &group, evalChanged)`——**全部条件同时满足才返回 `true`**：
   - `base != nil && !evalChanged && !currentSpec.PureManual`
   - `base.ValidRunSeq != nil`
   - `base.TestStatus` 属于 `PASSED`、`PARTIAL_PASSED` 或 `FAILED`（排除 `SYSTEM_ERROR`）
   - `base.TestUnitID != nil && base.TestUnitVersion != nil && locked.TestUnitID != nil && currentUnit != nil && *base.TestUnitID == *locked.TestUnitID && *base.TestUnitVersion == currentUnit.Version`
   - 若 `currentSpec.RequiresWatermark` 为真：`sameWatermarks(base.WatermarkSnapshot, group.ExpectedWatermarks)`
10. **在线模式端点校验（`submission_service.go:167`）**：
    - `if txMode == model.EvalModeOnline && !currentSpec.PureManual && !inheritScore` → 调用 `s.envs.ResolveClickHouseEndpointTx(tx, groupID)`。
11. `now := time.Now()` → `checkDeadline(&locked, now)`。
12. 构造 `created` 并 `tx.Create(&created)`：
    - `BaseSubmissionID: up.BaseSubmissionID`，`ChangedFields: changed`。
    - 若 `inheritScore`：
      - `inheritedFrom := base.ID`；若 `base.ScoreInheritedFromID != nil`，取 `*base.ScoreInheritedFromID`（指向根实测提交）。
      - `unitID, unitVer := *base.TestUnitID, *base.TestUnitVersion`；`runSeq, validRunSeq := 1, 1`。
      - 赋值 `TestUnitID = &unitID`、`TestUnitVersion = &unitVer`、`WatermarkSnapshot = slices.Clone(base.WatermarkSnapshot)`、`RunSeq = runSeq`、`ValidRunSeq = &validRunSeq`、`TestStatus = base.TestStatus`、`QueuedAt = nil`、`StartedAt = nil`、`JudgedAt = base.JudgedAt`、`ValidJudgedAt = base.ValidJudgedAt`、`LastError = ""`、`AutoScore = base.AutoScore`、`ValidationResults = slices.Clone(base.ValidationResults)`、`ScoreInheritedFromID = &inheritedFrom`。
    - 否则：`TestStatus = model.TestStatusNotTested`、`RunSeq = 0`、`ValidRunSeq = nil`、`ScoreInheritedFromID = nil`。
    - **所有批阅字段**（`GradedAutoScore`、`GradedRunSeq`、`GradedResults`、`ManualScore`、`BonusScore`、`ReviewComment`、`ReviewerID`、`ReviewedAt`、`MemberSnapshot`、`MemberAdjustments`、`FinalManualSelected`）一律保持零值，**绝不从 `base` 继承**。
13. 发布与克隆文件：`publishSubmissionFiles(tx, dir, created.ID, txMode, currentSpec, up, base)`：
    - 若 `base != nil`，`baseDir := filestore.SubmissionDir{ExpID: base.ExperimentID, GroupID: base.GroupID, SubID: base.ID}`。
    - `report`：新传走 `PublishSubmissionFile(dir, up.Report, "report.pdf")`，否则走 `CloneSubmissionFile(dir, baseDir, base.ReportPath, "report.pdf")`（沿用 `base.ReportFilename`）。
    - `code`：新传走 `PublishSubmissionFile(dir, up.Code, submissionCodeStorageName(up.CodeName))`，否则走 `CloneSubmissionFile(dir, baseDir, base.CodePath, filepath.Base(base.CodePath))`（沿用 `base.CodeFilename`；`filepath.Base` 可正确保留 `code.tar.gz`）。
    - `watermark`：仅 `!currentSpec.PureManual` 时处理——新传走 `PublishSubmissionFile(dir, up.Watermark, "watermark.txt")`，否则若 `base != nil && base.WatermarkPath != ""` 走 `CloneSubmissionFile(dir, baseDir, base.WatermarkPath, "watermark.txt")`。
    - `offline_files`：**必须删除 [submission_upload.go:442](../../internal/service/submission_upload.go#L442) 原有的 `&& len(up.OfflineCSV) > 0` 条件**，改为 `if mode == model.EvalModeOffline && !spec.PureManual`（否则仅更新报告的离线提交会跳过全部旧 CSV 克隆！）：
      - 仍对 `up.OfflineCSV` 做 `declared` 白名单兜底；
      - 遍历 `spec.OfflineSlots`：新传走 `PublishSubmissionFile(dir, saved, "csv_"+slot.SlotKey+".csv")`，未新传且 `base != nil && base.UsedEvalMode == model.EvalModeOffline` 且 `prev, ok := base.OfflineFiles[slot.SlotKey]; ok` 走 `CloneSubmissionFile(dir, baseDir, prev.Path, "csv_"+slot.SlotKey+".csv")`（沿用 `prev.Filename` 与 `prev.Size`）；
      - 若 `mode == ONLINE` 或 `spec.PureManual`，不克隆、保持 `{}`。
    - 一次 `UPDATE` 写回文件列；任一步失败时外层 `s.store.CleanupSubmission(dir)` 清理新目录（`unlink` 不影响 `base`），`defer up.CleanupTemps(s.store)` 清理残留临时文件。
14. `LockGroupTx(tx, groupID)` → `RecomputeFinalSubmissionTx(tx, experimentID, groupID)` → `reviewedFinalScoreTx(...)`。

#### D. 评测写回与 DTO 同步
- **`internal/service/judge_worker.go:319-332`（`WriteOutcome`）**：在 `else`（非 `SYSTEM_ERROR` 的有效终态）分支，令 `patch.ScoreInheritedFromID = nil` 并向 `fields` 追加 `"score_inherited_from_id"`（GORM `Select(fields).Updates(patch)` 会显式写入 `NULL`）；`SYSTEM_ERROR` 分支保持不变。
- **`internal/service/submission_query.go:16-43, 180-204`（`SubmissionDTO`）**：新增 `BaseSubmissionID *int64`、`ChangedFields []string`、`HasCHAuth bool`、`ScoreInheritedFromID *int64`；`toSubmissionDTO` 中 `ChangedFields == nil` 归一为 `[]string{}`，`HasCHAuth: sub.CHAuthParamsEnc != ""`。
- **`internal/service/judge_run.go:27-42, 149-156`（`JudgeResultDTO`）**：新增 `ScoreInheritedFromID *int64`（`json:"score_inherited_from_id"`）并填充 `sub.ScoreInheritedFromID`。

### 3.5 助教端批阅后更新派生（`internal/service/review_progress.go`）
不新增数据库列，直接复用 `buildGroupProgress` 中已加载的该组全量 `submissions`（零额外 SQL）。**必须按批阅时间（而非仅按 `sub.ID > final.ID`）判定**，避免“先交 `v1`、`v2`，后批阅 `v1`”或历史 `0004` 数据误报：

```go
const (
    PostReviewUpdateNone     = "NONE"
    PostReviewUpdateReport   = "REPORT"
    PostReviewUpdateCode     = "CODE"
    PostReviewUpdateEvalOnly = "EVAL_ONLY"
)
```

`GroupProgressDTO` 新增：
```go
PostReviewUpdate         string `json:"post_review_update"`
LatestReportSubmissionID *int64 `json:"latest_report_submission_id"`
```

`computePostReviewUpdate(final *model.Submission, submissions []model.Submission) (string, *int64)`（以**本组在该实验下最近一次批阅时间**为基准）：
1. 若 `final == nil || final.ReviewedAt == nil`：返回 `PostReviewUpdateNone, nil`。
2. 遍历 `submissions`，计算所有 `sub.ReviewedAt != nil` 中的最大时间 `lastReviewedAt`（以 `*final.ReviewedAt` 初始化）。
3. 再次遍历 `submissions`，仅考虑 **`sub.ReviewedAt == nil && sub.CreatedAt.After(lastReviewedAt)`** 的记录：
   - 若 `sub.BaseSubmissionID == nil || slices.Contains(sub.ChangedFields, "report")`：置 `kind = PostReviewUpdateReport`，并更新 `latestReportID` 为更大的 `sub.ID`（解决 `v1(已批) → v2(改报告) → v3(仅改CSV)` 链式漏报）。
   - 否则若 `slices.Contains(sub.ChangedFields, "code")`：若 `kind != PostReviewUpdateReport`，置 `kind = PostReviewUpdateCode`。
   - 否则：若 `kind == PostReviewUpdateNone`，置 `kind = PostReviewUpdateEvalOnly`（学生基于其他历史版本仅改 CSV 时亦归类为 `EVAL_ONLY`，不做文件内容比对）。
4. 仅当 `kind == PostReviewUpdateReport` 时返回非空 `latestReportID`。

### 3.6 自动评测切换为纯人工后的自动选版修复（阶段 2）
> `review_service.go`（`0 / 0 / []`）、`grade_export_service.go` 与 `review_progress.go` 的纯人工 `0` 分计分修复已提前至[第 6 项方案](m3-separate-scoring-plan.md)阶段 1。本方案阶段 2 仅补齐自动选版：

- **`internal/service/submission_final.go:31, 46`**：查询 `exp` 时补选 `auto_max_score, test_unit_id`；若 `isPureManualExperiment(&exp)` 为真，跳过 `valid_run_seq IS NOT NULL` 排序，直接按 `created_at DESC, id DESC` 选取未受保护的正式版（已批阅/手动指定的正式版仍受第 20 行保护）。

---

## 四、前端详细设计

### 4.1 类型与纯函数工具
1. **`web/src/api/types.ts`**：
   - `SubmissionRecord` 新增 `base_submission_id: number | null`、`changed_fields: string[]`、`has_ch_auth: boolean`、`score_inherited_from_id: number | null`。
   - `JudgeResult` 新增 `score_inherited_from_id: number | null`。
   - 新增 `export type PostReviewUpdate = 'NONE' | 'REPORT' | 'CODE' | 'EVAL_ONLY'`，`GroupProgress` 新增 `post_review_update: PostReviewUpdate` 与 `latest_report_submission_id: number | null`。
2. **`web/src/utils/submissionForm.ts`**：
   - `SubmissionUploadPayload` 新增 `baseSubmissionId?: number | null`、`sendCHAuth?: boolean`，将 `report`、`code` 改为可选（`File | null`）。
   - `buildSubmissionForm`：`isIncremental = payload.baseSubmissionId != null`；为真时 `append('base_submission_id', String(payload.baseSubmissionId))`；`report`/`code`/`watermark` 仅非空时 `append`；`ch_database`/`ch_username`/`ch_password` 仅 `payload.usedEvalMode === 'ONLINE' && (!isIncremental || payload.sendCHAuth)` 时 `append`。
3. **`web/src/utils/submissionUpdate.ts`（新建，仅 `import type`，零运行时导入）**：
   - `canReuseCHAuth(base: SubmissionRecord | null): boolean`：`base !== null && base.used_eval_mode === 'ONLINE' && base.has_ch_auth`。
   - `shouldSendCHAuth(onlineActive: boolean, base: SubmissionRecord | null, replaceCHAuth: boolean): boolean`：`onlineActive && (!canReuseCHAuth(base) || replaceCHAuth)`。
   - `resolveInitialEvalMode(spec: SubmissionSpec, base: SubmissionRecord | null): 'ONLINE' | 'OFFLINE'`：纯人工返回 `'OFFLINE'`；若 `base` 存在且 `base.used_eval_mode` 受 `spec.eval_mode` 允许，返回之；否则支持 `'OFFLINE'` 则返回 `'OFFLINE'`，否则 `'ONLINE'`。
   - `mergedOfflineCandidates(spec: SubmissionSpec, base: SubmissionRecord | null, selected: Record<string, { name: string; size: number } | null | undefined>)`：按 `spec.offline_slots` 合并新选文件与 `base`（仅 `base.used_eval_mode === 'OFFLINE'`）既有槽位，直接喂给既有 `checkOfflineReplacement`。
   - `evaluateIncrementalState(input: IncrementalStateInput)`：
     ```ts
     export interface IncrementalStateInput {
       spec: SubmissionSpec
       submitMode: 'full' | 'incremental'
       historyReady: boolean // 增量模式下历史已加载成功且无错误
       base: SubmissionRecord | null
       evalMode: 'ONLINE' | 'OFFLINE'
       report: { name: string; size: number } | null
       code: { name: string; size: number } | null
       watermark: { name: string; size: number } | null
       replaceCHAuth: boolean
       chDatabase: string
       chUsername: string
       offlineFiles: Record<string, { name: string; size: number } | null | undefined>
     }
     ```
     返回值 `{ basePending, modeForcedChanged, sendCHAuth, changedFields, evalChanged, missingItems, offlineTotalExceeded, canSubmit }`，严格遵守：
     - `activeBase = input.submitMode === 'incremental' ? input.base : null`；
     - `pureManual = Boolean(input.spec.pure_manual)`；`onlineActive = !pureManual && input.evalMode === 'ONLINE'`；`offlineActive = !pureManual && input.evalMode === 'OFFLINE'`；
     - `basePending = activeBase !== null && (activeBase.test_status === 'QUEUED' || activeBase.test_status === 'TESTING')`；
     - `modeForcedChanged = activeBase !== null && !pureManual && ((input.spec.eval_mode === 'ONLINE' && activeBase.used_eval_mode !== 'ONLINE') || (input.spec.eval_mode === 'OFFLINE' && activeBase.used_eval_mode !== 'OFFLINE'))`；
     - `sendCHAuth = shouldSendCHAuth(onlineActive, activeBase, input.replaceCHAuth)`；
     - `changedFields` **仅统计当前生效模式下实际发送的材料**，离线 CSV 槽位用默认 `.sort()`（与 Go `slices.Sort` 一致）；
     - `offlineTotalExceeded` **仅在 `offlineActive` 且 `input.spec.offline_csv_total_max_mb` 为正数时计算**（缺省或 `0` 视为不限，与 `submissionUpload.ts:84` 一致）；
     - `canSubmit`：`if (input.submitMode === 'incremental' && (!input.historyReady || activeBase === null)) return false`；其余要求 `!basePending && missingItems.length === 0 && !offlineTotalExceeded && (activeBase === null || changedFields.length > 0)`。
   - `formatChangedFields(fields: string[]): string`：如 `['report', 'csv:orders']` → `'报告、CSV（orders）'`；空数组返回 `'全新提交'`。
   - `postReviewBadgeView(kind: PostReviewUpdate)`：`'REPORT'` → `{ label: '有新报告', type: 'warning' }`、`'CODE'` → `{ label: '有新源码', type: 'info' }`、`'EVAL_ONLY'` → `{ label: '仅更新评测材料', type: 'muted' }`、`'NONE'` → `null`。
4. **`web/src/utils/judgePolling.ts` & `web/src/utils/review.ts`**：
   - `ScoreRecord`（第 70 行）新增 `score_inherited_from_id?: number | null`。新增小函数 `withInheritedSource(note: string, sourceId: number | null | undefined)`：当 `sourceId != null` 时，若 `note` 已含 `（` / `）` 则追加 ` · 沿用自 #${sourceId}`，否则追加 `（沿用自 #${sourceId}）`。
   - **覆盖全部 `valid_run_seq !== null` 分支**（重测中、系统异常、已批阅、有效零分、正常有效分），包括 `judgePolling.ts:99-113` 与 `review.ts:53-94`（注意仅在 `score_inherited_from_id != null` 时附加后缀，不改变既有 112 项断言）。

### 4.2 页面与组件改动
1. **`web/src/components/SubmitDialog.vue`**：
   - Props 新增可选 `initialBaseId?: number | null`（`ExperimentDetail.vue` 无需改动）。
   - **首次挂载与防乱序监听**（避免 `SubmissionList.vue` 用 `v-if="updateExperiment"` 首次挂载 `modelValue = true` 时普通 `watch` 不触发）：
     ```ts
     watch(
       () => [props.modelValue, props.experiment.id, props.initialBaseId] as const,
       ([open]) => {
         loadSeq += 1
         if (!open) return
         void initDialog(loadSeq)
       },
       { immediate: true },
     )
     ```
     - `ExperimentDetail.vue` 初始 `modelValue = false`，`if (!open) return` 不会触发请求（`TA`/`ADMIN` 安全）。
     - 关闭弹窗即递增 `loadSeq`，丢弃在途 `listGroupSubmissions` 响应。
     - **历史加载中或失败**：维护 `loadingHistory` 与 `historyError`。加载失败时**绝不当作无历史**，保留错误提示条与「重试」按钮，此时 `historyReady = false` 禁止增量提交（用户可手动切换为「全新提交」）。
   - **模式与基准选择**：
     - 加载成功且 `history.length === 0`：若 `props.initialBaseId != null`（显式从列表点入但已不存在），保持 `submitMode = 'incremental'`、`baseSubmissionId = null` 并提示「指定的基准提交 #X 不存在，请刷新或切换为全新提交」；否则 `submitMode = 'full'`，隐藏切换栏，界面与基线一致。
     - 加载成功且 `history.length > 0`：默认 `submitMode = 'incremental'`：
       - 若 `props.initialBaseId != null`：仅当它在 `history` 中存在时选中；**不存在时禁止静默回退到 `history[0]`**，置 `baseSubmissionId = null` 并提示刷新或手动选版。
       - 若 `props.initialBaseId == null`：默认选中 `history[0].id`（本组最近一次提交）。
     - 切换 `baseSubmissionId` 时：按 `resolveInitialEvalMode` 重算 `form.mode`，重置 `form.replaceCHAuth = false`，重新计算沿用文件与缺项。
     - 下拉项标注在途状态并禁用（`:disabled="isPendingStatus(item.test_status)"`）；若当前选中基准为 `QUEUED`/`TESTING`，显示 `warning` 提示条并附「刷新状态」按钮（刷新时递增 `loadSeq`，**保留用户当前选择的 `baseSubmissionId`、已选文件、凭据与 `replaceCHAuth`，绝不悄悄换版**），禁用提交按钮。
   - **材料区“沿用”与“替换”**：
     - 未选新文件且 `base` 已有 → 显示 `沿用：${filename}`（水印显示 `沿用 #X 水印文件`），标签显示「可替换」；
     - 已选新文件 → 显示 `将替换：${file.name}` 并附「清除」按钮（`@click.stop.prevent` 清空回沿用）；
     - 未选新文件且 `base` 缺失且必传 → 高亮提示 `需补传（原版本缺失）`。
     - 离线 CSV 选择时通过 `mergedOfflineCandidates` 调用既有 `checkOfflineReplacement`。
     - **在线模式 ClickHouse 凭据**（避免勾选后复选框消失、以及 `OFFLINE → ONLINE` 漏传）：
       - 当 `onlineActive && isIncremental && canReuseCHAuth(base)` 时，**始终渲染** `沿用 #X 已保存的 ClickHouse 凭据` + `<el-checkbox v-model="form.replaceCHAuth">更新凭据</el-checkbox>`；
       - 当 `state.sendCHAuth` 为真时渲染 `<ChPingButton>`；
       - 提交时 `buildSubmissionForm` 的 `sendCHAuth` 直接绑定 `state.sendCHAuth`。
   - **提交前摘要（分三类，避免误导纯人工学生）**：
     - 仅在 `isIncremental && state.canSubmit && base` 时显示：`将基于 #${base.id} 生成新版本：替换「${formatChangedFields(state.changedFields)}」`：
       1. 纯人工实验：追加「；提交后由助教人工批阅」。
       2. 非纯人工、`!state.evalChanged` 且 `base.test_status` 为 `PASSED`/`PARTIAL_PASSED`/`FAILED`：追加「；若评测规则与水印未变化，可沿用原客观分（`${base.auto_score}` 分），最终以提交结果为准」。
       3. 其余自动评测场景：追加「；提交后请在「我的提交」点击「开始测试」」。
     - 若 `base.reviewed_at !== null`：追加「（原版本已批阅，不会替换已批阅正式版与主观分；若新版本跑出更高客观分，最终总评会自动按最高客观分重算）」。
   - **提交后 Toast**：
     - `record.score_inherited_from_id !== null` → `更新成功（提交 #${record.id}），已沿用 #${record.score_inherited_from_id} 的客观分（${record.auto_score} 分），无需重新评测`；
     - 增量且 `!state.evalChanged`、非纯人工、但 `record.test_status === 'NOT_TESTED'` → `提交成功（提交 #${record.id}），因评测规则或水印变更、或原版本无有效终态，未沿用旧成绩，请在「我的提交」点击「开始测试」`；
     - 其余 → `提交成功（提交 #${record.id}）`。
2. **`web/src/views/SubmissionList.vue`**：
   - 「实验 / 提交」列（第 225–228 行下方）：`row.base_submission_id !== null` 时展示 `.sub-meta`：`基于 #${row.base_submission_id} 更新：${formatChangedFields(row.changed_fields)}`；`row.score_inherited_from_id !== null` 时附 ` · 成绩沿用自 #${row.score_inherited_from_id}`。
   - 「文件」列（第 269 行 `.file-cell` 下方，`last_error` 上方）：增加 `<div v-if="canShowUpdate(row)" class="sub-actions">` 放置「基于此版更新」按钮（`pending(row)` 时 `:disabled="true"` 并加 `title`；任一行加载 `getExperiment` 期间 `loadingUpdateId !== null`，禁用其他行「基于此版更新」按钮防止乱序响应）。
   - `canShowUpdate(row)`：从 `experiments.value` 查找对应实验，**找不到时返回 `false` 隐藏入口**（因 `ExperimentService.List` 对学生恒过滤归档实验），同时过滤 `exp.archived`、未绑定规则的非纯人工实验、以及本地时间已过 `exp.deadline`（后端 `checkDeadline` 仍为最终权威）。
   - 点击成功后设置 `updateBaseId = row.id`、`updateExperiment = detail`、`updateVisible = true`，`@submitted="load"`。
3. **`web/src/components/JudgeResultModal.vue`**：
   - 仅在 `!showingGraded && current.score_inherited_from_id != null` 时在 `sourceNote` 末尾追加 `（沿用自 #${current.score_inherited_from_id}）`（`showingGraded` 批阅历史明细保持独立，不追加当前继承来源）。
4. **`web/src/views/admin/SubmissionProgress.vue`**：
   - 第 145 行「批阅状态」列宽由 `width="120"` 调整为 `width="148"`（实施第 6 项后总宽 `1100 → 1128px ≤ 1178px`；纯人工 `0` 分已由第 6 项 `effective_auto_score` 统一返回）。
   - `row.review_status === 'REVIEWED'` 且 `postReviewBadgeView(row.post_review_update)` 非空时：`muted` 渲染 `<div class="group-meta">仅更新评测材料</div>`，`warning`/`info` 渲染 `<el-tag>`。
5. **`web/src/views/admin/SubmissionReview.vue`**：
   - `currentGroup?.post_review_update === 'REPORT' && currentGroup.latest_report_submission_id && current?.id === currentGroup.final_submission?.id` 时展示 `.review-alert`（`type="warning"`）与「查看新报告」按钮（调用 `switchVersion`）。
   - 第 288 行版本下拉 `<el-option>` 的 `label`：`version.base_submission_id !== null` 时末尾追加 `` ` · 更新：${formatChangedFields(version.changed_fields)}` ``。

---

## 五、分阶段实施规划与验收标准

分 **3 个独立提交** 依次完成，每阶段全部验收通过即提交：

### 阶段 1：数据库迁移、文件克隆与提交/评测后端
- **改动点**：`0005_incremental_submissions.sql`、`migrations_test.go`、`filestore.go`、`filestore_test.go`、`internal/model/judge.go`、`judge_handler.go`、`submission_upload.go`、`submission_service.go`、`submission_query.go`、`judge_run.go`、`judge_worker.go`、`submission_service_test.go`、`submission_flow_test.go`。
- **实现需求**：`0005` 升级、安全硬链接/同目录原子复制克隆、单表增量提交、空提交与空/非法 `base_submission_id` 拦截、在途基准拦截、最新规则校验、免重测客观分继承与重测清空来源。
- **验收条件**：
  1. **迁移测试**：带数据的 `0004` 库升级至 `0005` 成功且历史数据保留；自引用、全新提交设置 `score_inherited_from_id`、空 `changed_fields`、非数组 `changed_fields`、无有效分却写 `score_inherited_from_id`、删除被引用基准均被约束拒绝；重复执行 `Run` 幂等。
  2. **文件存储测试**：`CloneSubmissionFile` 同文件系统创建硬链接；`CleanupSubmission` 删除新目录后源文件完好可读；**实际执行 `copyFileAtomic` 分支**并验证拷贝失败（含临时文件）被清理且临时文件位于 `filepath.Dir(dstAbs)`；`.tar.gz` 源码克隆后可下载且文件名正确；目标已存在、源文件缺失、符号链接、跨组/跨实验目录、路径穿越均报错。
  3. **提交与继承核心测试**：
     - 仅替换 `report`（或仅 `code`、或 `report + code`）基于 `PASSED`/`PARTIAL_PASSED`/`FAILED`（含有效 0 分）：`run_seq = 1`、`valid_run_seq = 1`、继承 `auto_score` / `validation_results` / `valid_judged_at`、`score_inherited_from_id` 指向根实测提交（链式 `v1 → v2 → v3` 均指向 `v1`）；**不存在受保护正式版且基准原本为最高优先级候选时**，`v2` 凭更大 ID 自动成为 `is_final`；
     - 离线仅更新 PDF 时，所有沿用 CSV 均实际存在于新提交目录且后续可成功重测；
     - 在线凭据全表：未传 `ch_*` 复用密文（且 `inheritScore == true` 时托管容器 `STOPPED` 仍允许提交）；显式传空 `db`/`user` 或仅传空 `password` 返 `40001`；合法 `db`/`user` + 空密码或带空格密码按原值保存；`inheritScore == false` 且托管容器 `STOPPED` 返 `40402`；切至 `OFFLINE`/纯人工不保留旧凭据；
     - 离线 CSV 合并大小恰好 `20MB` 成功，超出 `1` 字节返 `41301`；替换槽位只算一次；
     - 规则与水印变更：新增必传槽位/水印/必选列或收紧 `max_rows` 时返 `40001` 明确提示；删除旧可选槽位自动丢弃；更换 `TestUnit` ID（即使版本号同为 `1`）或版本号递增或水印内容变化均不继承（`NOT_TESTED`）；**水印仅调整顺序不触发重测**；
     - 基准为 `SYSTEM_ERROR`（即使有历史 `valid_run_seq`）或 `NOT_TESTED`：不继承（`NOT_TESTED`）；
     - 基准为 `QUEUED` 或 `TESTING`：无论改什么材料均返 `40909`；
     - 继承分与批阅/重测交互：`expected_run_seq = 1` 批阅成功；重测开始后用旧序号 `1` 保存返 `40910`；重测 `SYSTEM_ERROR` 后保留 `score_inherited_from_id` 且 `expected_run_seq = 2` 批阅成功并保存 `graded_run_seq = 1`；重测有效完成后 `score_inherited_from_id` 清空为 `NULL`；
     - **双确定性并发测试**（复用 `submission_service_test.go:683-712` 锁等待探针，不依赖 `sleep`）：(a) 暂停 Worker，`Submit(base=v1)` 与 `RunJudge(v1)` 严格串行无死锁，要么 `Submit` 先继承、`RunJudge` 后入队，要么 `RunJudge` 先入队、`Submit` 返 `40909`；(b) 重测在 `Submit` 取得锁前完成，`Submit` 继承最新锁内成绩而非过期 `basePre`；
     - 并发规则变更：预解析后并发切换纯人工、改不支持模式或新增已存在旧文件的槽位，锁内复核返回 `40903`（不持锁读文件）；
     - 安全与既有保护：空提交返 `40001`；空或重复 `base_submission_id` 返 `40001`；跨组返 `40301`；跨实验返 `40001`；不存在返 `40401`；超期返 `40303`；调组、连接池上限为 1 均通过；提交响应/历史/评测明细/批阅进度均不泄漏 ClickHouse 凭据；
     - 失败回滚：模拟 `CloneSubmissionFile` 失败，事务回滚、新目录与临时文件无残留、基准目录无损。
  4. `export DB_DSN=...` 后运行 `go test -count=1 ./migrations/... ./internal/pkg/filestore/... ./internal/service/... ./internal/api/...` 与 `go test -count=1 -race ./internal/service/...` 全部通过。
- **建议提交信息**：`feat(submission): 支持基于历史提交增量更新材料与免重测继承客观分`

### 阶段 2：助教端批阅后更新派生与纯人工自动选版修复
- **改动点**：`review_progress.go`、`submission_final.go`、`review_service_test.go`、`review_flow_test.go`、`grade_export_service_test.go`（`review_service.go` 与 `grade_export_service.go` 的纯人工 `0` 分计分修复已在第 6 项阶段 1 完成）。
- **实现需求**：按 `lastReviewedAt` 返回 `post_review_update` 与 `latest_report_submission_id`；补齐自动评测切换为纯人工后的自动选版修复。
- **验收条件**：
  1. 覆盖全部时间线：未批阅（`NONE`）、批阅前已存在 `v2` 后批阅 `v1`（`NONE`）、`0004` 历史全量提交不误报、已批阅无后续提交（`NONE`）、仅改 CSV（`EVAL_ONLY`）、仅改源码（`CODE`）、改报告或全新提交（`REPORT` 指向最新报告 ID）、`REPORT + CODE + CSV` 混合变更保持 `REPORT` 优先；
  2. 链式与切版：`v1(已批) → v2(改报告) → v3(仅改CSV)` 返回 `REPORT` 指向 `v2`；再批阅 `v2` 后变为 `NONE`；再 `SetFinal` 切回 `v1` 仍为 `NONE`；
  3. 正式版保护：存在其他更高分未批阅版本时增量提交不会取代它；已批阅历史基准不会夺回另一条当前正式版；批阅后增量更新不覆盖 `is_final`、`graded_*` 与主观分/评语（若已实施第 6 项且新版本评测出超过当前生效客观分的分数，`my_final_score` 与导出成绩按新最高有效客观分重算）。**与第 6 项联合回归**：`v1` 已批阅（`20`）→ `v2` 更新 CSV 评测得 `60`（生效 `60`，来源 `v2`）→ `v3` 基于 `v2` 仅更新报告继承 `60`（生效 `60`，来源 `v3`）→ `v2` 重测降为 `0`（生效仍为 `60`，来源 `v3`）→ `v3` 重测降为 `0`（生效回落至 `20`，来源 `v1`）；全过程 `v1` 保持 `is_final` 且主观分/评语不变，学生成绩、进度与导出一致。
  4. **纯人工切换回归**：`v1` 自动评测得 30 分（未批阅）→ 解绑规则且 `auto_max_score = 0` → 基于 `v1` 提交纯人工 `v2`：`v2` 成为 `is_final`，`effective_auto_score = 0`；批阅 `v1` 时保存 `graded_auto_score = 0`、`graded_run_seq = 0`；未批阅导出 `auto_score = 0`；若 `v1` 在切换前**已批阅**，其已固化 `graded_auto_score = 30` 保持不变。
  5. `go test -count=1 ./internal/service/... ./internal/api/...` 全部通过。
- **建议提交信息**：`feat(review): 批阅进度新增批阅后更新提示并统一纯人工切换口径`

### 阶段 3：前端交互、校验脚本与文档同步
- **改动点**：`types.ts`、`submissionForm.ts`、`submissionUpdate.ts`、`judgePolling.ts`、`review.ts`、`SubmitDialog.vue`、`SubmissionList.vue`、`JudgeResultModal.vue`、`SubmissionProgress.vue`、`SubmissionReview.vue`、`verify-m3-ui.mjs`、`docs/student-guide.md`、`docs/implementation/phase-4-5.md`、`docs/optimization/m3-feedback.md`。
- **实现需求**：完成学生端与助教端全部增量更新 UI、来源展示、纯函数校验与文档同步。
- **验收条件**：
  1. **Node 24** 下 `npm --prefix web run verify:m3-ui && npm --prefix web run build` 全部通过（复用既有 112 项业务断言，若前端优化方案先实施则以更新后的基线为准，并新增 `buildSubmissionForm` 增量分支、`submissionUpdate.ts` 全函数、合并 20MB 校验、继承分全分支文案与 `postReviewBadgeView` 断言）；
  2. **学生端手工回归**：
     - 首次提交无历史时，弹窗与改造前一致；
     - 列表首次打开（`v-if` 首次挂载）、快速点击不同记录（加载期互斥）、关闭后重开、历史加载失败（错误提示+重试，不当作无历史）；
     - 「实验详情 → 提交作业」默认选中「基于历史版本更新」且基准为最近一次提交；「我的提交 → 基于此版更新」自动选中对应行，指定 `initialBaseId` 不存在时不静默换版；
     - 仅选新 PDF 提交：未改项显示「沿用」、未发 `ch_*`、提示已沿用客观分无需重测、列表与「评测明细」弹窗均显示 `沿用自 #Y`；误选文件可「清除」还原；空更新按钮禁用；
     - 基准 `QUEUED`/`TESTING` 时：列表按钮禁用、弹窗提示并带「刷新状态」；改选其他历史版本后刷新保留用户选择与已选文件；
     - 「更新凭据」勾选后复选框仍可见且可取消还原沿用；`OFFLINE → ONLINE` 强制新凭据且实际发送；`ONLINE → OFFLINE` 不发 `ch_*`；切回 `ONLINE` 不发隐藏 CSV；
     - 纯人工实验更新摘要显示「提交后由助教人工批阅」，不要求点击「开始测试」；
     - 归档实验在列表中隐藏「基于此版更新」；「我的提交」在 `1280/1366/1920px` 下不新增横向滚动；
  3. **助教端手工回归**：
     - 「批阅与成绩」列表：`REPORT` 显示 `有新报告` 警告标签、`CODE` 显示 `有新源码`、`EVAL_ONLY` 仅显示灰色 `仅更新评测材料` 文字；纯人工实验客观分显示 `0`；
     - 批阅页：同时出现新报告提示条与评测异常提示条时所有操作可达，点击「查看新报告」正常跳转；版本下拉展示简短变更摘要；批阅历史明细不误套当前 `score_inherited_from_id`；
  4. **文档同步**：`docs/student-guide.md`、`docs/implementation/phase-4-5.md`、`docs/optimization/m3-feedback.md` 同步完成；
  5. **测试机部署与灾备验收**：按 4C4G 串行构建规范更新 `backend` 与 `nginx` 确认 `0005` 自动生效；在**隔离的空数据库与空文件卷**上用 [backup_restore.sh](../../deploy/scripts/backup_restore.sh) 演练备份恢复，确认：普通文件目录项数量一致、原版与增量版的报告/源码/沿用 CSV 内容一致可读、恢复后可下载与发起重测、使用原 `CREDENTIAL_ENC_KEY` 可解密复用的 ClickHouse 凭据（同时确认目标 Alpine BusyBox `tar` 是否保留硬链接；即便恢复为独立副本，提交独立性仍成立）。
- **建议提交信息**：`feat(web): 支持增量更新提交材料与助教端批阅后更新提示`

---

## 六、验证与部署命令

```bash
# 1. 后端迁移与测试（需先在当前 shell export DB_DSN 指向真实 PostgreSQL 16 测试库）
go test -count=1 ./migrations/... ./internal/pkg/filestore/... ./internal/service/... ./internal/api/...
go test -count=1 -race ./internal/service/...
go test -count=1 ./...

# 2. 前端逻辑校验与生产构建（需 Node 24）
npm --prefix web run verify:m3-ui
npm --prefix web run build

# 3. 测试机（192.168.254.106，4C4G 无 Swap）串行构建部署，避免并行 OOM
# (cd deploy && docker compose -p deploy build backend && docker compose -p deploy build nginx && docker compose -p deploy up -d --no-build backend nginx && docker compose -p deploy ps)
```
