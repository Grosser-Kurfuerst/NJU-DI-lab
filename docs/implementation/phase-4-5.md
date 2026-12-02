# 阶段四、五详细实现方案（M3：连接预检、双模自动评测、在线批阅与成绩导出）

| 文档属性 | 内容 |
| --- | --- |
| **文档版本** | v1.0 |
| **所属里程碑** | M3（合并实施系统设计中的阶段四 + 阶段五，按方案 B 推进） |
| **设计依据** | [需求文档（v1.2）](../requirements.md) · [系统设计文档（v2.3）](../system-design.md) · [阶段一、二实现方案（v1.1）](phase-1-2.md) · [阶段三实现方案（v1.0）](phase-3.md) |
| **适用范围** | 编码前可直接据以开发规则管理、ClickHouse 同步预检、双模提交与 DB 事实队列评测引擎、全宽 PDF 批阅、名册基准成绩导出与生产部署交付 |

---

## 一、实施范围与跨阶段衔接点

### 1.1 本里程碑覆盖需求
- **阶段四**：`FR-05.1`、`FR-05.2`、`FR-06.1`、`FR-06.2`、`FR-06.3`、`FR-06.4`、`FR-02.2`（提交自动锁组）；约束与非功能：`C-02`（零外部队列）、`C-04`（在线/离线双模同满分）、`NFR-01`（预检总预算 ≤ 3s；10 组并发下纯执行 ≤ 5s、P95 端到端 ≤ 15s）、`NFR-02`（固定端口防 SSRF、`readonly=1`、凭据加密、文件归属校验）、`NFR-03`（重启恢复、单 SQL 隔离、15s 硬预算独立写回终态）、`NFR-04`（`CheckStrategy` 插件化）。
- **阶段五**：`FR-07.1`、`FR-07.2`、`FR-07.3`；约束与非功能：`C-06`（默认统一总分 + 个人系数预留）、`NFR-02`（报告/源码下载鉴权）、`NFR-04`（零迁表扩展）、`NFR-05`（生产 Compose 一键部署与备份恢复验证）。

### 1.2 与 M1/M2 的代码衔接点
1. 补齐阶段二延后的 `experiments.test_unit_id -> test_units(id)` 外键约束；
2. 注入真实 `SubmissionChecker` 到 `ExperimentService`（已有提交的实验 `DELETE` 自动转为 `archived = true`）；
3. 注入真实 `SubmissionGroupProtector` 到 `GroupService`（已有提交的小组禁止手动解锁、末人退组解散空组与后台删空组）；
4. 预检与在线探针唯一调用 M2 的 `envprovider.ResolveClickHouseEndpoint(ctx, groupID)`；
5. 提交文件与批阅报告/源码复用 M1 的 `filestore` 与 `PdfViewer.vue`，并在 M2 的 `MyEnv.vue` 容器控制台同步挂载 `ChPingButton.vue`。

---

## 二、新增依赖与工程目录增量清单

### 2.1 新增 Go 依赖
- `github.com/ClickHouse/clickhouse-go/v2`（或基于 Go 标准库 `net/http` 的受控 ClickHouse HTTP 协议客户端——**推荐直接封装基于标准库 `net/http` 的轻量 ClickHouse HTTP JSONEachRow 客户端**，原因：彻底掌控 `Proxy: nil`、禁重定向、`readonly=1` URL 参数、`max_execution_time=3`、`max_result_rows=1000` 与 3s/5s 精确超时，且体积更小、与 `base+1` HTTP 端口天然契合！）
- `modernc.org/sqlite`（纯 Go 无 CGO 内存 SQLite 驱动）
- 已在 M1 引入的 `github.com/xuri/excelize/v2`（复用导出 `.xlsx` 成绩单）

### 2.2 新增/改动文件清单

