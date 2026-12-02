CREATE TABLE experiments (
    id                  BIGSERIAL PRIMARY KEY,
    category            VARCHAR(64) NOT NULL,
    title               VARCHAR(128) NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    markdown_content    TEXT NOT NULL DEFAULT '',
    pdf_path            VARCHAR(255) NOT NULL DEFAULT '',
    pdf_filename        VARCHAR(255) NOT NULL DEFAULT '',
    attachment_path     VARCHAR(255) NOT NULL DEFAULT '',
    attachment_filename VARCHAR(255) NOT NULL DEFAULT '',
    eval_mode           VARCHAR(16) NOT NULL DEFAULT 'BOTH'
                        CHECK (eval_mode IN ('ONLINE', 'OFFLINE', 'BOTH')),
    auto_max_score      NUMERIC(6,2) NOT NULL DEFAULT 60.00 CHECK (auto_max_score >= 0),
    manual_max_score    NUMERIC(6,2) NOT NULL DEFAULT 40.00 CHECK (manual_max_score >= 0),
    score_cap           NUMERIC(6,2) CHECK (score_cap IS NULL OR score_cap > 0),
    deadline            TIMESTAMPTZ,
    -- 仅建可空列；阶段四迁移 test_units 后再通过 ALTER TABLE 添加外键约束
    test_unit_id        BIGINT NULL,
    archived            BOOLEAN NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_experiments_category_archived ON experiments(archived, category, id);
