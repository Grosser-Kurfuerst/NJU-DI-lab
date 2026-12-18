# 阶段四、五详细实现方案（M3：连接预检、双模自动评测、在线批阅与成绩导出）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.3（依据二轮数据库复现与评审修订评测终态、重测保分、切版冲突与数值类型语义） |
| **所属里程碑** | M3（合并实施系统设计中的阶段四 + 阶段五，按方案 B 推进） |
| **交付状态** | 已验收，交付版本 `da9bf10`。实测结果及与原方案的差异见 [M3 验收与交付记录](../m3-acceptance.md)。 |
| **后续优化** | 第 1、2、4、5 项前端体验优化、第 6 项轻量主客观分离计分与第 3 项增量更新提交材料已按对应优化方案实施，见 [M3 使用反馈与优化清单](../optimization/m3-feedback.md)。 |
| **设计依据** | [需求文档（v1.2）](../requirements.md) · [系统设计文档（v2.3）](../system-design.md) · [阶段一、二实现方案（v1.2）](phase-1-2.md) · [阶段三实现方案（v1.3）](phase-3.md) |
| **适用范围** | 编码前可直接据以开发规则管理、ClickHouse 同步预检、双模提交与 DB 事实队列评测引擎、全宽 PDF 批阅、名册基准成绩导出与生产部署交付 |

---

## 一、实施范围、跨阶段衔接与实施差异说明

### 1.1 本里程碑覆盖需求
- **阶段四**：`FR-05.1`、`FR-05.2`、`FR-06.1`、`FR-06.2`、`FR-06.3`、`FR-06.4`、`FR-02.2`（提交自动锁组）；约束与非功能：`C-02`（零外部队列）、`C-04`（在线/离线双模同满分）、`NFR-01`（预检整次 ≤ 3s；10 组并发下纯执行 ≤ 5s、P95 端到端 ≤ 15s）、`NFR-02`（固定端口防 SSRF、`readonly=1`、凭据加密、文件归属校验）、`NFR-03`（重启恢复、单 SQL 隔离、15s 执行硬预算独立写回终态）、`NFR-04`（`CheckStrategy` 插件化）。
- **阶段五**：`FR-07.1`、`FR-07.2`、`FR-07.3`；约束与非功能：`C-06`（默认统一总分 + 个人系数预留）、`NFR-02`（报告/源码下载鉴权）、`NFR-04`（零迁表扩展）、`NFR-05`（生产 Compose 一键部署与配套备份恢复验证）。

### 1.2 与 M1/M2 的代码衔接点与明确差异说明
1. 补齐阶段二延后的 `experiments.test_unit_id -> test_units(id)` 外键约束；
2. 注入真实 `SubmissionChecker.HasSubmissionsTx(tx, experimentID)` 到 `ExperimentService`，且**实验提交与删除共用先锁 `experiments` 行（`FOR UPDATE`）的顺序**，严格保证“先有提交就归档、先删除就拒交”；
3. 注入真实 `SubmissionGroupProtector` 与 M2 的 `EnvGroupProtector` 组合成并集保护器，在调用方已持组锁的事务内共同保护历史组；
4. 预检与在线探针唯一调用 M2 的 `envprovider.ResolveClickHouseEndpoint(ctx, groupID)`；
5. **与 `docs/system-design.md` 的两处精细实施演进（不改动 `system-design.md`，在此明示）**：
   - **ClickHouse 客户端**：原概要提及 `clickhouse-go/v2`，实施阶段统一选用**基于 Go 标准库 `net/http` 的受控 ClickHouse HTTP `JSONEachRow` 客户端**，理由：固定走锁定 HTTP 端口 `base+1`，可精确控制 `Proxy: nil`、禁重定向、`io.LimitReader` 响应字节硬上限与 3s 总预算，零第三方驱动隐式连接池行为；
   - **报告/源码下载路由**：原概要列为 `/api/admin/submissions/:id/{report,code}`，实施阶段统一收口为受控共享端点 **`GET /api/submissions/:id/{report,code}`**（后端按“本组成员或 `TA`/`ADMIN`”鉴权，非本组学生返回 `403`），学生回看与助教批阅共用同一路径。

---

## 二、新增依赖与工程目录增量清单

### 2.1 新增 Go 依赖
- `modernc.org/sqlite`（纯 Go 无 CGO 内存 SQLite 驱动）
- Go 标准库 `net/http`、`net/url`（受控 ClickHouse HTTP 客户端）
- 复用 M1 已引入的 `github.com/xuri/excelize/v2`（导出 `.xlsx` 成绩单）与 M2 的 `internal/pkg/crypto/aesgcm.go`

### 2.2 新增/改动文件清单

```txt
njudilab/
├── cmd/server/main.go                       # 接线：注入真实 SubmissionChecker、并集 GroupProtector、WorkerPool 与优雅停机顺序
├── migrations/
│   ├── 0004_phase4_5_judge_and_review.sql   # test_units, test_unit_snapshots, submissions + 复合 FK + experiments FK
│   └── 0005_incremental_submissions.sql     # submissions 增量更新 3 列与 4 条 CHECK 约束
├── internal/
│   ├── config/config.go                     # 新增 JUDGE_WORKERS（默认 6，校验 1~32）
│   ├── pkg/
│   │   ├── response/response.go             # 新增错误码 40005 / 40303 / 40909 / 40910 / 40911 / 42901
│   │   └── filestore/filestore.go           # 新增 PublishSubmissionFile / CleanupSubmission / SweepOrphanTemp
│   ├── model/judge.go                       # TestUnit, TestUnitSnapshot, Submission 实体（显式 TableName()）
│   ├── judge/
│   │   ├── types.go                         # CheckRule, Assertion, CheckResultItem, JudgeSummary DTO
│   │   ├── assertion.go                     # AssertionEvaluator (eq/range/not_empty/set_equals, NULL/精度语义)
│   │   ├── ch_http_client.go                # 受控 ClickHouse HTTP 客户端（POST SQL、URL 编码、4MB 上限、readonly=1）
│   │   ├── ch_ping.go                       # 同步预检（整次 3s 预算 + 同组 3s 限流）
│   │   ├── strategy_watermark.go            # WatermarkStrategy（读入队固化的 watermark_snapshot，不泄原文）
│   │   ├── strategy_ch_probe.go             # ClickHouseProbeStrategy（在线只读 SQL）
│   │   ├── strategy_csv_sqlite.go           # OfflineCsvStrategy（每任务独立 sql.DB :memory: 流式参数化导入）
│   │   ├── runner.go                        # JudgeRunner（区分停机取消与 15s 超时、独立写回与重试）
│   │   └── worker_pool.go                   # 启动恢复 TESTING + SKIP LOCKED 循环领取 + 60s 孤儿重置（递增 run_seq）
│   ├── service/
│   │   ├── experiment_service.go            # Update 补齐锁序与规则兼容性复核；Get 附带脱敏 submission_spec
│   │   ├── testunit_service.go              # TestUnit CRUD、同构校验、不可变快照落库与已绑实验复核
│   │   ├── submission_service.go            # SubmissionService 定义、提交事务编排（锁序、归属/截止复核）与残留清扫
│   │   ├── submission_upload.go             # 提交规格、上传检查（CSV 一次解析）、凭据加密与文件发布
│   │   ├── submission_query.go              # 提交详情/历史查询、DTO 转换与个人成绩读取
│   │   ├── submission_final.go              # 统一 RecomputeFinalSubmissionTx、正式版选取与成绩折算
│   │   ├── submission_group_protector.go    # 提交历史保护器与并集保护器（M3 保护小组不被解锁/解散）
│   │   ├── review_service.go                # 全量小组进度、set-final、带 run_seq+终态批阅、conflict_resolutions
│   │   └── grade_export_service.go          # REPEATABLE READ 事务内 course_roster 左连接导出与双归属复核
│   └── api/
│       ├── router.go                        # 装配新增 15 个 M3 端点及对应 RBAC 中间件
│       ├── judge_handler.go                 # 预检、双模提交、触发评测、查询结果与共享报告/源码下载
│       ├── admin_testunit_handler.go        # /api/admin/test-units/* 与规则绑定
│       └── admin_review_handler.go          # /api/admin/experiments/:id/{submissions,export-grades} 与批阅接口
├── web/src/
│   ├── router/index.ts                      # 新增 /submissions、/admin/test-units、/admin/experiments/:id/submissions、/admin/submissions/:id/review
│   ├── layouts/MainLayout.vue               # 新增学生「我的提交」与管理员「评测规则」导航；支持 meta.fullWidth 放开 1240px 限制
│   ├── api/{submission.ts,review.ts}
│   ├── composables/usePolling.ts            # TESTING 1s / QUEUED 3s 自动轮询，组件卸载自动清理
│   ├── components/
│   │   ├── ChPingButton.vue                 # 预检按钮（同时挂入 MyEnv.vue 与 SubmitDialog.vue，共享凭据与 DTO）
│   │   ├── SubmitDialog.vue                 # 从实验详情 submission_spec 动态渲染在线/离线槽位、上限与导表命令
│   │   ├── JudgeResultModal.vue             # 客观总分、通过/失败统计、仅看失败项筛选与逐项诊断
│   │   └── TestUnitEditor.vue               # JSON 规则编辑器与格式校验
│   └── views/
│       ├── MyEnv.vue                        # 托管 RUNNING 或静态模式下挂载 ChPingButton.vue
│       ├── ExperimentList.vue               # 对 TA/ADMIN 增加「批阅与成绩」入口，直达 SubmissionProgress
│       ├── ExperimentDetail.vue             # 学生侧挂「提交作业 / 查看本组提交」；TA/ADMIN 挂「批阅与成绩」入口
│       ├── SubmissionList.vue               # 本组提交历史、正式版徽章、个人最终成绩展示、开始测试/重测
│       └── admin/
│           ├── ExperimentManage.vue         # 增加「绑定规则」与「批阅与成绩」操作入口
│           ├── TestUnitManage.vue           # 评测规则管理页（承载 TestUnitEditor.vue）
│           ├── SubmissionProgress.vue       # 全量小组进度总览（独立展示最新提交时间与正式版时间）+ 导出
│           └── SubmissionReview.vue         # 桌面端左侧 PdfViewer(pdfUrl) + 右侧常驻批阅栏（独立滚动，窄屏回退上下堆叠；含冲突归属裁定弹窗）
└── deploy/
    ├── docker-compose.yml                   # 补充 JUDGE_WORKERS，将 postgres 端口收紧为 ${POSTGRES_BIND_ADDR:-127.0.0.1}:5432:5432
    └── scripts/backup_restore.sh            # 对齐生产 /opt/njudilab/deploy 与 -p deploy 约定的 PG + /data/files 配套备份恢复脚本
```