```txt
njudilab/
├── migrations/
│   └── 0004_phase4_5_judge_and_review.sql   # test_units, test_unit_snapshots, submissions + experiments FK
├── internal/
│   ├── model/judge.go                       # TestUnit, TestUnitSnapshot, Submission 实体（显式 TableName()）
│   ├── judge/
│   │   ├── types.go                         # CheckRule, Assertion, CheckResultItem, JudgeSummary DTO
│   │   ├── assertion.go                     # AssertionEvaluator (eq/range/not_empty/set_equals, NULL/精度语义)
│   │   ├── ch_http_client.go                # 受控 ClickHouse HTTP 客户端（禁代理/重定向、readonly=1、参数化查询）
│   │   ├── ch_ping.go                       # 同步预检（整次 3s 预算 + 同组 3s 限流）
│   │   ├── strategy_watermark.go            # WatermarkStrategy（公共，诊断严禁回显完整答案）
│   │   ├── strategy_ch_probe.go             # ClickHouseProbeStrategy（在线只读 SQL）
│   │   ├── strategy_csv_sqlite.go           # OfflineCsvStrategy（每任务独立 sql.DB :memory: 流式参数化导入）
│   │   ├── runner.go                        # JudgeRunner 函数组合（15s 硬总预算、单 SQL 3s、独立短 ctx 写回终态）
│   │   └── worker_pool.go                   # 启动恢复 TESTING + DB SKIP LOCKED 循环领取 + chan 唤醒
│   ├── service/
│   │   ├── testunit_service.go              # TestUnit CRUD、发布校验与不可变快照落库
│   │   ├── submission_service.go            # 双模提交、截止校验、文件落盘、最高分自动选 is_final
│   │   ├── review_service.go                # 全量小组进度、set-final、带 run_seq 批阅、同生双归属冲突拦截
│   │   └── grade_export_service.go          # course_roster 左连接全班成绩计算与 CSV/XLSX 导出
│   └── api/
│       ├── judge_handler.go                 # /api/judge/{ping-clickhouse,run,result/:id} 与提交接口
│       ├── admin_testunit_handler.go        # /api/admin/test-units/*
│       └── admin_review_handler.go          # /api/admin/experiments/:id/{submissions,export-grades} 与批阅接口
├── web/src/
│   ├── api/{submission.ts,review.ts}
│   ├── composables/usePolling.ts            # TESTING 1s / QUEUED 3s 自动轮询，组件卸载自动清理
│   ├── components/
│   │   ├── ChPingButton.vue                 # 预检按钮（同时挂入 MyEnv.vue 与 SubmitDialog.vue）
│   │   ├── SubmitDialog.vue                 # 双模提交弹窗（在线免 IP/端口；离线动态 CSV 槽位 + 导表命令 + 进度条）
│   │   ├── JudgeResultModal.vue             # 客观总分、通过/失败统计、仅看失败项筛选与逐项诊断
│   │   └── TestUnitEditor.vue               # JSON 规则编辑器与格式校验
│   └── views/
│       ├── SubmissionList.vue               # 本组提交历史、最高分正式版徽章、开始测试/重测与查看结果
│       └── admin/
│           ├── SubmissionProgress.vue       # 全量小组进度总览与未交/待批筛选 + 成绩单导出按钮
│           └── SubmissionReview.vue         # 全宽 PdfViewer + 顶部/底部常驻批阅栏（切版/看明细/打分/调系数/下源码）
└── deploy/
    ├── docker-compose.yml                   # 补齐生产 Nginx 配置、CREDENTIAL_ENC_KEY 与 JUDGE_WORKERS
    └── scripts/backup_restore.sh            # PostgreSQL pg_dump + /data/files 配套备份与恢复脚本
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

-- 不可变规则快照：评测入队时绑定 (test_unit_id, version)，重启恢复前后规则严格一致
CREATE TABLE test_unit_snapshots (
    id           BIGSERIAL PRIMARY KEY,
    test_unit_id BIGINT NOT NULL REFERENCES test_units(id) ON DELETE CASCADE,
    version      INT NOT NULL CHECK (version >= 1),
    payload      JSONB NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (test_unit_id, version)
);

-- 补齐阶段二延后的外键约束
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
    test_unit_id            BIGINT REFERENCES test_units(id) ON DELETE RESTRICT,
    test_unit_version       INT,
    run_seq                 INT NOT NULL DEFAULT 0 CHECK (run_seq >= 0),
    test_status             VARCHAR(24) NOT NULL DEFAULT 'NOT_TESTED'
                            CHECK (test_status IN ('NOT_TESTED', 'QUEUED', 'TESTING', 'PASSED', 'PARTIAL_PASSED', 'FAILED', 'SYSTEM_ERROR')),
    queued_at               TIMESTAMPTZ,
    started_at              TIMESTAMPTZ,
    judged_at               TIMESTAMPTZ,
    auto_score              NUMERIC(6,2) NOT NULL DEFAULT 0.00,
    validation_results      JSONB NOT NULL DEFAULT '[]'::jsonb,
    graded_auto_score       NUMERIC(6,2),                             -- 批阅固化客观分
    graded_run_seq          INT,                                      -- 批阅固化 run_seq
    graded_results_snapshot JSONB,                                    -- 批阅固化逐项明细
    manual_score            NUMERIC(6,2),
    bonus_score             NUMERIC(6,2) NOT NULL DEFAULT 0.00,
    review_comment          TEXT NOT NULL DEFAULT '',
    reviewer_id             BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at             TIMESTAMPTZ,                              -- NULL=未批阅，非 NULL=已批阅（区分 0 分与未批）
    member_snapshot         JSONB,                                    -- 批阅固化成员数组 [{ user_id, student_id, real_name, weight, offset }]
    member_adjustments      JSONB NOT NULL DEFAULT '{}'::jsonb,       -- { "<user_id>": { weight, offset } }
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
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

---

## 四、后端核心模块详细设计

### 4.1 `TestUnit` 规则结构与发布校验（`internal/service/testunit_service.go`）

- **声明式规则 JSON 约定**：
  ```json
  {
    "expected_tables": ["pri_cust_contact_info", "dm_v_tr_etc_mx"],
    "watermark_rule": {
      "check_id": "wm_group_verify",
      "title": "Kafka 专属水印核验",
      "score": 10,
      "min_match_ratio": 1.0
    },
    "online_rules": [
      {
        "check_id": "ch_offline_tables_count",
        "title": "10 张离线表存在性与行数核验",
        "score": 10,
        "sql": "SELECT count() AS cnt FROM system.parts WHERE database = {db:String} AND active = 1 AND table IN (...)",
        "assertion": { "op": "range", "column": "cnt", "min": 10, "max": 10 }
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
          "check_id": "ch_offline_tables_count",
          "title": "10 张离线表存在性与行数核验",
          "score": 10,
          "sql": "SELECT COUNT(*) AS cnt FROM tables_summary WHERE row_count > 0",
          "assertion": { "op": "range", "column": "cnt", "min": 10, "max": 10 }
        }
      ]
    }
  }
  ```
- **发布校验规则**：
  - 所有 `check_id` 在同一模式内唯一；若实验允许 `BOTH`，`online_rules` 与 `offline_slots_and_rules.rules` 的 **`check_id` 集合与对应分值必须完全一致**，且 `watermark_rule.score + sum(rules.score) == experiment.auto_max_score`（保障在线/离线同满分）；
  - 离线槽位 `table_name` 与 `column.name` 必须匹配正则 `^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`（仅管理员定义，严禁来自学生输入）；
  - 每次更新 `TestUnit` 在同一事务内递增 `version` 并写入一条不可变 `test_unit_snapshots`。
- **关于 `system.parts` 行数校验前置约定**：在线规则使用 `system.parts` 时，SQL 必须显式限定 `database = {db:String}`、`active = 1` 与目标表清单，并对“缺表”与“存在但 0 行”分开断言；阶段四编码验收前须使用课程真实 DDL（MergeTree 引擎族）、学生只读账号及同一份导出样例核对在线与离线逐项结果一致。

### 4.2 受控 ClickHouse HTTP 客户端与同步预检（`internal/judge/ch_http_client.go` & `ch_ping.go`）

- **安全 HTTP 客户端配置**：
  - 使用独立 `http.Transport{ Proxy: nil, DisableKeepAlives: true }`（彻底禁用环境代理防 SSRF）；
  - `http.Client.CheckRedirect` 返回固定错误（彻底禁止 3xx 跳转至内网其他主机）；
  - 端点唯一来源于 `envprovider.ResolveClickHouseEndpoint(ctx, groupID)`，请求 URL 固定为 `http://<ep.Host>:<ep.HTTPPort>/?default_format=JSONEachRow&readonly=1&max_execution_time=3&max_result_rows=1000`；
  - 认证使用 `X-ClickHouse-User` / `X-ClickHouse-Key` 与 `X-ClickHouse-Database` 请求头，库名在查询 `system.tables` 时使用 ClickHouse HTTP 参数绑定 `param_db=<db>`（配合 `{db:String}` 占位符），严禁字符串拼接。
