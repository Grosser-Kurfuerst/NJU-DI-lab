CREATE TABLE course_roster (
    id          BIGSERIAL PRIMARY KEY,
    student_id  VARCHAR(32) NOT NULL UNIQUE,
    real_name   VARCHAR(64) NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE users (
    id            BIGSERIAL PRIMARY KEY,
    student_id    VARCHAR(32) NOT NULL UNIQUE,
    real_name     VARCHAR(64) NOT NULL,
    username      VARCHAR(64) NOT NULL,
    email         VARCHAR(128) NOT NULL DEFAULT '',
    password_hash TEXT,
    auth_source   VARCHAR(16) NOT NULL DEFAULT 'LOCAL'
                  CHECK (auth_source IN ('LOCAL', 'NJU_SSO')),
    role          VARCHAR(16) NOT NULL DEFAULT 'STUDENT'
                  CHECK (role IN ('STUDENT', 'TA', 'ADMIN')),
    auth_version  INT NOT NULL DEFAULT 1 CHECK (auth_version >= 1),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_users_local_password
        CHECK (auth_source <> 'LOCAL' OR (password_hash IS NOT NULL AND length(password_hash) > 0))
);

CREATE TABLE lab_groups (
    id                  BIGSERIAL PRIMARY KEY,
    group_no            INT NOT NULL UNIQUE CHECK (group_no > 0),
    name                VARCHAR(64) NOT NULL,
    leader_id           BIGINT REFERENCES users(id) ON DELETE SET NULL,
    locked              BOOLEAN NOT NULL DEFAULT FALSE,
    expected_watermarks JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE lab_group_members (
    id             BIGSERIAL PRIMARY KEY,
    group_id       BIGINT NOT NULL REFERENCES lab_groups(id) ON DELETE CASCADE,
    user_id        BIGINT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    default_weight NUMERIC(5,2) NOT NULL DEFAULT 1.00,
    joined_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_lab_group_members_group_id ON lab_group_members(group_id);
