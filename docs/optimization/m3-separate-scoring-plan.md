# M3 轻量主客观分离计分实现方案（第 6 项）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.1（已按 Codex 评审 `01a28409` 第 3 轮修订） |
| **对应反馈** | [M3 使用反馈与优化清单](m3-feedback.md#6-主客观分分离计分已确认规则待实施) 第 6 项 |
| **基线提交** | `b9b95f6`（已完成第 1、2、4、5 项前端优化） |
| **推荐顺序** | **先于** [第 3 项增量更新提交材料方案](m3-incremental-submission-plan.md) 实施 |
| **变更范围** | **零数据库迁移、不新建表**；后端计分/查询/批阅/进度/导出（6 个核心文件）+ 前端展示与轮询（5 个核心文件）+ 测试与文档同步 |

---

## 一、目标、已确认业务规则与工程约束

### 1.1 目标
解决“已批阅正式版在重测提分或提交更高分新版本后，总评仍停留在批阅时旧客观分”以及“在线重测同版 vs 离线换 CSV 建新版行为不对称”的问题：在现有 `submissions` 单表上采用**轻量主客观分离计分**，无需拆表，**100% 复用**现有 `is_final`、调组冲突裁定（`40911`）、成员快照与个人系数机制；同时提前统一“自动评测实验切换为纯人工”后的未批阅/重评计分口径（避免批阅页预览 `0` 分而实际保存 `30` 分）。

### 1.2 已确认业务规则（不可擅自更改）
1. **职责分离（零拆表）**：
   - **主观分部分**（报告、主观分、加分、评语、成员名单快照与个人系数）：继续绑定在当前已批阅正式版（`is_final = TRUE AND reviewed_at IS NOT NULL`）上。
   - **客观分部分**（计入最终总评的客观分）：独立取 **「该组该实验截止前所有提交的最高有效客观分」** 与 **「当前正式版批阅时客观分 `graded_auto_score`」** 的较大值。
2. **总评公式**：
   - `raw_total = effective_auto_score + manual_score + bonus_score`
   - 若 `score_cap != NULL`，`group_total = min(raw_total, score_cap)`；否则 `group_total = raw_total`
   - `personal_final = max(0, round(group_total * weight + offset, 2))`
3. **跨版本取最高 & 不限触发角色**：
   - 无需助教触发重测；只要学生（截止前）或助教/管理员重测**同一提交**、或提交并评测出**另一条更高分的截止前提交**，最终总评即按最新最高有效客观分重算。
   - 允许跨版本组合（例如 `v1` 客观分 60、`v2` 客观分 20，助教选 `v2` 批阅主观分 35 → 总评按 `60 + 35 = 95` 计算）。
   - `is_final` 正式版仍受保护（已批阅或手动指定后不会被自动替换），`graded_auto_score`、`graded_run_seq`、`graded_results_snapshot` 原样保留供核对。
4. **重测覆盖与保底规则（零迁移，不新增 `best_auto_score` 列）**：
   - **重测会覆盖该版本的当前分数；最终客观分取「截止前各版当前最高分」与「正式版批阅时客观分」的较大值**（文档与页面严禁写成“重测不会降分”或“只升不降”）：
     - 保底值始终是**当前正式版自身**的 `graded_auto_score`；
     - 同版回落：若同一提交 `40（已批）→ 60（重测）→ 0（再次重测）`，因 `auto_score` 被覆盖为 `0`，回落至 `max(40, 0) = 40`；
     - 跨版回落：若 `v1 = 60`、`v2 = 20`（助教批阅 `v2`，主观 35 → 总评 `95`），随后重测 `v1` 降至 `30` 再降至 `0`，总评会依次变为 `65` → `55`（最终保留 `v2` 自身的 `graded_auto_score = 20`）。不保证保留历史最高总评或首次批阅时跨版本算出的总评。
   - 排队中（`QUEUED`）、评测中（`TESTING`）或重测 `SYSTEM_ERROR` 时，因 `submissions.auto_score` 与 `valid_run_seq` 本身保留上一次有效结果，总评不跌落。
   - **规则收紧后降分的适用范围与限制**：
     - 当旧提交与当前规则**兼容**时，可逐一重测所有相关高分版本（第 3 项落地后还须覆盖沿用高分的继承分提交），再重新保存评分；
     - 当旧提交与当前规则**不兼容**（如切换评测模式、新增必传水印或新增必传 CSV 槽位，[judge_run.go:169-206](../../internal/service/judge_run.go#L169-L206) 会返回 `40005` 拒绝重测）时，不兼容的历史有效分仍参与最高分计算，本方案**不提供**强制失效能力，也不擅自按 `test_unit_version` / 规则 ID / 水印过滤；
     - 注意 [review_service.go:135-159](../../internal/service/review_service.go#L135-L159) 重新保存评分会**按当前组员重新生成 `member_snapshot`**，若存在批后调组学生可能改变其归属，切勿将「重新保存评分」描述为“仅刷新客观分快照”。
   - **截止时间适用边界**：截止约束（`created_at < deadline`）仅作用于组最高分候选；助教手动选择历史版本并保存产生的 `graded_auto_score` 仍独立保底（若管理员事后把截止时间提前，两者可能不同）。
5. **纯人工实验统一口径（本方案阶段 1 提前落地）**：
   - 实验为纯人工（`auto_max_score == 0 && test_unit_id == NULL`）时，**不参与**全组历史 `auto_score` 取最大：
     | 状态 | 生效客观分 | 说明 |
     | --- | ---: | --- |
     | 纯人工，未批阅 | `0` | 进度与导出统一返回 `0` |
     | 自动评测批阅后切纯人工，未重新保存 | 原 `graded_auto_score` | 保留批阅时客观分快照（不再取其他版本更高分；如 `v1=60, v2=20` 批阅主观 `35`，总评从 `95 → 55`） |
     | 切纯人工后明确重新保存评分 | `0` | `graded_run_seq = 0`，`graded_results_snapshot = []`（不保留历史自动评测明细） |
   - *(注：纯人工切换后未受保护正式版的**自动选版** `RecomputeFinalSubmissionTx` 调整，连同增量提交回归测试，留在 [第 3 项方案](m3-incremental-submission-plan.md#36-自动评测切换为纯人工后的自动选版修复阶段-2) 阶段 2 完成，避免重复修改。)*
6. **批阅快照一致性与准入门槛不变**：
   - `ReviewService.Review` 保存评分时，仍向 `sub.graded_auto_score` / `graded_run_seq` / `graded_results_snapshot` 写入**当前被批阅提交 `sub` 自身**的客观分与明细（纯人工除外，按上表写 `0` / `0` / `[]`），不把其他提交的 60 写进 `v2.graded_auto_score`。
   - 非纯人工实验仍要求被批阅提交自身具备有效评测结果（`valid_run_seq != NULL`）；`40910` 乐观锁仍仅校验当前提交的 `expected_run_seq`（编辑期间若其他版本产生更高分不会触发 `40910`，保存后重新加载进度即可，不新增组级乐观锁）；`SetFinal` 切回已批阅历史版恢复该版历史快照，`Review` 重新保存会刷新快照。
7. **账目可追溯 & 批后调组归属**：
   - 最高有效客观分始终按**已批阅正式版所属小组 `reviewed.GroupID`** 查询（批后调组且裁定保留原组的学生，随原组最高客观分计算，绝不取新组）。
   - CSV/XLSX 从 13 列增至 **15 列**（新增「客观分来源提交ID」「批阅时客观分」），属于明确的文件格式变化，外部按列号读取的 Excel 模板或脚本需相应适配（前端 Blob 下载不受影响）。
   - **损坏数据失败范围**：学生查询（`MyGrades`、`GroupSubmissions`、`Submit`）先匹配 `member_snapshot` 再校验 `graded_auto_score`，隔离无关组的损坏记录；全班导出（`GradeExport`）与批阅进度（`Progress`）遇到损坏的已批阅记录（或导出中 `StudentID` 与 `UserID` 不一致）直接报错暴露，不静默降级。

### 1.3 工程约束
- **零数据库迁移**：不新增/修改任何 `migrations/*.sql` 文件。
- **不改 `RecomputeFinalSubmissionTx`、`WriteOutcome`、`RunJudge`、`SetFinal`**。
- **单次响应快照一致**：`GroupSubmissions`、`MyGrades` 与 `GradeExportService.Rows` 均使用短只读 `REPEATABLE READ` 事务，避免同一次响应混用重测前后的分数；跨 HTTP 请求允许并发评测产生短暂差异，由刷新收敛。
- **不新增 `package.json` / `tsconfig.json` 改动或运行时依赖**；新增前端纯函数放入 `web/src/utils/review.ts`（仅 `import type`，兼容 Node 24 `verify-m3-ui.mjs`）。
- **保持 `docs/m3-acceptance.md` 历史验收记录原样**。

---

## 二、改动文件总览与规模预估

### 2.1 后端（6 个核心文件 + 5 个测试文件）

| 文件路径 | 改动类型 | 阶段 | 预估行数 |
| --- | --- | --- | ---: |
| `internal/service/submission_final.go` | 新增 `experimentScoringMeta`（无 `Deadline`）、`objectiveScore`、`bestObjectiveScoresTx`、`pickBestObjective`、`effectiveObjectiveScore`、`unreviewedObjectiveScore`；更新 `reviewedGradesTx`、`finalScoresTx`、`reviewedFinalScoreTx`、`finalScoreForStudent` 与第 152–154 行过时注释 | 1 | +105 / -28 |
| `internal/service/submission_query.go` | `scoreCaps` 改为 `scoringMetasTx(db, ids)`；`submitterNames` 改为 `submitterNamesTx(db, subs)`；`GroupSubmissions` 与 `MyGrades` 包裹在短 `REPEATABLE READ READ ONLY` 事务中（全用 `tx`）；`MyGradeDTO` 新增 `auto_score` 与 `auto_source_submission_id` | 1 | +38 / -14 |
| `internal/service/submission_service.go` | 第 201 行向 `reviewedFinalScoreTx` 传入 `experimentScoringMeta` | 1 | +5 / -1 |
| `internal/service/review_service.go` | 第 152、241、271 行：纯人工实验忽略历史 `ValidRunSeq`、可批阅非在途提交，固化 `0 / 0 / []`（不拷贝历史自动评测明细） | 1 | +5 / -3 |
| `internal/service/review_progress.go` | `GroupProgressDTO` 新增 `best_auto_score`、`best_auto_submission_id`、`effective_auto_score`、`effective_auto_source_id`；`buildGroupProgress` 接收 `*model.Experiment` 并返回 `(GroupProgressDTO, error)`，复用 `unreviewedObjectiveScore` 与 `effectiveObjectiveScore` | 1 | +38 / -8 |
| `internal/service/grade_export_service.go` | `Rows` 查询 `bestObjectiveScoresTx`；`finalScoreForStudent` 返回 `nil` 时显式报错；复用 `unreviewedObjectiveScore`；`GradeRowDTO` 与 `gradeHeader` 扩至 15 列 | 1 | +35 / -10 |
| `submission_service_test.go`、`submission_pool_test.go`、`review_service_test.go`、`grade_export_service_test.go`、`internal/api/review_flow_test.go` | 适配签名，扩展 `MaxOpenConns=1` 含已批阅路径，新增跨版降分/提分、纯人工、调组、截止边界、排序一致性、并发快照与独立 15 列表头断言 | 1 | +310 / -22 |

### 2.2 前端与配套文档（5 个核心文件 + 1 个脚本 + 5 个同步文档）

| 文件路径 | 改动类型 | 阶段 | 预估行数 |
| --- | --- | --- | ---: |
| `web/src/api/types.ts` | 扩展 `MyGrade`（2 字段）与 `GroupProgress`（4 字段） | 2 | +8 / -0 |
| `web/src/utils/review.ts` | 新增 `previewGroupObjective` 与 `gradeObjectiveNote` 两个纯函数 | 2 | +42 / -0 |
| `web/src/views/SubmissionList.vue` | 更新第 179 行副标题；「我的最终成绩」卡片展示实际客观分与来源说明；改造 `load()`（先停轮询、顺序拉历史→成绩、`loadSeq`）与 `refreshMyGrades`（`gradeLoadSeq`、内部 `try/catch`、`onBeforeUnmount` 作废） | 2 | +45 / -12 |
| `web/src/views/admin/SubmissionProgress.vue` | 「客观分」列宽 `130 → 160`（总宽 `1070 → 1100px ≤ 1178px`），展示生效分、来源与 `批阅时 Y`（用 `!= null` 防空） | 2 | +20 / -5 |
| `web/src/views/admin/SubmissionReview.vue` | 第 376 行标题改为「小组总评预览」，改用 `previewGroupObjective`，补充跨版本来源或“重新保存后生效”提示 | 2 | +28 / -6 |
| `web/scripts/verify-m3-ui.mjs` | 补充 `previewGroupObjective` 与 `gradeObjectiveNote` 断言 | 2 | +55 / -0 |
| `docs/requirements.md`、`docs/system-design.md`、`docs/implementation/phase-4-5.md`、`docs/student-guide.md`、`docs/optimization/m3-feedback.md` | 同步主客观分离口径、导出 15 列、学生指南、完成状态及本方案第 6 行锚点 | 2 | +38 / -18 |

> **总规模预估**：**约 `+700～850 / -100～150` 行**（精确加总参考：核心业务 `+369 / -87`，测试与校验 `+365 / -22`，文档 `+38 / -18`，合计 `+772 / -127`）。

---

## 三、后端详细设计

### 3.1 统一计分辅助函数（`internal/service/submission_final.go`）

1. **内部结构体（合并重复结构、去除未用 `Deadline`）**：
   ```go
   // experimentScoringMeta 是折算成绩所需的实验级只读参数。
   type experimentScoringMeta struct {
       ScoreCap   *float64
       PureManual bool
   }

   type groupExpKey struct {
       ExperimentID int64
       GroupID      int64
   }

   // objectiveScore 是某次客观分及其来源提交 ID（用于表达组最高候选 `best` 或最终生效分 `effective`）。
   type objectiveScore struct {
       SubmissionID int64
       Score        float64
   }
   ```
2. **数据库批量查询（供 `reviewedGradesTx` 与 `GradeExportService.Rows` 共用）**：
   ```go
   func bestObjectiveScoresTx(db *gorm.DB, experimentIDs []int64,
       metas map[int64]experimentScoringMeta) (map[groupExpKey]objectiveScore, error)
   ```
   - 过滤掉 `metas[id].PureManual == true` 的实验 ID；若为空直接返回空 map（不发 SQL）。
   - 使用局部扫描结构接收 `auto_score`（避免 `Score` 与 `auto_score` 列名不匹配）：
     ```go
     var rows []struct {
         ExperimentID int64
         GroupID      int64
         SubmissionID int64
         AutoScore    float64
     }
     ```
   - 单条 `DISTINCT ON` 查询（不加行锁，支持 `READ ONLY` 事务；必须使用传入 `db`）：
     ```sql
     SELECT DISTINCT ON (s.experiment_id, s.group_id)
            s.experiment_id, s.group_id, s.id AS submission_id, s.auto_score
     FROM submissions s
     JOIN experiments e ON e.id = s.experiment_id
     WHERE s.experiment_id IN ?
       AND s.valid_run_seq IS NOT NULL
       AND (e.deadline IS NULL OR s.created_at < e.deadline)
     ORDER BY s.experiment_id, s.group_id,
              s.auto_score DESC, s.valid_judged_at DESC NULLS LAST, s.id DESC
     ```
   - 逐行写入 `map[groupExpKey]objectiveScore`；**调用方必须使用 `value, ok := scores[key]` 区分有效 `0` 分与不存在**。
   - *排序说明*：此处 `NULLS LAST` 与下方 Go 内存选优的非空优先一致；既有 `RecomputeFinalSubmissionTx:48` 使用 PostgreSQL 默认 `valid_judged_at DESC`（`NULLS FIRST`），仅在手工写入 `valid_run_seq != NULL && valid_judged_at == NULL` 的不完整历史行上可能与本查询不同（正常 Worker 同时写两列），本轮不改动 `RecomputeFinalSubmissionTx`。
3. **内存选优（供 `buildGroupProgress` 复用已加载提交切片，零额外 SQL）**：
   ```go
   func pickBestObjective(submissions []model.Submission, deadline *time.Time) *objectiveScore
   ```
   - 遍历 `submissions`：跳过 `sub.ValidRunSeq == nil`；若 `deadline != nil && !sub.CreatedAt.Before(*deadline)` 跳过。
   - 严格按数值优先级比较（**不在候选排序中引入 `ScoreEpsilon` 近似排序**）：`sub.AutoScore > best.Score`；相等时比较 `ValidJudgedAt`（非 `nil` 优于 `nil`，`After` 胜出）；仍相等时比较 `sub.ID > best.SubmissionID`。
4. **已批阅与未批阅的有效客观分判定（唯一事实源）**：
   ```go
   func effectiveObjectiveScore(sub *model.Submission, best *objectiveScore, pureManual bool) (objectiveScore, error) {
       if sub.GradedAutoScore == nil {
           return objectiveScore{}, fmt.Errorf("提交 %d 已批阅但缺少固化客观分 graded_auto_score", sub.ID)
       }
       out := objectiveScore{Score: *sub.GradedAutoScore, SubmissionID: sub.ID}
       // 容差仅用于生效分与批阅快照的边界比较：同分保留被批阅提交作为来源，避免无意义的来源漂移。
       if !pureManual && best != nil && best.Score > out.Score+judge.ScoreEpsilon {
           out.Score = best.Score
           out.SubmissionID = best.SubmissionID
       }
       return out, nil
   }

   // unreviewedObjectiveScore 计算未批阅正式版的展示客观分与来源（进度与导出共用）。
   func unreviewedObjectiveScore(final *model.Submission, best *objectiveScore, pureManual bool) *objectiveScore {
       if final == nil {
           return nil
       }
       if pureManual {
           return &objectiveScore{Score: 0, SubmissionID: final.ID}
       }
       if final.ValidRunSeq == nil {
           return nil
       }
       out := objectiveScore{Score: final.AutoScore, SubmissionID: final.ID}
       if best != nil && best.Score > out.Score+judge.ScoreEpsilon {
           out.Score = best.Score
           out.SubmissionID = best.SubmissionID
       }
       return &out
   }
   ```
5. **更新 `finalScoreForStudent` 与 `reviewedGradesTx` / `finalScoresTx` / `reviewedFinalScoreTx`**：
   - `studentGrade` 新增 `Objective objectiveScore`。
   - 同步更新 `submission_final.go:152-154` 注释（去除「重测不得改变已批阅成绩」的过时表述）。
   - `finalScoreForStudent` 签名改为：
     ```go
     func finalScoreForStudent(sub *model.Submission, userID int64,
         best *objectiveScore, pureManual bool, scoreCap *float64) (*float64, *objectiveScore, error)
     ```
     - **保持先查 `sub.ReviewedAt == nil` 与 `member == nil`（返回 `nil, nil, nil`），再调用 `effectiveObjectiveScore`**。
     - 校验 `sub.ManualScore == nil` 返回错误。
     - `raw := obj.Score + *sub.ManualScore + sub.BonusScore`，封顶与 `round((raw*member.Weight+member.Offset)*100)/100` 及 `< 0` 截断保持不变，返回 `&score, &obj, nil`。
   - `reviewedGradesTx(db *gorm.DB, experimentIDs []int64, userID int64, metas map[int64]experimentScoringMeta) (map[int64]studentGrade, error)`：
     - 先查 `finals`；若 `len(finals) == 0` 直接返回空 map。
     - 仅收集 `finals` 中 `member_snapshot` 命中 `userID` 且 `!metas[sub.ExperimentID].PureManual` 的去重实验 ID，调 `bestObjectiveScoresTx`。
     - 逐条以 **`groupExpKey{ExperimentID: sub.ExperimentID, GroupID: sub.GroupID}`** 取 `best, ok`，传 `bestPtr` 调 `finalScoreForStudent`。
   - `finalScoresTx` 与 `reviewedFinalScoreTx` 同步把 `scoreCaps` / `scoreCap` 替换为 `metas` / `meta experimentScoringMeta`。

### 3.2 查询、提交与批阅服务同步
1. **`internal/service/submission_query.go`**：
   - 将 `scoreCaps`（第 164 行）改为 `scoringMetasTx(db *gorm.DB, ids []int64) (map[int64]experimentScoringMeta, error)`，查询 `id, score_cap, auto_max_score, test_unit_id` 并填充 `PureManual: isPureManualExperiment(&experiments[i])`。
   - 将 `submitterNames`（第 127 行）改为 `submitterNamesTx(db *gorm.DB, submissions []model.Submission)`，确保不直接访问 `s.db`。
   - **`GroupSubmissions`（第 46–87 行）与 `MyGrades`（第 224–276 行）**：包裹在短只读 `&sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}` 事务中，事务内**全部查询必须使用 `tx`**（杜绝同一次响应中历史分与最终分、或正式版与最高分的读撕裂）。
   - `MyGradeDTO`（第 208–220 行）保留 `graded_auto_score`，新增：
     ```go
     AutoScore              *float64 `json:"auto_score"`
     AutoSourceSubmissionID *int64   `json:"auto_source_submission_id"`
     ```
     在 `MyGrades` 中由 `grade.Objective.Score` 与 `grade.Objective.SubmissionID` 填充。
2. **`internal/service/submission_service.go:201`**：
   - 构造 `meta := experimentScoringMeta{ScoreCap: locked.ScoreCap, PureManual: isPureManualExperiment(&locked)}` 传给 `reviewedFinalScoreTx`（复用事务 `tx`，`MaxOpenConns = 1` 下安全）。
3. **`internal/service/review_service.go:152, 241, 271`（提前落地纯人工计分统一）**：
   - 第 241 行 `checkReviewableState`：`if isPureManualExperiment(exp) && sub.TestStatus == model.TestStatusNotTested` → `if isPureManualExperiment(exp)`（`QUEUED`/`TESTING` 已在第 238 行拦截）。
   - 第 271 行 `gradedObjective`：`if isPureManualExperiment(exp) && sub.ValidRunSeq == nil` → `if isPureManualExperiment(exp)`（固定返回 `0, 0`）。
   - 第 152 行 `Review`：`gradedResults := sub.ValidationResults`；若 `isPureManualExperiment(exp)` 置 `gradedResults = []judge.CheckResultItem{}`，避免把历史自动评测明细作为本次纯人工评分明细固化。

### 3.3 批阅进度同步（`internal/service/review_progress.go`）
1. `GroupProgressDTO`（第 27–38 行）新增 4 个可空字段：
   ```go
   BestAutoScore         *float64 `json:"best_auto_score"`
   BestAutoSubmissionID  *int64   `json:"best_auto_submission_id"`
   EffectiveAutoScore    *float64 `json:"effective_auto_score"`
   EffectiveAutoSourceID *int64   `json:"effective_auto_source_id"`
   ```
2. `buildGroupProgress` 签名改为接收 `exp *model.Experiment` 并返回 `(GroupProgressDTO, error)`：
   - `pureManual := isPureManualExperiment(exp)`；
   - `var best *objectiveScore`；若 `!pureManual`，`best = pickBestObjective(submissions, exp.Deadline)`，非空时填充 `BestAutoScore` 与 `BestAutoSubmissionID`；
   - 当 `final != nil` 时：
     - `final.ReviewedAt != nil`：调 `effectiveObjectiveScore(final, best, pureManual)`（出错向上返回，不静默降级）；
     - `final.ReviewedAt == nil`：调 `unreviewedObjectiveScore(final, best, pureManual)`（纯人工返回 `0`；未测返回 `nil`，前端仍可通过 `best_auto_score` 提示组最高候选）。

### 3.4 成绩导出同步（`internal/service/grade_export_service.go`）
1. `GradeRowDTO`（第 38–52 行）保留 `AutoScore`，新增 `AutoSourceSubmissionID *int64`（`json:"auto_source_submission_id"`）与 `GradedAutoScore *float64`（`json:"graded_auto_score"`）。
2. `Rows`（第 97–105 行）：在现有 `REPEATABLE READ READ ONLY` 事务内调用 `bestObjectiveScoresTx(tx, []int64{exp.ID}, metas)`，传入 `buildGradeRows`。
3. `buildGradeRows`：
   - **已批阅分支（第 185–210 行）**：取 `bestPtr`（按 `groupExpKey{exp.ID, reviewed.GroupID}`），调 `score, obj, err := finalScoreForStudent(reviewed, user.ID, bestPtr, pureManual, exp.ScoreCap)`；若 `err != nil` 返回；**若 `score == nil || obj == nil`（`member_snapshot` 中 `StudentID` 与 `UserID` 不一致的数据异常）显式返回 `fmt.Errorf(...)`，严禁空指针解引用**；赋值 `row.AutoScore = &obj.Score`、`row.AutoSourceSubmissionID = &obj.SubmissionID`、`row.GradedAutoScore = reviewed.GradedAutoScore`、`row.FinalScore = score`。
   - **未批阅分支（第 221–242 行）**：
     - 保持原有 `Status` 判定（纯人工 `未批阅`；`ValidRunSeq == nil && SYSTEM_ERROR` `系统异常`；`ValidRunSeq == nil` `未测试`；其余 `未批阅`）；
     - 调用 `obj := unreviewedObjectiveScore(final, bestPtr, pureManual)`：非空时赋值 `row.AutoScore = &obj.Score`、`row.AutoSourceSubmissionID = &obj.SubmissionID`；空时两列均为 `nil`；`GradedAutoScore` 恒为 `nil`。
4. **CSV / XLSX 列头（第 269–283 行，13 列 → 15 列）**：
   ```go
   var gradeHeader = []string{
       "学号", "姓名", "状态", "小组号", "小组名", "提交ID",
       "客观分", "客观分来源提交ID", "批阅时客观分",
       "主观分", "加分", "个人权重", "个人加减分", "个人最终成绩", "评语",
   }
   ```
   `gradeRowValues` 同步在 `formatOptionalScore(row.AutoScore)` 后插入 `formatOptionalInt64(row.AutoSourceSubmissionID)` 与 `formatOptionalScore(row.GradedAutoScore)`。

---

## 四、前端详细设计（基于 `b9b95f6`）

### 4.1 类型与纯函数
1. **`web/src/api/types.ts`**：
   - `MyGrade`（第 368–380 行）新增 `auto_score: number | null`、`auto_source_submission_id: number | null`。
   - `GroupProgress`（第 411–422 行）新增 `best_auto_score: number | null`、`best_auto_submission_id: number | null`、`effective_auto_score: number | null`、`effective_auto_source_id: number | null`。
2. **`web/src/utils/review.ts`**（仅 `import type`，兼容 Node 24）：
   ```ts
   const SCORE_EPSILON = 1e-6

   /** 预览在批阅页保存当前版本后实际计入小组总评的客观分及其来源。 */
   export function previewGroupObjective(
     currentObjective: number | null,
     currentId: number,
     bestScore: number | null,
     bestSourceId: number | null,
     pureManual: boolean,
   ): { score: number | null; sourceId: number | null } {
     if (currentObjective === null) return { score: null, sourceId: null }
     if (pureManual) return { score: 0, sourceId: currentId }
     if (bestScore !== null && bestSourceId !== null && bestScore > currentObjective + SCORE_EPSILON) {
       return { score: bestScore, sourceId: bestSourceId }
     }
     return { score: currentObjective, sourceId: currentId }
   }

   /** 生成学生「我的最终成绩」卡片中客观分的补充来源说明；无差异时返回空串。 */
   export function gradeObjectiveNote(grade: {
     submission_id: number
     auto_score: number | null
     auto_source_submission_id: number | null
     graded_auto_score: number | null
   }): string {
     if (grade.auto_score === null || grade.graded_auto_score === null) return ''
     const sameScore = Math.abs(grade.auto_score - grade.graded_auto_score) <= SCORE_EPSILON
     const sameSource =
       grade.auto_source_submission_id === null || grade.auto_source_submission_id === grade.submission_id
     if (sameScore && sameSource) return ''
     if (!sameSource) return `来自 #${grade.auto_source_submission_id}，批阅时 ${grade.graded_auto_score}`
     return `批阅时 ${grade.graded_auto_score}`
   }
   ```

### 4.2 页面改动
1. **`web/src/views/SubmissionList.vue`**：
   - 第 179 行副标题改为：
     `客观分取截止前各版最高分，重测会更新对应版本分数。`
   - 第 210 行「我的最终成绩」卡片：客观分展示 `grade.auto_score ?? grade.graded_auto_score ?? '-'`；若 `gradeObjectiveNote(grade)` 非空，紧跟显示 `（${gradeObjectiveNote(grade)}）`。
   - **修复加载与轮询竞态（第 65–99 行）**（解决快速评测完成、`Promise.all` 反向读取、筛选切换乱序及 `usePolling.ts:83` 未 `await onData` 导致异常未捕获）：
     1. 维护 `let loadSeq = 0` 与 `let gradeLoadSeq = 0`。
     2. `load()` 开始时先调用 `polling.stop()`，同时递增 `loadSeq` 与 `gradeLoadSeq`，捕获 `const seq = loadSeq` 与 `const filter = experimentFilter.value`。
     3. **先** `await Promise.all([listGroupSubmissions(filter ?? undefined), experiments.value.length ? Promise.resolve(experiments.value) : listExperiments()])`；若 `seq !== loadSeq` 立即返回。
     4. **再** `await listMyGrades(filter ?? undefined)`；若 `seq !== loadSeq` 立即返回。
     5. 仅当 `seq === loadSeq` 时更新 `submissions`、`experiments`、`myGrades`，并调用 `polling.resume(history)`；`catch` 与 `finally` 中的 `loading.value = false` 均仅在 `seq === loadSeq` 时执行。
     6. 新增 `async function refreshMyGrades(filter: number | null)`：递增 `gradeLoadSeq` 并捕获 `gSeq`，内部完整 `try/catch`（非 `isForbiddenHandled` 时 `ElMessage.error`），仅当 `gSeq === gradeLoadSeq && experimentFilter.value === filter` 时更新 `myGrades.value`。
     7. `polling.onData(records)` 中，当 `finished.length > 0` 时调用 `void refreshMyGrades(experimentFilter.value)`（并在弹窗打开对应提交时继续 `void modal.value?.reload()`）。
     8. 在 `onBeforeUnmount()` 中同时递增 `loadSeq` 与 `gradeLoadSeq`，作废所有在途请求（继续复用 `usePolling` 自带销毁）。
2. **`web/src/views/admin/SubmissionProgress.vue`**：
   - 第 165 行「客观分」列宽由 `width="130"` 调整为 `width="160"`（整表最小总宽 `1070 → 1100px ≤ 1178px`；后续第 3 项批阅状态列 `120 → 148` 后为 `1128px ≤ 1178px`）。
   - `objectiveText(group)`（第 84–89 行）：无 `final` 返回 `'—'`；`group.effective_auto_score !== null` 返回 `` `${group.effective_auto_score}` ``；否则返回 `'未测'`。
   - 列内副文案（第 168–170 行，**务必防 `final_submission === null`**）：
     - `v-if="row.effective_auto_score !== null && row.final_submission && row.effective_auto_source_id !== null && row.effective_auto_source_id !== row.final_submission.id"` → `来自 #${row.effective_auto_source_id}`；
     - `v-if="row.effective_auto_score === null && row.best_auto_score !== null && row.best_auto_submission_id !== null"` → `最高 ${row.best_auto_score}（#${row.best_auto_submission_id}）`；
     - **`v-if="row.final_submission?.graded_auto_score != null"`**（严禁写 `!== null`，否则 `final_submission === null` 时 `undefined !== null` 为 `true` 会触发空对象访问报错！）→ `批阅时 ${row.final_submission.graded_auto_score}`。
3. **`web/src/views/admin/SubmissionReview.vue`**：
   - 新增 `previewObjective = computed(() => previewGroupObjective(scoreView.value?.objective ?? null, currentId.value, currentGroup.value?.best_auto_score ?? null, currentGroup.value?.best_auto_submission_id ?? null, Boolean(progress.value?.pure_manual)))`。
   - `groupTotal`（第 84–93 行）改为基于 `previewObjective.value.score` 计算。
   - 第 376 行标题改为 **「小组总评预览」**（明确展示本次保存后的计算结果）；副文案：
     - `previewObjective.value.sourceId !== null && previewObjective.value.sourceId !== currentId.value` → `按 #${previewObjective.value.sourceId} 最高客观分 ${previewObjective.value.score} 计算`；
     - `current?.is_final && current?.reviewed_at && currentGroup && currentGroup.effective_auto_score !== null && previewObjective.value.score !== null && Math.abs(currentGroup.effective_auto_score - previewObjective.value.score) > 1e-6` → `重新保存后生效；当前已生效客观分 ${currentGroup.effective_auto_score}`；
     - 保留原有 `封顶 ${progress?.score_cap}` 提示。

### 4.3 配套文档同步（阶段 2）
- `docs/requirements.md:124-125, 261-262`：补充主客观分离计分口径（重测覆盖该版、不低于正式版批阅时客观分）、导出列变化与用例 UC-06 描述。
- `docs/system-design.md:159-167`：同步 `group_total` 公式、`graded_auto_score` 保底/核对快照、个人分非负截断与导出说明。
- `docs/implementation/phase-4-5.md:359, 378, 380-387, 398, 423, 427`：同步 `GroupProgressDTO` / `MyGradeDTO`、批量查询、未批阅分支、导出 15 列与一致性规则。
- `docs/student-guide.md:112-121`：同步“重测会覆盖该版分数、已批阅正式版至少保留批阅时客观分”（含同版 `40→60→0` 回落 40、跨版 `95→65→55` 回落 55）说明。
- `docs/optimization/m3-feedback.md`：更新第 3 行状态与第 6 项标题为「已实施」（**同时同步修正本方案第 6 行指向该标题的 Markdown 锚点**）。

---

## 五、分阶段实施规划与验收标准

分 **2 个独立提交** 依次完成：

### 阶段 1：后端轻量主客观分离计分、纯人工统一、进度与导出
- **改动点**：`submission_final.go`、`submission_query.go`、`submission_service.go`、`review_service.go`、`review_progress.go`、`grade_export_service.go` 及 5 个测试文件。
- **既有测试注意**：
  - [submission_service_test.go:136-146](../../internal/service/submission_service_test.go#L136-L146) 现有离线夹具客观满分为 30，无法直接跑出 50/60/90，新测试需使用独立规则夹具或直接通过数据库构造计分数据；
  - [submission_service_test.go:555-609](../../internal/service/submission_service_test.go#L555-L609) 共 7 处 `finalScoreForStudent` 调用须适配新签名，`zeroSub` 传 `best == nil`；
  - [review_service_test.go:169-238](../../internal/service/review_service_test.go#L169-L238) 的 `30 → 10` 仍应得到 34，保留断言并缩小测试注释适用范围；
  - [grade_export_service_test.go:300-309](../../internal/service/grade_export_service_test.go#L300-L309) 用 `gradeRowValues` 生成期望值，**必须新增独立表头数组与关键单元格断言**（防两列同漏或顺序错）。
- **验收条件**：
  1. **单测（`TestFinalScoreForStudentFormula`）**：`best == nil`、`best < graded`、`best == graded`（含 `ScoreEpsilon` 内抖动，来源仍为 `sub.ID`）、`best > graded`、`pureManual == true`（忽略更高 `best`）、缺 `graded_auto_score` / `manual_score` 报错、`zeroSub` 均通过。
  2. **同版提分 / 降分 / 回落与重评**：`30 → 50 → 0`（总评 `34 → 50 → 34`，`graded_auto_score` 保持 `30`）；`30 → 10` 保持 `34`；助教在 `v1`（当前 10）重新保存评分后 `graded_auto_score` 变为 `10` 且总评下降。
  3. **跨版本取最高 & 跨版本降分 & 存量历史生效**：`v1=60, v2=20`（批阅 `v2` 主观 35 → `95`，`v2.graded_auto_score = 20` 不篡改）→ 重测 `v1` 降至 `30` 再降至 `0` → 总评依次 **`95 → 65 → 55`**；`v2`（60）在途或 `SYSTEM_ERROR` 时保留 `60`；存量已批阅记录（正式版 `graded_auto_score=40`、另存截止前提交 `60`、主观 `30`，无新操作，且不按实验状态/升级时间过滤）直接算出 `90`。
  4. **纯人工切换**：未批阅返回 `0`（进度与导出）；切换前已批阅 `30`（单版）保持 `30`；跨版场景 `v1=60, v2=20`（批阅 `v2` 主观 `35`，原总评 `95`）切纯人工后未重新保存回落至 `55`（保留 `v2.graded_auto_score = 20`），重新保存评分后写入 `graded_auto_score = 0`、`graded_run_seq = 0`、`graded_results_snapshot = []`（总评变为 `35`）。
  5. **未批阅手动指定 & 选优一致性**：手动指定低分版时进度与导出采用一致的候选分及来源；手动指定未测版时生效分为 `nil`、进度仍显示 `best_auto_score`；同分/同时间/空 `valid_judged_at` 下 SQL 与 `pickBestObjective` 返回相同 ID；`created_at == deadline` 被排除，截止前提交且截止后完成评测被纳入，`deadline == NULL` 被纳入。
  6. **调组、损坏隔离、连接池与并发**：批后调组学生按原组 `reviewed.GroupID` 取最高分；无关组缺 `graded_auto_score` 不阻断当前学生查询；导出中 `StudentID`/`UserID` 不一致显式报错；扩展 [submission_pool_test.go:132-179](../../internal/service/submission_pool_test.go#L132-L179) 加入已批阅正式版，验证 `MaxOpenConns = 1` 下 `Submit` 实际执行 `bestObjectiveScoresTx` 无死锁；并发 Worker 写回与 `GroupSubmissions` / `MyGrades` 查询时，单次响应内部不混用不同时间点的成绩。
  7. **按字段语义核对多端一致**：
     - 已批阅学生的 `MyGrades.final_score`、可用的 `GroupSubmissions.my_final_score`、`Submit.my_final_score` 与 CSV/XLSX 导出最终分一致；
     - `MyGrades`、所属小组 `Progress` 与导出的生效客观分、来源提交 ID 及批阅时客观分一致；
     - `GroupSubmissions`（`SubmissionDTO.auto_score`）保持每条提交**自身**实时分（不新增生效分字段）；
     - 未批阅学生 `MyGrades` 无记录，`my_final_score` 为空，导出与进度按对应状态核对；
     - CSV（UTF-8 BOM）与 XLSX 独立断言全部 15 列名、顺序、新列值及空值。
  8. `go test -count=1 ./internal/service/... ./internal/api/...` 与 `go test -count=1 -race ./internal/service/...` 通过。
- **建议提交信息**：`feat(grade): 实现轻量主客观分离计分并同步导出与学生成绩接口`

### 阶段 2：前端展示同步、轮询刷新与文档更新
- **改动点**：`types.ts`、`review.ts`、`SubmissionList.vue`、`SubmissionProgress.vue`、`SubmissionReview.vue`、`verify-m3-ui.mjs` 及 5 份同步文档。
- **验收条件**：
  1. **Node 24** 下 `npm --prefix web run verify:m3-ui && npm --prefix web run build`、`git diff --check`、`git diff --cached --check` 通过；
  2. **学生端**：副标题准确；同版提分、跨版提分、跨版降分、有效 0 分展示正确；**快速评测完成**（`load()` 期间已完成）、轮询完成后成绩卡均无需 F5 自动更新；连续切换筛选、旧轮询返回、组件卸载及 `myGrades` 刷新失败均无乱序覆盖或未捕获 Promise 异常；
  3. **助教端**：`1280×720`、`1366×768`、`1920×1080` 下进度表总宽 `1100px ≤ 1178px`，未提交小组正常渲染无空对象报错，手动指定未测版显示 `未测` + `最高 X（#Y）`；批阅页标题为「小组总评预览」，已批阅版本重新保存前后预览差异准确，纯人工切换后预览、实际保存与导出一致；
  4. **文档同步**：4.3 所列 5 份文档及本方案第 6 行锚点已同步，`docs/m3-acceptance.md` 未被修改。
- **建议提交信息**：`feat(web): 同步主客观分离计分展示与客观分来源说明`

---

## 六、验证命令

```bash
# 1. 后端测试（需先在当前 shell export DB_DSN，指向允许创建/删除隔离 schema 的 PostgreSQL 16 测试库）
go test -count=1 ./internal/service/... ./internal/api/...
go test -count=1 -race ./internal/service/...

# 2. 前端逻辑校验、构建与格式检查（需 Node 24）
npm --prefix web run verify:m3-ui
npm --prefix web run build
git diff --check
git diff --cached --check
```