- **同步预检（`POST /api/judge/ping-clickhouse`）**：
  - 进程内按 `groupID` 做 `3s` 防刷冷却限流（超频返回 `429`）；
  - 整次请求共享 `ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)`；
  - 依次执行 3 步并在任意失败点立即返回结构化诊断（**零 DB 写操作、不产生提交**）：
    1. **连通与认证**：`SELECT version() AS ver`；若 TCP 拨号/EOF/Reset 失败返回 `{ ok: false, stage: "CONNECT", message: "无法连接到本组 ClickHouse HTTP 评测口", hint: "请排查容器内 ClickHouse 服务是否已启动、且 config.xml 已配置 listen_host 0.0.0.0" }`；若 HTTP `401/403` 或认证报错返回 `{ ok: false, stage: "AUTH", message: "凭据认证失败或数据库无权限" }`；
    2. **表名核对**（当请求传入 `experiment_id` 且实验已绑定 `test_unit` 时）：查询 `SELECT name FROM system.tables WHERE database = {db:String}` 与 `expected_tables` 比对，返回 `{ ok: true, stage: "TABLES", version, matched_count, total_expected, missing_tables }`。

### 4.3 双模提交与截止/最高分规则（`internal/service/submission_service.go`）

- **提交校验与文件落盘**：
  1. 校验实验存在、未归档、当前模式在 `experiment.eval_mode` 允许范围内、且 **`deadline == nil || time.Now().Before(*deadline)`**（超期学生提交返回 `403` `40303` `已超过实验截止时间，无法提交`）；
  2. 在线模式校验本组已开通环境（或已配置静态端点），离线模式**允许完全未开通托管容器的小组提交**；
  3. 请求总上限通过 `http.MaxBytesReader` 提前限制（覆盖报告 PDF ≤ 50MB + 源码 ZIP ≤ 100MB + 水印 TXT ≤ 2MB + 离线 CSV 合计 ≤ 20MB + multipart 开销，Nginx `client_max_body_size` 设为 `210m`）；
  4. 先在事务外将全部文件流式写入 `.tmp/` 并校验扩展名与魔数（PDF `%PDF-`、源码 `.zip`/`.tar.gz`、水印与 CSV 为合法 UTF-8 文本），随后在短事务内：
     - 锁 `lab_groups` 行（`FOR UPDATE`），插入 `submissions`（独立 ID，`ch_auth_params_enc` 用 AES-256-GCM 加密，初始 `test_status = 'NOT_TESTED'`）；
     - 原子 `os.Rename` 将临时文件移入 `${FILE_STORAGE_DIR}/submissions/{exp_id}/{group_id}/{sub_id}/`；
     - 调用 M1 公共 `LockGroupTx(tx, groupID)` 锁定小组；
     - 若该组该实验此前尚无任何 `is_final = true` 的记录，则将本次提交置为 `is_final = true`（若有已有 `is_final` 记录则暂保持原高分/人工指定版，等本次评测完成后再按最高分规则比较）。
     - 若事务失败，自动清理 `.tmp/` 及本 `sub_id` 目录。