---

## 三、数据库迁移（`migrations/0004_phase4_5_judge_and_review.sql`）

```sql
CREATE TABLE test_units (
    id                      BIGSERIAL PRIMARY KEY,
    version                 INT NOT NULL DEFAULT 1 CHECK (version >= 1),
    description             TEXT NOT NULL DEFAULT '',
    expected_tables         JSONB NOT NULL DEFAULT '[]'::jsonb,
    watermark_rule          JSONB NOT NULL DEFAULT '{}'::jsonb,
    online_rules            JSONB NOT NULL DEFAULT '[]'::jsonb,
    offline_slots_and_rules JSONB NOT NULL DEFAULT '{}'::jsonb,
    export_script_hint      TEXT NOT NULL DEFAULT '',
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 不可变规则快照：入队即绑定 (test_unit_id, test_unit_version)，重启恢复前后规则严格一致
CREATE TABLE test_unit_snapshots (
    id           BIGSERIAL PRIMARY KEY,
    test_unit_id BIGINT NOT NULL REFERENCES test_units(id) ON DELETE CASCADE,
    version      INT NOT NULL CHECK (version >= 1),
    payload      JSONB NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (test_unit_id, version)
);

-- 补齐阶段二延后的外键约束（M1 保证 test_unit_id 恒为 NULL，从带数据 0002 升级零冲突）
ALTER TABLE experiments
    ADD CONSTRAINT fk_experiments_test_unit
    FOREIGN KEY (test_unit_id) REFERENCES test_units(id) ON DELETE RESTRICT;

CREATE TABLE submissions (
    id                      BIGSERIAL PRIMARY KEY,
    experiment_id           BIGINT NOT NULL REFERENCES experiments(id) ON DELETE RESTRICT,
    group_id                BIGINT NOT NULL REFERENCES lab_groups(id) ON DELETE RESTRICT,
    submitter_id            BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    used_eval_mode          VARCHAR(16) NOT NULL CHECK (used_eval_mode IN ('ONLINE', 'OFFLINE')),
    is_final                BOOLEAN NOT NULL DEFAULT FALSE,
    final_manual_selected   BOOLEAN NOT NULL DEFAULT FALSE,
    report_path             VARCHAR(255) NOT NULL DEFAULT '',
    report_filename         VARCHAR(255) NOT NULL DEFAULT '',
    code_path               VARCHAR(255) NOT NULL DEFAULT '',
    code_filename           VARCHAR(255) NOT NULL DEFAULT '',
    watermark_path          VARCHAR(255) NOT NULL DEFAULT '',
    offline_files           JSONB NOT NULL DEFAULT '{}'::jsonb,       -- { slot_key: { path, filename, size } }
    ch_auth_params_enc      TEXT NOT NULL DEFAULT '',                 -- AES-256-GCM 密文 JSON: { database, username, password }
    test_unit_id            BIGINT,
    test_unit_version       INT,
    watermark_snapshot      JSONB,                                    -- 入队时固化该组 expected_watermarks，重启恢复口径一致
    run_seq                 INT NOT NULL DEFAULT 0 CHECK (run_seq >= 0),
    test_status             VARCHAR(24) NOT NULL DEFAULT 'NOT_TESTED'
                            CHECK (test_status IN ('NOT_TESTED', 'QUEUED', 'TESTING', 'PASSED', 'PARTIAL_PASSED', 'FAILED', 'SYSTEM_ERROR')),
    queued_at               TIMESTAMPTZ,
    started_at              TIMESTAMPTZ,
    judged_at               TIMESTAMPTZ,
    valid_run_seq           INT CHECK (valid_run_seq IS NULL OR valid_run_seq >= 1), -- 最近一次有效评测终态的 run_seq（重测中或 SYSTEM_ERROR 不清空）
    valid_judged_at         TIMESTAMPTZ,                              -- 最近一次有效评测完成时间（供最高分选版排序）
    last_error              TEXT NOT NULL DEFAULT '',                 -- SYSTEM_ERROR 时的系统级错误诊断（成功评测后清空）
    auto_score              NUMERIC(6,2) NOT NULL DEFAULT 0.00,
    validation_results      JSONB NOT NULL DEFAULT '[]'::jsonb,
    graded_auto_score       NUMERIC(6,2),                             -- 批阅固化客观分
    graded_run_seq          INT,                                      -- 批阅固化 run_seq
    graded_results_snapshot JSONB,                                    -- 批阅固化逐项明细
    manual_score            NUMERIC(6,2),
    bonus_score             NUMERIC(6,2) NOT NULL DEFAULT 0.00,
    review_comment          TEXT NOT NULL DEFAULT '',
    reviewer_id             BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at             TIMESTAMPTZ,                              -- NULL=未批阅，非 NULL=已批阅
    member_snapshot         JSONB,                                    -- 批阅固化成员数组 [{ user_id, student_id, real_name, weight, offset }]
    member_adjustments      JSONB NOT NULL DEFAULT '{}'::jsonb,       -- { "<user_id>": { weight, offset } }
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- 未入队时两列同空；入队后复合外键强制对应不可变快照存在
    CONSTRAINT chk_submissions_unit_pair
        CHECK ((test_unit_id IS NULL AND test_unit_version IS NULL) OR (test_unit_id IS NOT NULL AND test_unit_version IS NOT NULL)),
    CONSTRAINT fk_submissions_test_unit_snapshot
        FOREIGN KEY (test_unit_id, test_unit_version)
        REFERENCES test_unit_snapshots(test_unit_id, version) ON DELETE RESTRICT
);

-- 每组每实验至多一条正式计分版本
CREATE UNIQUE INDEX uq_submissions_final
    ON submissions(experiment_id, group_id)
    WHERE is_final = TRUE;

CREATE INDEX idx_submissions_exp_group_created
    ON submissions(experiment_id, group_id, created_at DESC);

CREATE INDEX idx_submissions_pending_queue
    ON submissions(queued_at ASC, id ASC)
    WHERE test_status IN ('QUEUED', 'TESTING');
```

