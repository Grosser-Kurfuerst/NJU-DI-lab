// Package config 加载并校验服务端环境变量。
package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config 汇总服务启动所需的全部配置。
type Config struct {
	HTTPAddr string
	DBDSN    string

	JWTSecret   string
	JWTTTLHours int

	InitAdminStudentID string
	InitAdminName      string
	InitAdminPassword  string

	GroupMaxMembers     int
	FileStorageDir      string
	MaxPDFSizeMB        int
	MaxAttachmentSizeMB int

	HiveAddr         string
	KafkaAddr        string
	ProbeIntervalSec int

	CredentialEncKey    string
	DockerTLSTimeoutSec int
	MaxManagedGroupNo   int
	DockerCertRoot      string
	// LocalDockerHostAddr 是本机 Docker Socket 托管模式下后端访问 ClickHouse 的主机地址。
	LocalDockerHostAddr string
	NjuSSOEnabled       bool
	JudgeWorkers        int
}

// Load 从环境变量构建配置并做启动期校验。
func Load() (*Config, error) {
	ttl, err := envInt("JWT_TTL_HOURS", 24)
	if err != nil {
		return nil, err
	}
	maxMembers, err := envInt("GROUP_MAX_MEMBERS", 4)
	if err != nil {
		return nil, err
	}
	maxPDF, err := envInt("MAX_PDF_SIZE_MB", 50)
	if err != nil {
		return nil, err
	}
	maxAttachment, err := envInt("MAX_ATTACHMENT_SIZE_MB", 200)
	if err != nil {
		return nil, err
	}
	probeInterval, err := envInt("DATASOURCE_PROBE_INTERVAL_SEC", 30)
	if err != nil {
		return nil, err
	}
	sso, err := envBool("NJU_SSO_ENABLED", false)
	if err != nil {
		return nil, err
	}
	dockerTimeout, err := envInt("DOCKER_TLS_TIMEOUT_SEC", 10)
	if err != nil {
		return nil, err
	}
	maxManagedGroupNo, err := envInt("MAX_MANAGED_GROUP_NO", 70)
	if err != nil {
		return nil, err
	}
	judgeWorkers, err := envInt("JUDGE_WORKERS", 6)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		HTTPAddr:            env("HTTP_ADDR", ":8080"),
		DBDSN:               strings.TrimSpace(os.Getenv("DB_DSN")),
		JWTSecret:           os.Getenv("JWT_SECRET"),
		JWTTTLHours:         ttl,
		InitAdminStudentID:  strings.TrimSpace(os.Getenv("INIT_ADMIN_STUDENT_ID")),
		InitAdminName:       env("INIT_ADMIN_NAME", "系统管理员"),
		InitAdminPassword:   os.Getenv("INIT_ADMIN_PASSWORD"),
		GroupMaxMembers:     maxMembers,
		FileStorageDir:      env("FILE_STORAGE_DIR", "/data/files"),
		MaxPDFSizeMB:        maxPDF,
		MaxAttachmentSizeMB: maxAttachment,
		HiveAddr:            env("HIVE_ADDR", "192.168.0.216:10000"),
		KafkaAddr:           env("KAFKA_ADDR", "192.168.0.216:9092"),
		ProbeIntervalSec:    probeInterval,
		CredentialEncKey:    strings.TrimSpace(os.Getenv("CREDENTIAL_ENC_KEY")),
		DockerTLSTimeoutSec: dockerTimeout,
		MaxManagedGroupNo:   maxManagedGroupNo,
		DockerCertRoot:      env("DOCKER_CERT_ROOT", "/data/docker-certs"),
		LocalDockerHostAddr: env("LOCAL_DOCKER_HOST_ADDR", ""),
		NjuSSOEnabled:       sso,
		JudgeWorkers:        judgeWorkers,
	}

	if cfg.DBDSN == "" {
		return nil, fmt.Errorf("环境变量 DB_DSN 必填")
	}
	if len([]byte(cfg.JWTSecret)) < 32 {
		return nil, fmt.Errorf("环境变量 JWT_SECRET 至少需要 32 字节")
	}
	if cfg.JWTTTLHours <= 0 {
		return nil, fmt.Errorf("JWT_TTL_HOURS 必须为正整数")
	}
	if cfg.GroupMaxMembers < 1 || cfg.GroupMaxMembers > 10 {
		return nil, fmt.Errorf("GROUP_MAX_MEMBERS 必须在 1~10 之间")
	}
	if cfg.MaxPDFSizeMB <= 0 || cfg.MaxAttachmentSizeMB <= 0 {
		return nil, fmt.Errorf("MAX_PDF_SIZE_MB 与 MAX_ATTACHMENT_SIZE_MB 必须为正整数")
	}
	if cfg.ProbeIntervalSec <= 0 {
		return nil, fmt.Errorf("DATASOURCE_PROBE_INTERVAL_SEC 必须为正整数")
	}
	if key, err := base64.StdEncoding.DecodeString(cfg.CredentialEncKey); err != nil || len(key) != 32 {
		return nil, fmt.Errorf("环境变量 CREDENTIAL_ENC_KEY 必须是 Base64 编码的 32 字节密钥")
	}
	if cfg.DockerTLSTimeoutSec <= 0 {
		return nil, fmt.Errorf("DOCKER_TLS_TIMEOUT_SEC 必须为正整数")
	}
	if cfg.MaxManagedGroupNo < 1 || cfg.MaxManagedGroupNo > 250 {
		return nil, fmt.Errorf("MAX_MANAGED_GROUP_NO 必须在 1~250 之间")
	}
	if cfg.JudgeWorkers < 1 || cfg.JudgeWorkers > 32 {
		return nil, fmt.Errorf("JUDGE_WORKERS 必须在 1~32 之间")
	}
	if !strings.HasPrefix(cfg.DockerCertRoot, "/") {
		return nil, fmt.Errorf("DOCKER_CERT_ROOT 必须是绝对路径")
	}
	if cfg.NjuSSOEnabled {
		return nil, fmt.Errorf("NJU SSO 暂未实现，请保持 NJU_SSO_ENABLED=false")
	}
	return cfg, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("环境变量 %s 必须是整数: %w", key, err)
	}
	return v, nil
}

func envBool(key string, def bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("环境变量 %s 必须是布尔值: %w", key, err)
	}
	return v, nil
}