### 4.4 DB 事实队列、Worker Pool 与三类 `CheckStrategy`（`internal/judge/`）

1. **触发测试与入队（`POST /api/judge/run`）**：
   - 学生触发时强制校验 `deadline == nil || time.Now().Before(*deadline)`（**超期后学生侧统一禁止 `NOT_TESTED` 首次测试与重测**，返回 `40303`）；`TA`/`ADMIN` 不受截止时间限制；
   - 校验实验已绑定 `test_unit_id` 并读取其最新 `version`（确保对应快照存在）；
   - 执行原子条件更新：
     ```sql
     UPDATE submissions
     SET test_status = 'QUEUED',
         run_seq = run_seq + 1,
         test_unit_id = $1,
         test_unit_version = $2,
         queued_at = NOW(),
         started_at = NULL,
         judged_at = NULL,
         updated_at = NOW()
     WHERE id = $3
       AND test_status IN ('NOT_TESTED', 'PASSED', 'PARTIAL_PASSED', 'FAILED', 'SYSTEM_ERROR')
     RETURNING run_seq;
     ```
     若影响 0 行则返回 `409`（`40909` `当前提交正在排队或评测中，请勿重复触发`）；提交后向带缓冲唤醒通道 `wakeCh` 非阻塞发送信号。
2. **单活启动恢复与循环领取（`worker_pool.go`）**：
   - 后端启动接 HTTP 流量前执行：`UPDATE submissions SET test_status = 'QUEUED', queued_at = COALESCE(queued_at, NOW()) WHERE test_status = 'TESTING'`，并立即向 `wakeCh` 发送唤醒；
   - 默认启动 `JUDGE_WORKERS = 6` 个 Worker Goroutine；任一 Worker 被 `wakeCh` 唤醒（或兜底每 5s 定时器唤醒）后，**循环执行领取直到库内无 `QUEUED` 记录**：
     ```sql
     UPDATE submissions
     SET test_status = 'TESTING', started_at = NOW(), updated_at = NOW()
     WHERE id = (
         SELECT id FROM submissions
         WHERE test_status = 'QUEUED'
         ORDER BY queued_at ASC, id ASC
         FOR UPDATE SKIP LOCKED
         LIMIT 1
     )
     RETURNING *;
     ```