> **增量更新迁移 `0005_incremental_submissions.sql`**：在 `submissions` 上新增 `base_submission_id`（基准提交，`ON DELETE RESTRICT`）、`changed_fields JSONB NOT NULL DEFAULT '[]'::jsonb`（本次相对基准的改动字段：`report`/`code`/`mode`/`watermark`/`ch_auth`/`csv:<slot_key>`）与 `score_inherited_from_id`（免重测沿用的客观分根实测提交来源，有效终态写回时清空、`SYSTEM_ERROR` 保留）。4 条 `CHECK` 约束保证基准不为自身、无基准时改动字段为空数组、有基准时至少一项改动且非数组被拒绝、继承来源必须基于历史提交且存在有效评测序号；历史 `0004` 数据自动满足约束且迁移幂等。

---

## 四、后端核心模块详细设计

### 4.1 `TestUnit` 规则结构、同构表数语义与发布校验（`internal/service/testunit_service.go`）

- **声明式规则 JSON 约定（在线与离线严格衡量同一逻辑对象，避免 `system.parts` 分片数陷阱）**：
  ```json
  {
    "expected_tables": ["pri_cust_contact_info", "dm_v_tr_etc_mx"],
    "watermark_rule": {
      "check_id": "wm_group_verify",
      "title": "Kafka 专属水印核验",
      "score": 10,
      "min_match_ratio": 1.0,
      "match_mode": "line"
    },
    "online_rules": [
      {
        "check_id": "offline_tables_nonempty_count",
        "title": "10 张离线表存在且非空核验",
        "score": 10,
        "sql": "SELECT count() AS cnt FROM (SELECT table, sum(rows) AS total_rows FROM system.parts WHERE database = {db:String} AND active = 1 AND table IN ('pri_cust_contact_info', ...) GROUP BY table HAVING total_rows > 0)",
        "assertion": { "op": "eq", "column": "cnt", "expected": 10 }
      }
    ],
    "offline_slots_and_rules": {
      "slots": [
        {
          "slot_key": "tables_summary",
          "filename": "tables_summary.csv",
          "table_name": "tables_summary",
          "required": true,
          "max_rows": 500,
          "columns": [
            { "name": "table_name", "type": "TEXT", "required": true },
            { "name": "row_count", "type": "INTEGER", "required": true }
          ]
        }
      ],
      "rules": [
        {
          "check_id": "offline_tables_nonempty_count",
          "title": "10 张离线表存在且非空核验",
          "score": 10,
          "sql": "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary WHERE table_name IN ('pri_cust_contact_info', ...) AND row_count > 0",
          "assertion": { "op": "eq", "column": "cnt", "expected": 10 }
        }
      ]
    }
  }
  ```
  - **关键口径**：在线 SQL 必须先按 `table` 聚合 `sum(rows)`（或单独先查 `system.tables` 判缺表、再查 `sum(rows) > 0` 判非空），绝不直接 `count() FROM system.parts`（单张 MergeTree 表可有多个活跃分片）；离线侧使用 `COUNT(DISTINCT table_name)` 对齐，确保同表多分片、空表、缺表、重复汇总行下两侧判定完全一致。
- **水印与断言精确语义**：
  - **水印核验（`WatermarkStrategy`）**：默认 `match_mode = "line"`（按 `\r\n`/`\n` 切行、每行 `TrimSpace`、忽略空行后与 `expected_watermarks` 精确匹配，贴合课程消费者按行落盘规范），同时预留可选 `"contains"`（子串包含匹配）；采用**阈值达标制**计分——`命中 distinct 条数 / len(expected_watermarks) >= min_match_ratio` 得满分 `score`，否则 `0` 分，诊断仅输出命中条数与要求阈值（绝不泄露预期原文）；若 `len(expected_watermarks) == 0`，明确返回诊断“该小组尚未导入预期水印，请联系管理员”且得 `0` 分，禁止除零。
  - **断言求值器（`AssertionEvaluator`）精确 JSON Schema 与双模数值类型统一**：
    - **类型比对统一规则（兼容 ClickHouse `UInt64`/`Int64` JSON 字符串序列化）**：ClickHouse `JSONEachRow` 默认将 `count()` 等 64 位整数序列化为字符串（如 `{"cnt":"10"}`），而 SQLite 返回整数 `10`。因此规定：
      - 当断言期望为**数值**（`eq` 的数值 `expected`、`range` 的 `min`/`max`、`set_equals` 中的数值预期单元格）时，实际值为 JSON 数值或**合法纯十进制数值字符串**（匹配 `^-?\d+(\.\d+)?$`，不含空白）均解析为数值并按容差比较（默认 `1e-6`）；实际值为 `NULL`、布尔、非数值串、缺列或空结果集一律判失败并给出清晰诊断；
      - 当断言期望为**字符串**时，严格执行字符串精确相等（例如 `"001"` 绝不等同于 `"1"`），且显式区分 `NULL` 与空串 `""`。
    - `eq`：`{ op: "eq", column, expected, tolerance? }` — 取首行指定列按上述数值/字符串规则比对；
    - `range`：`{ op: "range", column, min?, max? }` — 闭区间 `[min, max]`（`min`/`max` 至少填其一），按数值规则解析，`NULL`、缺列或无行判失败；
    - `not_empty`：`{ op: "not_empty", min_rows? }` — 结果行数 `>= max(1, min_rows)`；
    - `set_equals`：`{ op: "set_equals", columns: [...], expected_rows: [[...]], tolerance? }` — 按指定列做无序多重集比对，逐单元格遵循上述数值/字符串与 `NULL` 区分规则。
- **发布、变更联动校验与纯人工实验支持**：
  - 同模式内 `check_id` 唯一；允许 `BOTH` 模式时，在线与离线的 `check_id` 集合与单题分值必须一一相等；离线槽位 `slot_key`/`table_name`/`column.name` 匹配 `^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`；
  - 更新 `TestUnit`、更新实验的 `auto_max_score`/`eval_mode`（改造 `ExperimentService.Update`）或重新绑定 `test_unit_id` 时，均在事务内严格遵循全局锁序（**先锁涉及的 `test_units` 按 `id ASC FOR UPDATE`，再锁涉及的 `experiments` 按 `id ASC FOR UPDATE`**）复核所有已绑定实验的满分与模式兼容性（不兼容拒绝保存并指明冲突实验 ID）；每次更新递增 `version` 并写入不可变 `test_unit_snapshots`。
  - **纯人工批阅实验（`auto_max_score == 0` 且 `test_unit_id IS NULL`）**：明确允许不绑定 `TestUnit` 直接发布、提交与批阅；当 `auto_max_score > 0` 但尚未绑定 `test_unit_id` 时，允许管理员保存实验草稿，但禁止学生提交（返回 `400` 提示“该实验尚未配置自动评测规则，暂不可提交”）。
- **学生可见的脱敏提交规格**：扩展 M1 的 `GET /api/experiments/:id`，当 `test_unit_id IS NOT NULL` 时自动附带 `submission_spec: { eval_mode, requires_watermark, report_max_mb, code_max_mb, watermark_max_mb, offline_csv_total_max_mb, export_script_hint, offline_slots: [{ slot_key, filename, required, max_rows, columns }] }`，**绝不包含评分 SQL、预期答案或水印规则**；当 `auto_max_score == 0 && test_unit_id == NULL` 时返回 `submission_spec: { pure_manual: true, report_max_mb, code_max_mb }`。

### 4.2 受控 ClickHouse HTTP 客户端与同步预检（`internal/judge/ch_http_client.go` & `ch_ping.go`）

