CREATE TABLE lab_hosts (
    id                     BIGSERIAL PRIMARY KEY,
    name                   VARCHAR(64) NOT NULL UNIQUE,
    ip                     VARCHAR(64) NOT NULL,
    public_ip              VARCHAR(64) NOT NULL,
    docker_port            INT NOT NULL DEFAULT 2376 CHECK (docker_port BETWEEN 1 AND 65535),
    tls_cert_dir           VARCHAR(255) NOT NULL DEFAULT '',
    gateway_container      VARCHAR(64) NOT NULL DEFAULT 'lab-stream-gateway',
    gateway_conf_dir       VARCHAR(255) NOT NULL DEFAULT '/etc/nginx/gateway',
    base_image             VARCHAR(128) NOT NULL DEFAULT 'lab-base:ubuntu2204-v1',
    managed                BOOLEAN NOT NULL DEFAULT TRUE,
    max_groups             INT NOT NULL DEFAULT 13 CHECK (max_groups > 0),
    allowed_group_range    VARCHAR(64),
    cpu_limit_cores        INT NOT NULL DEFAULT 4 CHECK (cpu_limit_cores > 0),
    memory_limit_mb        INT NOT NULL DEFAULT 4096 CHECK (memory_limit_mb >= 512),
    enabled                BOOLEAN NOT NULL DEFAULT TRUE,
    desired_config_version INT NOT NULL DEFAULT 0 CHECK (desired_config_version >= 0),
    applied_config_version INT NOT NULL DEFAULT 0 CHECK (applied_config_version >= 0),
    last_applied_snapshot  JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (ip, docker_port)
);

CREATE TABLE group_environments (
    id                  BIGSERIAL PRIMARY KEY,
    group_id            BIGINT NOT NULL UNIQUE REFERENCES lab_groups(id) ON DELETE RESTRICT,
    host_id             BIGINT NOT NULL REFERENCES lab_hosts(id) ON DELETE RESTRICT,
    container_id        VARCHAR(128) NOT NULL DEFAULT '',
    container_name      VARCHAR(128) NOT NULL DEFAULT '',
    container_ip        VARCHAR(32) NOT NULL DEFAULT '',
    base_port           INT NOT NULL CHECK (base_port BETWEEN 1024 AND 65000),
    port_mappings       JSONB NOT NULL DEFAULT '[]'::jsonb,
    port_config_version INT NOT NULL DEFAULT 1 CHECK (port_config_version >= 1),
    ssh_user            VARCHAR(32) NOT NULL DEFAULT 'root',
    ssh_password_enc    TEXT NOT NULL DEFAULT '',
    static_override     JSONB,
    status              VARCHAR(16) NOT NULL
                        CHECK (status IN ('PROVISIONING', 'RUNNING', 'STOPPED', 'RESETTING', 'STATIC_ONLY', 'ERROR')),
    last_error          TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_group_environments_host_status ON group_environments(host_id, status);

CREATE UNIQUE INDEX uq_group_environments_host_ip
    ON group_environments(host_id, container_ip)
    WHERE container_ip <> '' AND status <> 'STATIC_ONLY';