3. **函数组合执行器与超时硬预算（`runner.go`）**：
   - 按 `submission.test_unit_id + test_unit_version` 从 `test_unit_snapshots` 读取不可变规则；若快照损坏或配置非法，直接写 `SYSTEM_ERROR`（与有效作业得 `0` 分明确区分）；
   - 建立整次任务硬总预算：`taskCtx, cancel := context.WithTimeout(poolCtx, 15*time.Second)`（`defer cancel()`）；
   - 按模式编排策略（**绝不对离线提交执行 ClickHouse 策略**）：
     - **公共 `WatermarkStrategy`**：按行读取小组 `watermark.txt`（trim、去空行），与 `lab_groups.expected_watermarks` 比对；结果明细仅返回 `{ matched_count, expected_count, status, message }`，**严禁在任何字段中返回预期水印原文**；
     - **在线 `ClickHouseProbeStrategy`**：解密 `ch_auth_params_enc`，通过 `ResolveClickHouseEndpoint` 获取固定 `base+1`，逐条在 `sqlCtx := context.WithTimeout(taskCtx, 3*time.Second)` 下以 `readonly=1` 执行规则 SQL，交给 `AssertionEvaluator` 判定；单条超时或表异常仅记该项 `FAIL`（0 分 + 诊断），继续下一条；
     - **离线 `OfflineCsvStrategy`**：
       - **严格任务隔离**：每次任务独立调用 `db, err := sql.Open("sqlite", ":memory:")`，立即 `db.SetMaxOpenConns(1)` 并 `defer db.Close()`（彻底杜绝共享连接池归还 `:memory:` 导致跨组串数据）；
       - 遍历管理员规则定义的 `slots`：按固定 `table_name` 与 `columns` 类型生成 DDL（标识符均已发布校验，零用户输入拼接）；`encoding/csv` 流式逐行读取学生 CSV，校验表头必需列完整与行数 ≤ `slot.max_rows`（总行数 ≤ `200,000`），开启 SQLite 事务用参数化 `INSERT INTO ... VALUES (?, ?, ...)` 批量导入；
       - 在同一 `db` 上逐条在 `sqlCtx := context.WithTimeout(taskCtx, 3*time.Second)` 下执行离线 SQLite SQL 并交给 `AssertionEvaluator` 判定。
   - **`AssertionEvaluator` 统一比较语义**：明确 `NULL` 与空字符串 `""` 区分处理、`float_tolerance` 默认 `1e-4`、`set_equals` 忽略顺序并可配是否去重。
   - **预算耗尽与独立上下文写回终态**：
     - 任一时刻检测到 `taskCtx.Err() != nil`，立即停止后续规则，将当前进行中项与全部剩余项标为 `TIMEOUT`（得分 `0`，诊断 `评测总预算(15s)耗尽`）；
     - 终态判定：基础设施/规则异常 → `SYSTEM_ERROR`；全项通过 → `PASSED`；部分通过 → `PARTIAL_PASSED`；全项失败/超时 → `FAILED`；
     - **使用独立未取消的短上下文** `writeCtx, wCancel := context.WithTimeout(context.Background(), 3*time.Second)` 开启短事务：
       1. `UPDATE submissions SET test_status=$1, auto_score=$2, validation_results=$3, judged_at=NOW(), updated_at=NOW() WHERE id=$4 AND run_seq=$5`（`run_seq` 匹配才写入，防旧运行覆盖）；
       2. 在同一事务内对 `lab_groups` 加 `FOR UPDATE` 锁，检查该组该实验是否已有 `final_manual_selected = true` 或 `reviewed_at IS NOT NULL` 的提交；**若尚无人工指定/已批阅记录，则自动查询该组截止前全部提交中 `auto_score DESC, created_at DESC, id DESC` 排名第一者，将其置为唯一 `is_final = true`**（实现“默认按最高分计分”）。