- **HTTP 客户端安全契约**：
  - 使用 `http.Transport{ Proxy: nil, DisableKeepAlives: true }` 与拒绝 3xx 跳转的 `CheckRedirect`；
  - 端点唯一来源于 `envprovider.ResolveClickHouseEndpoint(ctx, groupID)`；
  - 请求方式固定为 **`POST`（SQL 置于请求体 `text/plain`）**，URL 查询参数通过 `url.Values` 严格编码：`default_format=JSONEachRow&readonly=1&max_execution_time=3&max_result_rows=1000` 及绑定参数 `param_db=<database>`；
  - 认证使用 `X-ClickHouse-User`、`X-ClickHouse-Key`、`X-ClickHouse-Database` 请求头；
  - 响应读取强制包裹 **`io.LimitReader(resp.Body, 4*1024*1024+1)`**（单条查询响应上限 `4MB`，防止恶意或失控单行撑爆内存）；非 HTTP `200` 截断前 512 字节错误文本上报，逐行解析 `JSONEachRow` 并校验扫描无截断错误；
  - **课程 ClickHouse 实况契约（已确认，v1.4 修订）**：学生容器安装 ClickHouse ≥ 22.x（已实测 25.8），开启 `/etc/clickhouse-server/config.xml` 中 `<listen_host>0.0.0.0</listen_host>`，保持默认端口 `8123`（HTTP）/ `9000`（TCP）；**统一推荐使用仅授予所需业务表与系统表 SELECT 权限、且不在账号级固定 `readonly` 的专用评测账号**（不推荐使用管理员账号）。平台请求本身会强制施加 `readonly=1`、`max_execution_time` 与结果限额，因此账号级 `readonly` 会与请求冲突：固定为 `2` 时拒绝平台传 `readonly=1`，固定为 `1` 时拒绝平台设置 `max_execution_time`，两者均返回 `Code: 164`（`Cannot modify ... setting in readonly mode`）。预检在 `AUTH` 阶段透传该错误并附带排查提示（`请使用仅授予所需 SELECT 权限、且未固定 readonly 的专用评测账号`），平台不做自动降级或重试。
- **同步预检（`POST /api/judge/ping-clickhouse`）**：
  - 同组 `3s` 内存冷却限流（超频返回 HTTP `429` + 业务码 `42901`）；
  - **整次请求共享 `ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)`**（涵盖端点解析、连接、认证、查表与读响应全链路），零 DB 写操作：
    1. 执行 `SELECT version() AS ver`：网络/连接失败返回 `{ ok: false, stage: "CONNECT", message, hint: "请排查容器内 ClickHouse 是否已启动且配置 listen_host 0.0.0.0" }`；认证/权限失败返回 `{ ok: false, stage: "AUTH", message }`；
    2. 若未传 `experiment_id`（容器控制台入口），返回 `{ ok: true, stage: "AUTH", version }`；
    3. 若传入 `experiment_id`，参数化查询 `SELECT name FROM system.tables WHERE database = {db:String}` 比对 `expected_tables`，返回 `{ ok: true, stage: "TABLES", version, matched_count, total_expected, missing_tables }`。

### 4.3 双模提交、统一最高分选版与全局锁序（`internal/service/submission_service.go`）

- **全局事务加锁顺序铁律（彻底消除死锁）**：
  - 任何涉及多表行锁的写事务严格遵循：**`test_units`（`id ASC`）→ `experiments`（`id ASC`）→ 实验级批阅咨询锁 → `lab_groups`（`id ASC`）→ `submissions`（`id ASC`）**。
- **提交写入流程（`POST /api/experiments/:id/submit`）**：
  1. **精确 multipart 契约与流式校验**：解析前先用 `http.MaxBytesReader` 限总大小（210MB，与 `deploy/nginx.conf` 的 `client_max_body_size 210m` 一致），逐文件流式落 `.tmp/` 并校验：
     - 固定字段：`used_eval_mode`（`ONLINE` | `OFFLINE`）、`report`（PDF ≤ 50MB，`%PDF-` 魔数，必传）、`code`（源码包 ≤ 100MB，`.zip`/`.tar.gz`/`.tgz` 魔数，必传）；
     - 水印字段：`watermark`（UTF-8 纯文本 ≤ 2MB，禁 NUL 字节；仅当已绑 `TestUnit` 存在且 `watermark_rule.score > 0` 时必传）；
     - 在线模式字段：`ch_database`、`ch_username`、`ch_password`（非纯人工实验时 `ch_database`/`ch_username` 必填）；
     - 离线模式字段：`csv_<slot_key>`（合计 ≤ 20MB，禁止同槽位重复传多个 file part；合法 UTF-8、自动剥离首行 UTF-8 BOM `\xEF\xBB\xBF`、禁 NUL 字节、校验表头覆盖槽位全部 `required` 列与不超过 `max_rows`）；
     - 纯人工实验（`auto_max_score == 0 && test_unit_id == NULL`）：仅需 `report` + `code`，不强制校验 ClickHouse 端点/凭据、水印或离线 CSV（`used_eval_mode` 缺省记为 `OFFLINE`）。
  2. 进入写事务并按锁序**复核全部动态条件**（防上传期间跨截止时间、实验被删或提交人被调组）：
     - `SELECT ... FROM experiments WHERE id = ? FOR UPDATE`：复核实验存在、`archived = false`、模式允许、`deadline == nil || now < deadline`（超期返回 `40303`）；若 `auto_max_score > 0 && test_unit_id == NULL` 返回 `400` 拒绝提交；
     - 复核提交人当前仍属于目标 `lab_groups` 并锁 `lab_groups WHERE id = ? FOR UPDATE`；非纯人工在线模式复核存在有效 ClickHouse 端点，离线与纯人工模式允许无托管容器提交；
     - 插入 `submissions`（独立不可覆盖记录、`ch_auth_params_enc` 加密、`test_status = 'NOT_TESTED'`）；
     - 调用 `filestore.PublishSubmissionFile` 原子移入 `${FILE_STORAGE_DIR}/submissions/{exp_id}/{group_id}/{sub_id}/`（**不可覆盖目录**，绝不复用实验附件替换语义；若写事务最终失败，立即调用 `CleanupSubmission` 删除本 `sub_id` 目录，启动时调用 `SweepOrphanTemp` 清理 `.tmp/` 中超 1 小时的残留临时文件与无 DB 引用的孤立提交目录）；
     - 调用 `LockGroupTx(tx, groupID)` 固化小组锁定；
     - 调用下方统一的 **`RecomputeFinalSubmissionTx(tx, expID, groupID)`** 维护 `is_final`。
- **统一正式版选取函数（`RecomputeFinalSubmissionTx`，新提交与评测终态写回共用）**：
  1. 前提：调用方已持有 `lab_groups` 行锁（`FOR UPDATE`）；
  2. 检查当前是否存在 `is_final = true AND (final_manual_selected = true OR reviewed_at IS NOT NULL)` 的记录：若存在则直接返回，**绝不覆盖助教手动指定或已批阅版本**；
  3. 否则在截止前提交中按两级规则选出胜出者 `winnerID`（**重测期间及重测发生 `SYSTEM_ERROR` 时，均保留该提交上一次有效评测的 `valid_run_seq`/`auto_score`/`valid_judged_at`，绝不因在途重测或平台抖动让已获得的有效高分失去选版资格**）：
     - **第一优先级（存在有效客观分）**：在 **`valid_run_seq IS NOT NULL`** 的记录中按 **`auto_score DESC, valid_judged_at DESC, id DESC`** 取首条（确保有效 `0` 分严格优于从未完成有效评测的 `NOT_TESTED`/`QUEUED`/`TESTING`/`SYSTEM_ERROR`）；
     - **第二优先级（全部尚未完成有效评测）**：按 **`created_at DESC, id DESC`** 取最新提交（确保连交 A、B 均未测时选中最新 B）；
  4. 若 `winnerID` 与当前 `is_final` 不同，同一事务内先 `UPDATE submissions SET is_final = false WHERE experiment_id = ? AND group_id = ? AND is_final = true`，再 `UPDATE submissions SET is_final = true WHERE id = ?`。

### 4.4 DB 事实队列、Worker Pool 与三类 `CheckStrategy`（`internal/judge/`）

