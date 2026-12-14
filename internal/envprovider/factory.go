package envprovider

import (
	"context"
	"errors"
	"net/http"
	"strings"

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
	// localDockerHostAddr 是本机 Docker Socket（unix://）托管模式下后端可达的 ClickHouse 主机地址。
	localDockerHostAddr string
}

// NewEnvFactory 构造端点解析器；localDockerHostAddr 仅用于 unix:// 托管宿主机。
func NewEnvFactory(db *gorm.DB, localDockerHostAddr string) *EnvFactory {
	return &EnvFactory{db: db, localDockerHostAddr: strings.TrimSpace(localDockerHostAddr)}
}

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
		// 远程 Docker 宿主机直接用宿主机 IP；本机 Docker Socket 管理时 host.IP 是 unix:// 地址，
		// 必须改用后端可达的 TCP 主机地址，否则会拼出非法 HTTP 地址。
		hostAddr := host.IP
		if strings.HasPrefix(hostAddr, "unix://") {
			if f.localDockerHostAddr == "" {
				return nil, response.New(response.CodeInternal, http.StatusInternalServerError,
					"托管宿主机通过本机 Docker Socket 管理，服务端未配置 LOCAL_DOCKER_HOST_ADDR，无法解析 ClickHouse 地址，请联系管理员")
			}
			hostAddr = f.localDockerHostAddr
		}
		return &ClickHouseEndpoint{Host: hostAddr, HTTPPort: env.BasePort + 1, TCPPort: env.BasePort + 2}, nil
	}
	override := env.StaticOverride
	if override == nil || override.CHHTTPHost == "" || override.CHHTTPPort <= 0 || override.CHTCPPort <= 0 {
		return nil, response.New(response.CodeEnvNotReady, http.StatusNotFound, "静态环境尚未配置 ClickHouse 端点")
	}
	return &ClickHouseEndpoint{Host: override.CHHTTPHost, HTTPPort: override.CHHTTPPort, TCPPort: override.CHTCPPort}, nil
}