### 4.5 在线批阅、防串分、防双归属与名册基准成绩导出（`review_service.go` & `grade_export_service.go`）

1. **全量小组进度总览（`GET /api/admin/experiments/:id/submissions`）**：
   - 以 `lab_groups` 为左表，左连接该实验 `is_final = true` 的提交（及该组提交总数），支持筛选 `all` / `not_submitted` / `pending_review` / `reviewed`，确保零提交小组清晰可见。
2. **手动切换正式计分版（`POST /api/admin/submissions/:id/set-final`）**：
   - 事务内锁小组行 `FOR UPDATE`，将该组该实验原 `is_final = true` 置为 `false`，将目标提交置为 `is_final = true, final_manual_selected = true`。
3. **保存评分（`POST /api/admin/submissions/:id/review`）**：
   - 请求体：`{ expected_run_seq, manual_score, bonus_score, review_comment, member_adjustments?, claim_student_ids? }`；
   - 校验 `manual_score ∈ [0, experiment.manual_max_score]`；
   - 事务内依次获取：① 实验级批阅咨询锁 `pg_advisory_xact_lock(hashtext(fmt.Sprintf("exp_review_%d", expID)))`；② 目标小组行锁 `FOR UPDATE`；
   - **防并发重测串分**：校验提交当前 `run_seq == req.ExpectedRunSeq` 且 `test_status` 不为 `QUEUED`/`TESTING`（否则返回 `409` `40910` `该提交的自动评测结果已更新，请刷新页面核对后再保存评分`）；
   - **防批后调组同生双归属**：读取当前小组成员列表构建候选 `member_snapshot`；扫描同实验其他已批阅提交（`reviewed_at IS NOT NULL AND id <> sub.ID`）的 `member_snapshot`：
     - 若发现某 `student_id` 已在另一已批小组中存在且未在 `req.ClaimStudentIDs` 中显式声明归属：直接返回 `409`（`40911`），并在 `details.conflicts` 中返回 `[{ student_id, real_name, previous_group_no, previous_submission_id }]`，由前端弹窗交由助教勾选明确归属；
     - 若助教已通过 `claim_student_ids` 明确指定改归本组，在同一事务内从原已批提交的 `member_snapshot` 中移除该学号并写入本组快照；若助教选择保留原组，则本组快照排除该学号；
   - 同事务将该提交置为唯一 `is_final = true, final_manual_selected = true`，固化 `graded_auto_score = sub.AutoScore`、`graded_run_seq = sub.RunSeq`、`graded_results_snapshot = sub.ValidationResults`、`member_snapshot`、`manual_score`、`bonus_score`、`review_comment`、`reviewer_id`、`reviewed_at = NOW()`。
4. **名册基准全班成绩单导出（`GET /api/admin/experiments/:id/export-grades?format=csv|xlsx`）**：
   - 单次只读查询读取：`course_roster` 全表、已注册 `users`、当前 `lab_group_members` + `lab_groups`、该实验全部 `is_final = true` 及已批阅 `submissions`；
   - 按 `course_roster` 每位学生推导归属与状态（优先级严格确定）：
     1. 优先匹配已批阅提交的 `member_snapshot` 中的 `student_id` → 状态 `已批阅`，组总分 `raw = graded_auto_score + manual_score + bonus_score`（若 `experiment.score_cap != nil` 则 `min(raw, score_cap)`），个人最终分 `round(group_total * weight + offset, 2)`；
     2. 否则按 `users` 与当前组归属判断：
        - 未在 `users` 注册 → 状态 `未注册`（分值列留空）；
        - 已注册未入组 → 状态 `未入组`（分值列留空）；
        - 已入组但无提交 → 状态 `未提交`（分值列留空）；
        - 有提交但 `test_status IN ('NOT_TESTED','QUEUED','TESTING')` → 状态 `未测试`；
        - 已完成自动评测但 `reviewed_at IS NULL` → 状态 `未批阅`（输出 `auto_score`，总分列留空）；
   - 导出列：`学号, 姓名, 状态, 组号, 评测模式, 自动评测分, 主观批阅分, 加分, 个人权重, 个人加减分, 最终成绩, 助教评语`；CSV 含 UTF-8 BOM（Excel 打开不乱码），XLSX 使用 `excelize` 生成。