1. **触发评测入队（`POST /api/judge/run`）**：
   - 在**单事务内**先查提交，锁 `lab_groups` 行并核验权限（`STUDENT` 必须为本组成员否则 `40301`，且复核 `deadline == nil || now < deadline` 否则 `40303`——**超期后学生侧统一禁止 `NOT_TESTED` 首次测试与重测**；`TA`/`ADMIN` 不受限）；
   - 核验实验已绑定 `test_unit_id`，读取最新快照版本号，并复核旧提交与最新规则的兼容性（任一不满足返回 `40005` 提示按最新规则重新提交）：
     - 提交的 `used_eval_mode` 仍被当前实验 `eval_mode` 允许；
     - 若最新规则 `watermark_rule.score > 0`，该提交已有 `watermark_path`；
     - 在线模式须已有 `ch_auth_params_enc`；离线模式须已上传最新快照的全部必传 CSV 槽位（且若规则新增必填列，运行期由 `OfflineCsvStrategy` 给出具体缺列诊断）；
   - 同一事务内固化该组当前 `expected_watermarks` 到 `watermark_snapshot`，执行条件更新（**保留 `auto_score`/`valid_run_seq`/`valid_judged_at`/`validation_results` 不清空，直到新的有效评测终态写回**）：
     ```sql
     UPDATE submissions
     SET test_status = 'QUEUED', run_seq = run_seq + 1,
         test_unit_id = $1, test_unit_version = $2, watermark_snapshot = $3,
         queued_at = NOW(), started_at = NULL, judged_at = NULL, last_error = '', updated_at = NOW()
     WHERE id = $4 AND test_status IN ('NOT_TESTED', 'PASSED', 'PARTIAL_PASSED', 'FAILED', 'SYSTEM_ERROR')
     RETURNING run_seq;
     ```
     （0 行受影响返回 `40909`）；提交后非阻塞向 `wakeCh` 发信号。
2. **单活启动恢复、循环领取与卡死兜底（`worker_pool.go`）**：
   - 启动接流量前：`UPDATE submissions SET test_status = 'QUEUED', queued_at = COALESCE(queued_at, NOW()) WHERE test_status = 'TESTING'` 并唤醒 Worker；
   - 默认 `JUDGE_WORKERS = 6`；Worker 被 `wakeCh` 或 5s 兜底定时器唤醒后，**每个独立短事务使用 `FOR UPDATE SKIP LOCKED` 领取一条 `QUEUED` 置 `TESTING`（写 `started_at = NOW()`）并立即提交事务再执行评测**，循环至库内无 `QUEUED`；
   - 5s 定时器顺带巡检超时孤儿（`test_status = 'TESTING' AND started_at < NOW() - INTERVAL '60 seconds'`），**重置为 `QUEUED` 时必须同步递增 `run_seq = run_seq + 1` 并清空 `started_at = NULL`**（防运行期偶发卡死，且保证苏醒的僵尸 Worker 持旧 `run_seq` 写回时 `RowsAffected == 0` 绝不覆写新 Worker 结果）；
   - **进程优雅停机顺序（`cmd/server/main.go`）**：收到 `SIGINT`/`SIGTERM` 后严格按 **① 取消 `workerShutdownCtx`（使在途 Worker 识别停机并退出、保留 `TESTING` 不写超时终态）→ ② `srv.Shutdown(10s)` 停接新流量 → ③ `workerPool.Wait()` 等待全部 Worker 协程退出 → ④ `prober.Stop()` → ⑤ `sqlDB.Close()`** 执行，杜绝关库与终态写回竞态。
3. **函数组合执行器、SQLite 隔离与双上下文分离（`runner.go`）**：
   - **区分停机取消与 15s 超时**：`shutdownCtx`（进程优雅退出取消）与 `taskCtx, cancel := context.WithTimeout(shutdownCtx, 15*time.Second)` 分离；
     - 若执行中断原因是 `shutdownCtx.Err() != nil`（服务正在重启）：直接退出 Worker **不写终态**，保留 `TESTING` 交由下次启动自动恢复（绝不冤枉记学生超时失败）；
     - 若中断原因是 `taskCtx.Err() == context.DeadlineExceeded`（15s 硬执行预算耗尽）：将进行中与剩余项记 `0` 分标 `TIMEOUT` 并进入终态写回。
   - **按模式编排策略**：
     - `WatermarkStrategy`：读取入队固化的 `submission.watermark_snapshot` 与 `watermark.txt` 比对，诊断仅返回命中条数/状态，严禁泄露预期原文；
     - `ClickHouseProbeStrategy`（在线）：每条 SQL 在 `sqlCtx := context.WithTimeout(taskCtx, 3*time.Second)` 下执行；单条超时/报错记该项 `FAIL`（0 分）并继续；
     - `OfflineCsvStrategy`（离线）：每次任务独立 `db, err := sql.Open("sqlite", ":memory:")`，立即 `db.SetMaxOpenConns(1)` + `defer db.Close()`；流式 CSV 导入自动剥离 UTF-8 BOM、校验 `max_rows` 与列类型（空串对数值列转 `NULL`、非法数值报具体行列诊断），在独立事务中用 `ExecContext(taskCtx, ...)` 参数化插入并**先 `tx.Commit()` 释放单连接**，再逐条在 `sqlCtx := context.WithTimeout(taskCtx, 3*time.Second)` 下 `QueryContext` 查询（同样施加 `max_result_rows = 1000` 扫描上限）并**确保每条 `rows.Close()` 立即释放连接**，导入与查询全程响应 `taskCtx` 取消。
   - **评测终态判定与异常分类表（统一口径，消除边界歧义）**：

     | 故障 / 执行场景 | 单项处理 | 提交终态 `test_status` | 是否更新 `auto_score` / `valid_run_seq` |
     | --- | --- | --- | --- |
     | 全部检查项通过（`auto_score == 规则总分`） | 各项 `PASS` | `PASSED` | 是（覆盖为本次结果，清空 `last_error`） |
     | 部分检查项通过（`0 < auto_score < 规则总分`） | 通过项 `PASS`，其余 `FAIL`/`TIMEOUT` | `PARTIAL_PASSED` | 是（覆盖为本次结果，清空 `last_error`） |
     | 前置通过但所有检查项均未得分（合法 `0` 分） | 各项 `FAIL`/`TIMEOUT` | `FAILED` | 是（写入有效 `0` 分与 `valid_run_seq`，清空 `last_error`） |
     | 学生缺表/缺列、断言不符、离线 CSV 格式/类型/缺必选列/超行数错误 | 对应检查项计 `0` 分 `FAIL`（附行列/原因诊断），其余独立项继续执行 | 按总分归入 `PARTIAL_PASSED` 或 `FAILED` | 是 |
     | 单条 SQL 超过 3s 预算 | 该项记 `0` 分 `TIMEOUT`，继续执行剩余项 | 按总分归入 `PARTIAL_PASSED` 或 `FAILED` | 是 |
     | 整体 15s 执行预算耗尽（非停机取消） | 进行中与剩余项记 `0` 分 `TIMEOUT` | 按已完成项总分归入 `PARTIAL_PASSED` 或 `FAILED` | 是 |
     | **前置/基础设施故障**：磁盘文件丢失、离线 CSV 读取期底层 I/O 故障、凭据解密失败、规则快照损坏（含缺少当前提交模式检查项）、SQLite 初始化失败、**在线 ClickHouse 端点不可用/连接超时/认证失败**（前置 `SELECT 1` 探活未过）、管理员规则 SQL 语法错误（SQLite 语法报错或 ClickHouse `SYNTAX_ERROR`） | 中断评测，将原因写入 `last_error` | `SYSTEM_ERROR` | **否**（保留上一次有效 `auto_score`/`valid_run_seq`/`valid_judged_at`/`validation_results`，绝不因系统或连接故障抹掉学生此前已得有效分） |
     | 进程优雅停机取消（`shutdownCtx.Err() != nil`） | 立即中止退出，不写终态 | 保持 `TESTING`（重启自动恢复为 `QUEUED`） | 否 |

   - **按全局锁序写回终态（带重试）**：
     - 使用独立未取消的 `writeCtx, wCancel := context.WithTimeout(context.Background(), 3*time.Second)`（瞬态失败最多退避重试 2 次），开启事务并**严格先锁 `lab_groups` 行（`FOR UPDATE`）、再按 `WHERE id=$1 AND run_seq=$2 AND test_status='TESTING'` 更新 `submissions`（校验 `RowsAffected == 1`）**：
       - 有效终态（`PASSED`/`PARTIAL_PASSED`/`FAILED`）：写回 `test_status`、`auto_score`、`validation_results`、`judged_at = NOW()`、`valid_run_seq = run_seq`、`valid_judged_at = NOW()`、`last_error = ''`；
       - `SYSTEM_ERROR`：仅写回 `test_status = 'SYSTEM_ERROR'`、`judged_at = NOW()`、`last_error`，**保留既有 `auto_score`、`validation_results`、`valid_run_seq`、`valid_judged_at` 原值不动**；
     - 同事务调用 `RecomputeFinalSubmissionTx(tx, expID, groupID)` 更新最高分正式版。

