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