---

## 五、REST API 接口契约（新增 15 个端点）

| Method & Path | 角色 | 请求参数 | 核心响应 / 说明 |
| --- | --- | --- | --- |
| `POST /api/judge/ping-clickhouse` | `STUDENT` | `{ database, username, password, experiment_id? }` | 同步预检（整次 3s + 3s 限流），零写库，返回连通/认证/表名诊断 |
| `POST /api/experiments/:id/submit` | `STUDENT` | `multipart/form-data`（`used_eval_mode`, `report`, `code`, `watermark`, 在线凭据或离线 `csv_*` 槽位） | 超期 `40303`；落盘 + 锁组；`201` 返回提交摘要 |
| `GET /api/submissions/group` | `STUDENT` | Query: `experiment_id?` | 返回本组提交历史（含 `is_final` 标志、状态、得分、助教评语；不含加密凭据） |
| `POST /api/judge/run` | 已登录 | `{ submission_id }` | 学生超期禁测（`40303`）；条件入队返回 `{ submission_id, run_seq, test_status: "QUEUED" }`，并发重复 `40909` |
| `GET /api/judge/result/:submissionId` | 已登录 | 无 | 校验归属组（或 `TA`/`ADMIN`）；返回状态、`run_seq`、客观分与逐项诊断明细（不含水印预期原文） |
| `GET /api/submissions/:id/report` | 已登录 | 无（支持 `Range`） | 校验本组成员或 `TA`/`ADMIN`（非本组学生 `403`）；`http.ServeContent` 流式返回 PDF（`200`/`206`） |
| `GET /api/submissions/:id/code` | 已登录 | 无 | 校验本组成员或 `TA`/`ADMIN`（非本组学生 `403`）；流式下载源码包 |
| `GET /api/admin/test-units` | `ADMIN` | 无 | 获取全部测试单元列表 |
| `POST /api/admin/test-units` | `ADMIN` | `TestUnit` JSON | 校验同构 `check_id`、表/列名正则后创建并写首版快照（`201`） |
| `PUT /api/admin/test-units/:id` | `ADMIN` | `TestUnit` JSON | 校验通过后递增 `version` 并写入新快照 |
| `PUT /api/admin/experiments/:id/test-unit` | `ADMIN` | `{ test_unit_id }` | 校验规则满分之和等于 `experiment.auto_max_score` 后绑定 |
| `GET /api/admin/experiments/:id/submissions` | `TA`/`ADMIN` | Query: `status` (`all`/`not_submitted`/`pending_review`/`reviewed`), `keyword` | 全量小组进度与各组全部历史提交列表 |
| `POST /api/admin/submissions/:id/set-final` | `TA`/`ADMIN` | 无 | 手动切换/指定该提交为本组正式计分版 |
| `POST /api/admin/submissions/:id/review` | `TA`/`ADMIN` | `{ expected_run_seq, manual_score, bonus_score, review_comment, member_adjustments?, claim_student_ids? }` | 校验 `run_seq`（`40910`）与同生双归属（`40911`），固化分数与成员快照 |
| `GET /api/admin/experiments/:id/export-grades` | `TA`/`ADMIN` | Query: `format=csv\|xlsx` | 二进制流导出以 `course_roster` 为基准的全班成绩单 |

*(注：学生与助教共享 `/api/submissions/:id/{report,code}` 受控读取端点，后端统一按“本组成员或 `TA`/`ADMIN`”鉴权，避免重复路由。)*

---

## 六、前端核心页面与交互要点

1. **`ChPingButton.vue`（双入口复用）**：挂载在 `MyEnv.vue`（不含 `experiment_id`，验证连通与 `version()`）与 `SubmitDialog.vue` 在线 Tab（传入 `experiment_id`，额外返回目标表匹配数与缺失表清单），按钮内置 3s 防连点倒计时。
2. **`SubmitDialog.vue`**：根据 `experiment.eval_mode` 渲染在线/离线 Tab；在线 Tab 免填 IP/端口，离线 Tab 动态渲染 `slots` 文件选择器与一键复制标准导表命令；上传展示进度条。
3. **`SubmissionList.vue` & `JudgeResultModal.vue`**：使用 `usePolling.ts`（`TESTING` 1s / `QUEUED` 3s，组件卸载自动 `clearInterval`）；列表高亮展示当前最高分正式计分版（`is_final`）；结果弹窗提供“仅看失败项”开关与逐项诊断原因。
4. **`admin/SubmissionReview.vue`（非分屏全宽阅读）**：
   - 主区域 100% 宽度嵌入 `PdfViewer.vue`（复用阶段二 Range 分段预览组件）；
   - 页面顶部常驻工具栏（组号、历史提交版本切换器 +“设为正式版”按钮、一键下载源码包按钮、展开客观得分明细抽屉）；
   - 页面底部常驻固定打分栏（自动分只读展示、主观分/加分/评语表单、可折叠“组员个人系数微调”面板、保存评分按钮）；提交时自动携带当前展示的 `run_seq`，遇 `40910` 提示刷新最新客观分，遇 `40911` 弹出冲突归属裁定确认框。