### 4.5 在线批阅、冲突显式裁定与名册基准成绩导出（`review_service.go` & `grade_export_service.go`）

1. **全量小组进度总览（`GET /api/admin/experiments/:id/submissions`）**：
   - 以 `lab_groups` 为左表，返回每组的 `latest_submitted_at`（全部提交中的最新提交时间，独立于正式版时间）、`final_submission`（正式版摘要，含实时 `auto_score`、`valid_run_seq`、`last_error` 与已固化 `graded_auto_score`）、`best_auto_score`/`best_auto_submission_id`（内存选优 `pickBestObjective`，纯人工为空）、`effective_auto_score`/`effective_auto_source_id`（已批阅走 `effectiveObjectiveScore`、未批阅走 `unreviewedObjectiveScore`，损坏记录直接报错）、`submission_count`、当前组员与权重及全部历史提交列表；支持按 `all`/`not_submitted`/`pending_review`/`reviewed` 筛选（纯人工实验已提交未批阅归入 `pending_review`）。
2. **手动切版（`POST /api/admin/submissions/:id/set-final`）**：
   - 请求体（可选，空对象 `{}` 兼容）：`{ conflict_resolutions?: [{ student_id, owner_group_id }] }`；
   - 获取实验级批阅咨询锁 + 小组行锁 `FOR UPDATE`；
   - **已批阅历史版本冲突复用校验（防止切回旧版重新制造双重成绩归属）**：若目标提交 `reviewed_at IS NOT NULL`（自带已固化的 `member_snapshot`），必须复用与保存评分完全一致的跨组归属冲突检查（扫描同实验其他 `is_final = true AND reviewed_at IS NOT NULL AND group_id <> sub.GroupID` 的 `member_snapshot`）：
     - 存在未裁定冲突时返回 `409`（`40911`）及相同的 `details.conflicts`，拒绝切换；
     - 助教传入 `conflict_resolutions` 时，同事务按决议更新原组或目标版的 `member_snapshot` 后再完成切换；
   - 先清旧 `is_final = true`，再将目标提交置 `is_final = true, final_manual_selected = true`（若切换后目标版尚未批阅，此前旧版快照不再作为当前正式成绩归属，自动消除旧版幽灵归属）。
3. **保存评分（`POST /api/admin/submissions/:id/review`）**：
   - 请求体：`{ expected_run_seq, manual_score, bonus_score, review_comment, member_adjustments?, conflict_resolutions?: [{ student_id, owner_group_id }] }`；
   - 事务内按全局锁序获取：① 实验级批阅咨询锁 `pg_advisory_xact_lock(hashtext(fmt.Sprintf("exp_review_%d", expID)))`；② 目标 `lab_groups` 行锁；③ 目标 `submissions` 行锁；
   - **序号、可批终态与分值范围校验**：
     - 校验 `manual_score ∈ [0, experiment.manual_max_score]`、`bonus_score ∈ [0, 9999.99]`、`weight ∈ [0, 2]`、`offset ∈ [-100, 100]`，且 `member_adjustments` 中每个 `user_id` 必须属于当前小组成员（否则 `400`）；
     - 纯人工实验（`experiment.auto_max_score == 0 && experiment.test_unit_id == NULL`）忽略历史 `valid_run_seq` 与自动评测明细，只要不在途（非 `QUEUED`/`TESTING`）即可批阅（固化 `graded_auto_score = 0`）；
     - 其余实验严格校验 `sub.RunSeq == req.ExpectedRunSeq`、不在进行中（`sub.TestStatus NOT IN ('QUEUED', 'TESTING')`）且**存在有效评测结果（`sub.ValidRunSeq != nil`）**（正常已测 0 分及重测报错但保留上一次有效分均按 `sub.AutoScore` 与 `*sub.ValidRunSeq` 固化；从未完成有效评测的 `NOT_TESTED`/`SYSTEM_ERROR` 或在途 `QUEUED`/`TESTING` 返回 `40910` 拒绝把未测或系统故障固化为 0 分）；
   - **正式快照归属冲突检查与显式裁定**：
     - 仅扫描同实验其他**当前正式已批阅提交**（`is_final = true AND reviewed_at IS NOT NULL AND group_id <> sub.GroupID`）的 `member_snapshot`（历史非 `is_final` 快照不干扰当前归属）；
     - 若某当前组成员 `student_id` 已在另一正式已批组中出现，且未在 `req.ConflictResolutions` 中给出明确 `{ student_id, owner_group_id }` 决议：返回 `409`（`40911`）及 `details.conflicts: [{ student_id, real_name, previous_group_no, previous_group_id, previous_submission_id }]`；
     - 若助教已传入明确决议：选 `owner_group_id == sub.GroupID` 时同事务从原组正式快照中移除该学号并写入本组快照；选 `owner_group_id == previous_group_id` 时本组快照排除该学号（明确保留原组归属）；
   - 同事务将本提交置为唯一 `is_final = true, final_manual_selected = true`，固化 `graded_auto_score = sub.AutoScore`（仅当前被批阅提交自身实时分，不写入其他版本更高分）、`graded_run_seq = valid_run_seq`、`graded_results_snapshot = sub.ValidationResults`；纯人工实验一律固化 `graded_auto_score = 0`、`graded_run_seq = 0`、`graded_results_snapshot = []`；另固化 `member_snapshot`、`manual_score`、`bonus_score`、`review_comment`、`reviewer_id`、`reviewed_at = NOW()`。
4. **名册基准全班成绩单导出（`GET /api/admin/experiments/:id/export-grades?format=csv|xlsx`）**：
   - 在 `REPEATABLE READ` 只读事务内一次性读取 `course_roster`、`users`、`lab_group_members`、`lab_groups` 及该实验全部 `is_final = true` 的提交，并调用 `bestObjectiveScoresTx(tx, ...)` 取各小组截止前最高有效客观分（不加行锁，纯人工实验不参与）；
   - 先对所有 `is_final = true AND reviewed_at IS NOT NULL` 的 `member_snapshot` 做一次 `(experiment_id, student_id)` 唯一性复核（发现双归属立即中断导出并返回 `40911` 列出具体学生与小组）；
   - 按 `course_roster` 每人匹配状态与分值：
     1. 命中正式已批阅快照 → 状态 `已批阅`，按成绩所属小组（`reviewed.GroupID`，绝不取学生当前新组）取该组最高有效客观分与该版 `graded_auto_score` 的较大值作为生效客观分（`finalScoreForStudent` → `effectiveObjectiveScore`，同分/容差内来源保留被批阅提交；返回空时显式报错，避免快照学号与用户 ID 不一致时解引用空值），再折算个人最终分：`raw_total = effective_auto_score + manual_score + bonus_score`，当 `score_cap != NULL` 时 `group_total = min(raw_total, score_cap)`（否则 `group_total = raw_total`），个人最终分 `max(0, round(group_total * weight + offset, 2))`；行内输出 `auto_score`、`auto_source_submission_id` 与 `graded_auto_score`；
     2. 否则按用户注册/组/正式提交状态精确区分：`未注册` / `未入组` / `未提交` / `未批阅`（纯人工实验已提交且 `reviewed_at IS NULL`，或非纯人工实验已有 `valid_run_seq IS NOT NULL` 且 `reviewed_at IS NULL`，输出生效客观分与来源、最终成绩列留空）/ `未测试`（非纯人工且 `valid_run_seq IS NULL`，状态为 `NOT_TESTED`/`QUEUED`/`TESTING`，生效客观分两列为空）/ `系统异常`（`valid_run_seq IS NULL` 且 `SYSTEM_ERROR`）；未批阅生效客观分统一由 `unreviewedObjectiveScore` 计算（纯人工固定 `0`，其余取正式版自身与组最高候选较大值），`graded_auto_score` 恒为空；
   - **三方一致性与导出格式细节**：
     - `GET /api/submissions/group` 与 `GET /api/submissions/my-grades` 均在短只读 `REPEATABLE READ` 事务内完成（全部查询复用 `tx`），计算当前登录学生本实验的个人最终成绩时复用同一归属查找与折算函数（`reviewedGradesTx` → `bestObjectiveScoresTx` → `finalScoreForStudent`）；后者返回生效客观分与来源（`auto_score`/`auto_source_submission_id`），独立于本组提交历史，保证批后调组、新组无提交/未批阅、已被移出小组时仍可见既有成绩（优先匹配该实验所有 `is_final = true AND reviewed_at IS NOT NULL` 提交的 `member_snapshot` 中归属该学号的记录；先匹配快照再校验 `graded_auto_score`，无关组损坏记录不影响当前学生）；确保 CSV、XLSX、批阅进度与学生端对同一学号的归属、生效客观分、来源提交与最终成绩一致；
     - 导出列由 13 列扩至 15 列：`学号、姓名、状态、小组号、小组名、提交ID、客观分、客观分来源提交ID、批阅时客观分、主观分、加分、个人权重、个人加减分、个人最终成绩、评语`（外部按列号读取的模板需适配）；`format=csv` 响应头设为 `text/csv; charset=utf-8` 并在文件头写入 UTF-8 BOM（`\xEF\xBB\xBF`）防止 Windows Excel 中文乱码；`csv`/`xlsx` 均复用 `filestore.ContentDisposition`。

