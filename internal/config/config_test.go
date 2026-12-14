package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DB_DSN", "postgres://u:p@h/db")
	t.Setenv("JWT_SECRET", strings.Repeat("s", 32))
	t.Setenv("CREDENTIAL_ENC_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
}

func TestLoadPhase3Defaults(t *testing.T) {
	setBaseEnv(t)
	for _, key := range []string{"HIVE_ADDR", "KAFKA_ADDR", "DOCKER_TLS_TIMEOUT_SEC", "MAX_MANAGED_GROUP_NO"} {
		t.Setenv(key, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DockerTLSTimeoutSec != 10 || cfg.MaxManagedGroupNo != 70 {
		t.Fatalf("默认值不正确: timeout=%d maxGroupNo=%d", cfg.DockerTLSTimeoutSec, cfg.MaxManagedGroupNo)
	}
	if cfg.HiveAddr != "192.168.0.216:10000" || cfg.KafkaAddr != "192.168.0.216:9092" {
		t.Fatalf("数据源默认地址不正确: hive=%q kafka=%q", cfg.HiveAddr, cfg.KafkaAddr)
	}
	t.Run("custom", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("MAX_MANAGED_GROUP_NO", "250")
		t.Setenv("DOCKER_TLS_TIMEOUT_SEC", "3")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MaxManagedGroupNo != 250 || cfg.DockerTLSTimeoutSec != 3 {
			t.Fatalf("环境变量未生效: maxGroupNo=%d timeout=%d", cfg.MaxManagedGroupNo, cfg.DockerTLSTimeoutSec)
		}
	})
}

func TestJudgeWorkersConfig(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("JUDGE_WORKERS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JudgeWorkers != 6 {
		t.Fatalf("JUDGE_WORKERS 默认应为 6，实际 %d", cfg.JudgeWorkers)
	}
	t.Setenv("JUDGE_WORKERS", "32")
	if cfg, err = Load(); err != nil || cfg.JudgeWorkers != 32 {
		t.Fatalf("JUDGE_WORKERS=32 应生效: %v/%d", err, cfg.JudgeWorkers)
	}
	for _, invalid := range []string{"0", "33", "-1", "abc"} {
		t.Setenv("JUDGE_WORKERS", invalid)
		if _, err := Load(); err == nil {
			t.Fatalf("JUDGE_WORKERS=%s 应被拒绝", invalid)
		}
	}
}

func TestLocalDockerHostAddrConfig(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("LOCAL_DOCKER_HOST_ADDR", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LocalDockerHostAddr != "" {
		t.Fatalf("默认应为空，实际 %q", cfg.LocalDockerHostAddr)
	}
	t.Setenv("LOCAL_DOCKER_HOST_ADDR", " host.docker.internal ")
	if cfg, err = Load(); err != nil || cfg.LocalDockerHostAddr != "host.docker.internal" {
		t.Fatalf("LOCAL_DOCKER_HOST_ADDR 未生效: %v %q", err, cfg.LocalDockerHostAddr)
	}
}

func TestLoadRejectsInvalidPhase3Settings(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"credential-not-base64", "CREDENTIAL_ENC_KEY", "not-base64"},
		{"credential-short", "CREDENTIAL_ENC_KEY", base64.StdEncoding.EncodeToString([]byte("short"))},
		{"max-group-no", "MAX_MANAGED_GROUP_NO", "0"},
		{"docker-timeout", "DOCKER_TLS_TIMEOUT_SEC", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setBaseEnv(t)
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%s 应 fail-fast", tc.key, tc.value)
			}
		})
	}
}
