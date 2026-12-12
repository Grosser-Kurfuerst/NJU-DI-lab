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