---

## 五、REST API 接口契约（新增 15 个端点，按端点精确装配 RBAC）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/judge/ping-clickhouse` | `STUDENT` | `{ database, username, password, experiment_id? }` | 整次 3s 预算 + 3s 限流（`42901`），无 `experiment_id` 返 `{ ok, stage:"AUTH", version }`，有则含 `TABLES` 匹配结果 |
| `POST /api/experiments/:id/submit` | `STUDENT` | `multipart/form-data`（`used_eval_mode`, 可选 `base_submission_id`, `report`, `code`, `watermark`, 凭据或离线 `csv_*`） | 事务内复核归属/归档/模式/截止（`40303`）；不可覆盖落盘 + 锁组 + `RecomputeFinalSubmissionTx`；`201`。增量更新可省略沿用报告/源码，按最新规则校验并克隆沿用文件；空改动 `40001`、在途基准 `40909`、跨组 `40301`；在线未传 `ch_*` 复用基准凭据，显式空字段 `40001`；仅替换报告/源码且规则/水印一致时免重测继承根实测有效客观分与明细（`score_inherited_from_id`），响应 DTO 新增 `base_submission_id`/`changed_fields`/`has_ch_auth`/`score_inherited_from_id` |
| `GET /api/submissions/group` | `STUDENT` | Query: `experiment_id?` | 返回本组提交历史（每条提交的 `auto_score` 保持自身实时分，另含 `is_final`、固化 `graded_auto_score`、`base_submission_id`/`changed_fields`/`has_ch_auth`/`score_inherited_from_id`、**当前登录学生的折算最终成绩**与评语；短 `REPEATABLE READ` 只读事务；不含密文） |
| `GET /api/submissions/my-grades` | `STUDENT` | Query: `experiment_id?` | 实验维度个人最终成绩与归属（小组号/名、提交 ID、生效客观分 `auto_score` 与来源 `auto_source_submission_id`、批阅时 `graded_auto_score`、主观/加分构成、评语），按已批阅 `member_snapshot` 归属，独立于本组提交历史；不含他人提交与文件 |
| `POST /api/judge/run` | 已登录 | `{ submission_id }` | 同事务校验学生归属（非本组 `40301`）与截止（`40303`）、槽位完备（`40005`）、固化快照入队；重复 `40909` |
| `GET /api/judge/result/:submissionId` | 已登录 | 无 | 本组成员或 `TA`/`ADMIN`；返回 `experiment_id`、`group_id`、状态、`run_seq`、`valid_run_seq`、`last_error`、实时分/固化分、`score_inherited_from_id` 与逐项诊断明细（不含水印原文） |
| `GET /api/submissions/:id/report` | 已登录 | 无（支持 `Range`） | 共享受控端点：本组成员或 `TA`/`ADMIN`（非本组学生 `40301`）；二进制 `200`/`206` PDF 流 |
| `GET /api/submissions/:id/code` | 已登录 | 无 | 共享受控端点：本组成员或 `TA`/`ADMIN`（非本组学生 `40301`）；二进制流下载源码包 |
| `GET /api/admin/test-units` | `ADMIN` | 无 | 获取全部测试单元及当前版本号 |
| `POST /api/admin/test-units` | `ADMIN` | `TestUnit` JSON | 校验同构 `check_id`/标识符正则，创建并写首版不可变快照（`201`） |
| `PUT /api/admin/test-units/:id` | `ADMIN` | `TestUnit` JSON | 复核已绑实验兼容后递增 `version` 并写入新快照 |
| `PUT /api/admin/experiments/:id/test-unit` | `ADMIN` | `{ test_unit_id }` | 校验规则满分与评测模式匹配后绑定 |
| `GET /api/admin/experiments/:id/submissions` | `TA`/`ADMIN` | Query: `status`, `keyword` | 全量小组进度（独立 `latest_submitted_at`、正式版、`best_auto_score`/`best_auto_submission_id`、`effective_auto_score`/`effective_auto_source_id`、`post_review_update`/`latest_report_submission_id`、全部历史提交、成员及默认权重）；按最近批阅时间派生批阅后更新提示（`REPORT > CODE > EVAL_ONLY > NONE`），纯人工实验自动选版按最近提交 |
| `POST /api/admin/submissions/:id/set-final` | `TA`/`ADMIN` | `{ conflict_resolutions? }`（可选） | 实验咨询锁 + 组行锁切换唯一正式计分版；若目标为已批阅历史版则同步执行跨组归属冲突校验（`40911`） |
| `POST /api/admin/submissions/:id/review` | `TA`/`ADMIN` | `{ expected_run_seq, manual_score, bonus_score, review_comment, member_adjustments?, conflict_resolutions? }` | 校验 `run_seq` + 可批终态（`40910`）与同生双归属（`40911`），固化分数与成员快照 |
| `GET /api/admin/experiments/:id/export-grades` | `TA`/`ADMIN` | Query: `format=csv\|xlsx` | `REPEATABLE READ` 事务内以 `course_roster` 为左表复核归属、查询各组最高有效客观分并导出 15 列二进制成绩单 |

---

## 六、前端核心页面、路由接线与交互要点

1. **路由、权限与导航入口（`web/src/router/index.ts` & `MainLayout.vue`）**：
   - `/submissions`（`STUDENT`）→ `SubmissionList.vue`：顶栏学生导航新增「我的提交」；`ExperimentDetail.vue` 顶部增加「提交作业」（打开 `SubmitDialog.vue`）与「查看本组提交」（跳 `/submissions?experiment_id=...`）；
   - `/admin/test-units`（`ADMIN`）→ `TestUnitManage.vue`（承载 `TestUnitEditor.vue`）：管理员导航提供「评测规则」，`ExperimentManage.vue` 列表提供「绑定规则」与「批阅与成绩」入口（操作列首位，`width="400"` 不变，见[前端体验优化方案](../optimization/m3-frontend-polish-plan.md)）；
   - `/admin/experiments/:id/submissions`（`TA`/`ADMIN`）→ `SubmissionProgress.vue`：**在 `ExperimentList.vue` 与 `ExperimentDetail.vue` 中对 `isStaff` 显示「批阅与成绩」按钮**，确保看不到 `/admin/experiments` 的 `TA` 助教有直接的批阅入口；
   - `/admin/submissions/:id/review`（`TA`/`ADMIN`，`meta: { roles: ['TA', 'ADMIN'], fullWidth: true }`）→ `SubmissionReview.vue`：`MainLayout.vue` 检测到 `route.meta.fullWidth` 时放开 `.main-inner` 的 `1240px` 宽度上限并收紧内边距；桌面端为左 PDF / 右批阅栏双栏各自独立滚动，`≤ 1024px` 回退上下堆叠。