---

## 七、更改规模预估、子步规划与验收标准

### 7.1 更改规模预估
- Go 后端（迁移 + `judge` + `service` + `api`）：~18 个文件，2,000 ~ 2,600 行；
- 前端（`web/src/` 新增组件与视图）：~10 个文件，1,400 ~ 1,900 行；
- 生产部署与备份恢复脚本（`deploy/`）：2 个文件，120 ~ 180 行；
- **M3 总计**：约 **30 个文件，3,520 ~ 4,680 行**。

### 7.2 内部子步与验收标准

- **子步 M3-1（迁移、规则管理与连接预检）**：
  - 完成 `0004` 迁移（补齐 `experiments.test_unit_id` 外键）、`TestUnit` CRUD 与快照、`ch_http_client.go` 与 `ping-clickhouse`；
  - 验收：空库与已有 M1/M2 数据的库均可平滑升级至 `0004`；用课程真实 DDL 与学生只读账号核对 `system.parts` 与离线导出数据一致；预检整次耗时 ≤ 3s、零提交记录、准确区分连通失败/认证失败/缺失表名。
- **子步 M3-2（双模提交、DB 事实队列与三类策略）**：
  - 完成 `submission_service.go`、接入 `SubmissionChecker` & `SubmissionGroupProtector`、`worker_pool.go`、`runner.go` 与三类策略；
  - 验收：
    1. **无容器小组**可正常完成离线提交并触发锁组；两组连续上传同名表不同数据的离线 CSV 互不串数据；
    2. 在线与离线对同一份含刻意脏数据/缺列样本产出一致逐项得分与相同满分，水印诊断不泄漏预期原文；
    3. 多次评测后自动取 `auto_score` 最高版为 `is_final`；超期后学生提交、首次测试与重测均返回 `40303`；
    4. 单条 SQL 3s 超时不中断其余项，总预算 15s 耗尽后独立上下文成功落库终态不卡 `TESTING`；模拟“入队后重启”与“执行中途重启”均确定恢复；并发重触发返回 `40909`；
    5. **压测验收**：分别对在线、离线模式以 **10 组并发**同时触发典型作业三规则（1 水印 + 10 SQL、CSV ≤ 20MB），按“入队 → 领取 → 终态落库”三点计时，验证纯执行 ≤ 5s、P95 端到端 ≤ 15s。
- **子步 M3-3（全宽 PDF 批阅、成绩导出与前端联调）**：
  - 完成 `review_service.go`、`grade_export_service.go` 及全部 M3 前端页面（同步将 `ChPingButton.vue` 挂入 `MyEnv.vue`）；
  - 验收：
    1. 全宽 PDF 翻页与源码下载流畅，非本组学生越权访问他人报告/源码返回 `403`；
    2. 模拟助教打开批阅页后同组重测，提交旧 `run_seq` 被 `40910` 拦截；
    3. 用涵盖“未注册、未入组、零提交、未测试、未批阅、已批零分、多版本最高分选取、批后调组且两组先后批阅冲突裁定、个人系数微调”的测试名册逐人核对 CSV/XLSX 成绩单，学号、真名、状态与折算得分 100% 准确。
- **子步 M3-4（全栈生产交付与灾备验证）**：
  - 验收：中心服务从空环境通过 `deploy/docker-compose.yml` 一键拉起，配合按清单初始化的实验宿主机端到端走通 `UC-01 ~ UC-06`；执行 `backup_restore.sh` 完成一次 PostgreSQL + `/data/files` 配套备份与空库恢复验证，恢复后既有报告 PDF、源码与成绩全部可读无损。
