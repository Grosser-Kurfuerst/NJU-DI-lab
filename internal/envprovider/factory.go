package envprovider

import (
	"context"
	"errors"
	"net/http"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// ClickHouseEndpoint 是统一解析后的 ClickHouse 连接端点。
type ClickHouseEndpoint struct {
	Host     string `json:"host"`
	HTTPPort int    `json:"http_port"`
	TCPPort  int    `json:"tcp_port"`
}

// EnvFactory 负责按托管/静态模式解析环境端点。
type EnvFactory struct {
	db *gorm.DB
}

// NewEnvFactory 构造端点解析器。
func NewEnvFactory(db *gorm.DB) *EnvFactory { return &EnvFactory{db: db} }

// ResolveClickHouseEndpoint 返回托管内网或静态覆盖的 ClickHouse 端点。
func (f *EnvFactory) ResolveClickHouseEndpoint(ctx context.Context, groupID int64) (*ClickHouseEndpoint, error) {
	return f.ResolveClickHouseEndpointTx(f.db.WithContext(ctx), groupID)
}

// ResolveClickHouseEndpointTx 在调用方事务内解析同一条端点规则。
// 持有行锁的写事务必须走该入口，避免额外申请连接造成连接池饱和与自锁。
func (f *EnvFactory) ResolveClickHouseEndpointTx(tx *gorm.DB, groupID int64) (*ClickHouseEndpoint, error) {
	var env model.GroupEnvironment
	if err := tx.Where("group_id = ?", groupID).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.New(response.CodeEnvNotReady, http.StatusNotFound, "本组尚未开通实验环境")
		}
		return nil, err
	}
	var host model.LabHost
	if err := tx.First(&host, env.HostID).Error; err != nil {
		return nil, err
	}
	if host.Managed {
		if env.Status != model.EnvRunning {
			return nil, response.New(response.CodeEnvNotReady, http.StatusNotFound, "实验环境当前不可用")
		}
		return &ClickHouseEndpoint{Host: host.IP, HTTPPort: env.BasePort + 1, TCPPort: env.BasePort + 2}, nil
	}
	override := env.StaticOverride
	if override == nil || override.CHHTTPHost == "" || override.CHHTTPPort <= 0 || override.CHTCPPort <= 0 {
		return nil, response.New(response.CodeEnvNotReady, http.StatusNotFound, "静态环境尚未配置 ClickHouse 端点")
	}
	return &ClickHouseEndpoint{Host: override.CHHTTPHost, HTTPPort: override.CHHTTPPort, TCPPort: override.CHTCPPort}, nil
}