2. **`ChPingButton.vue`（双入口共享组件）**：同时挂载在 `MyEnv.vue`（托管 `RUNNING` 或静态模式下可见，不含 `experiment_id`）与 `SubmitDialog.vue` 在线 Tab（传入 `experiment_id`），共享同一凭据输入表单与 `{ ok, stage, version, matched_count, missing_tables, hint }` 诊断展示，内置 3s 冷却倒计时。
3. **`SubmitDialog.vue`**：直接消费 `GET /api/experiments/:id` 返回的 `submission_spec` 动态渲染在线/离线表单、离线 CSV 槽位、单文件/总大小上限校验、标准一键导表命令及上传进度条；当 `submission_spec.pure_manual === true` 时仅展示报告与源码上传区。
4. **`SubmissionList.vue` & `JudgeResultModal.vue`**：`usePolling.ts`（`TESTING` 1s / `QUEUED` 3s，组件卸载清理）；列表高亮正式计分版并明确展示当前学生个人最终成绩（副标题提示“客观分取截止前各版最高分，重测会更新对应版本分数”；「我的最终成绩」卡片展示生效客观分与来源说明 `gradeObjectiveNote`，若批阅后后台曾重测，分开标注“当前有效客观分/最近一次评测”与“批阅时的客观分”；评测轮次统一以「第 N 轮评测」展示，未测试不显示「第 0 轮」）。`load()` 先停轮询并双序号（`loadSeq`/`gradeLoadSeq`）保护、先拉历史与实验再拉个人成绩，轮询完成后由 `refreshMyGrades` 刷新成绩卡，卸载作废在途请求。
5. **`admin/SubmissionReview.vue`（桌面端左 PDF / 右批阅栏）**：
   - 左侧 `.review-body` 复用 M1 的 `PdfViewer.vue`（传入 `pdfUrl="/api/submissions/${id}/report"`，`fill` 模式独立滚动）；页面直接 `F5` 刷新时先通过 `GET /api/judge/result/:id` 反查 `experiment_id`/`group_id` 加载同组版本列表；
   - 顶部工具栏（返回进度、组号与名称、正式版/已批阅标签、评测明细、下载源码包按钮）；长 `last_error` 告警限高内滚，避免压扁 PDF 区域；
   - 右侧常驻 `.review-side` 批阅面板（独立滚动，宽 360px，`≤ 1279px` 收窄至 320px，`≤ 1024px` 回退上下堆叠并限高 45%）：提交版本切换器 +「设为正式版」/「开始测试 / 重新测试」（纯人工实验仅隐藏测试按钮，仍可设为正式版，接入 `usePolling` 轮询）、分数汇总（当前有效客观分 / 批阅时的客观分 / 「小组总评预览」，预览按 `previewGroupObjective` 采用当前提交与组最高候选较大值，跨版本取高分时标注来源提交，已批阅版重新保存前后差异标注“重新保存后生效”）、主观分/加分/评语、可折叠个人系数微调、保存评分按钮；若最新重测为 `SYSTEM_ERROR` 且保留上一次有效分，醒目提示 `last_error` 并标明当前基准轮次；点击「设为正式版」若遇 `40911` 复用相同冲突裁定弹窗附 `conflict_resolutions` 重新提交；遇 `40910` 提示刷新核对新分，遇 `40911` 弹窗逐人勾选“移交本组”或“保留原组”后附 `conflict_resolutions` 重新提交。

---

## 七、更改规模预估、子步规划与验收标准

### 7.1 更改规模预估
- Go 后端（迁移 + `judge` + `service` + `api` + 接线）：~22 个文件，核心业务 2,200 ~ 2,900 行；
- 前端（`web/src/` 新增组件、视图与路由接线）：~15 个文件，1,600 ~ 2,200 行；
- 生产部署与灾备脚本（`deploy/`）：2 个文件，140 ~ 200 行；
- **M3 总计**：核心业务约 **3,940 ~ 5,300 行**；计入完整单元、PostgreSQL 16 集成、并发恢复与压测用例后整体约 **6,000 ~ 8,500 行**。

### 7.2 内部子步与验收标准（6 次独立验收交付）

- **子步 M3-1A（迁移、TestUnit 快照与双模断言求值器）**：
  - 从带数据的 `0003` 库升级至 `0004`（补齐 `experiments.test_unit_id`、`valid_run_seq`/`valid_judged_at`/`last_error` 与复合快照外键）；
  - 覆盖双模断言单测矩阵：含 ClickHouse `UInt64` 字符串 `"10"` vs SQLite 整数 `10`、前导零字符串 `"001"` 不等于 `"1"`、`NULL`/缺列/空结果、同表多分片/空表/缺表/重复汇总行，验证在线与离线得分 100% 一致；
  - 验证 `TestUnit` 与 `ExperimentService.Update` 按 `test_units → experiments` 全局锁序执行双向兼容性复核且无死锁。
- **子步 M3-1B（ClickHouse HTTP 客户端与双入口同步预检）**：
  - 用课程真实 ClickHouse（仅授 SELECT 且未固定 readonly 的专用账号，及误配 `readonly=1`/`readonly=2` 触发 Code 164 的排查提示）实测 URL 限额参数与三阶段预检（连通失败、认证失败、表名缺失、控制台无 `experiment_id` 成功、3s 总预算与 `42901` 限流），零提交记录；
  - 验证 `ChPingButton.vue` 在 `MyEnv.vue` 与 `SubmitDialog.vue` 共享生效。
- **子步 M3-2A（双模提交、不可覆盖落盘、自动锁组与提交历史）**：
  - 无容器小组完成离线提交并锁组；纯人工实验（`auto_max_score = 0`）无 `TestUnit` 直接完成提交；
  - 验证 `GET /api/experiments/:id` 脱敏 `submission_spec`、非本组学生访问 `/api/submissions/:id/{report,code}` 返回 `40301`、超期提交返回 `40303`、事务失败自动清理 `submissions/{exp}/{group}/{sub}` 目录。
- **子步 M3-2B（DB 事实队列、三类策略、重测保分与压测）**：
  - 两组连续上传同名表不同数据（含带 UTF-8 BOM 的 Excel CSV）互不串数据；
  - 覆盖边界场景：终态判定表全分支（`PASSED`/`PARTIAL_PASSED`/`FAILED`/`SYSTEM_ERROR`）、有效 0 分优于未测、全未测选最新、**已有高分 A 重测中或重测落 `SYSTEM_ERROR` 时保留 `valid_run_seq`/`auto_score` 不被低分 B 取代**、规则不兼容变更入队返 `40005`、规则更新后旧入队任务恢复仍用旧快照、60s 孤儿重置递增 `run_seq` 拒收僵尸 Worker、重测中并发写回与人工切版无死锁、正常停机按顺序退出 Worker 且不误标超时、15s 耗尽后独立上下文成功落库不卡 `TESTING`、超期学生触发评测返 `40303`、非本组触发返 `40301`；
  - **压测验收**：在线、离线分别以 **10 组并发**同时触发典型作业三规则（1 水印 + 10 SQL、CSV ≤ 20MB），分别记录排队、纯执行、终态写回三段耗时，验证纯执行 ≤ 5s、P95 端到端 ≤ 15s。
- **子步 M3-3（PDF 批阅、历史切版冲突裁定与名册导出）**：
  - `TA` 角色从实验大厅/实验详情进入、`ADMIN` 可从「实验管理」列表进入批阅进度页与左右分栏 PDF 批阅页（支持直接 `F5` 刷新与侧栏「开始测试/重新测试」）；
  - 验证 **四步历史切版冲突复现场景**（A 组批 v1 → 切未批 v2 → 张三调 B 组并批阅 → A 组切回已批 v1 必须返回 `40911` 并经 `conflict_resolutions` 裁定后消除双归属）；
  - 验证纯人工实验提交直接归类「未批阅」并可 `NOT_TESTED` 直接批阅、`score_cap == NULL` 与非空封顶公式、并发重测触发 `40910`；
  - 用涵盖“未注册、未入组、零提交、未测试、系统异常、未批阅、已批零分、多版本最高分、批后调组裁定、个人系数微调”的测试名册核对 CSV（含 UTF-8 BOM）、XLSX 与学生端页面，三方对同一学号的归属与最终成绩 100% 一致。
- **子步 M3-4（全栈生产交付与一致性灾备验证）**：
  - 空环境一键拉起中心 `deploy/docker-compose.yml`（`postgres` 默认仅绑定 `127.0.0.1:5432`）配合宿主机清单端到端走通 `UC-01 ~ UC-06`；
  - 在明确一致性时点执行 `backup_restore.sh`（对齐 `/opt/njudilab/deploy` 与 `-p deploy`）备份 PostgreSQL + `/data/files`（及独立保存的 `CREDENTIAL_ENC_KEY`），在干净空环境完整恢复后验证既有提交 PDF/源码、成绩快照可读，且独立密钥可正确解密既有 SSH 与 ClickHouse 凭据。
