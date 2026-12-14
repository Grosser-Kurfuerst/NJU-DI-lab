package envprovider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/testutil"
)

// TestResolveClickHouseEndpointMatrix 验证远程托管、本机 Socket、缺少本机配置、静态模式四种场景。
func TestResolveClickHouseEndpointMatrix(t *testing.T) {
	t.Run("远程 Docker 宿主机使用 host.IP", func(t *testing.T) {
		db := testutil.NewDB(t)
		host := seedHost(t, db, 3)
		group := seedGroup(t, db, 1)
		env := seedRunningEnv(t, db, host, group, nil) // BasePort = 20020
		// 即使配置了本机地址，远程宿主机也不应使用它。
		factory := NewEnvFactory(db, "host.docker.internal")
		endpoint, err := factory.ResolveClickHouseEndpoint(context.Background(), group.ID)
		if err != nil {
			t.Fatalf("远程宿主机解析失败: %v", err)
		}
		if endpoint.Host != host.IP || endpoint.HTTPPort != env.BasePort+1 || endpoint.TCPPort != env.BasePort+2 {
			t.Fatalf("远程宿主机端点不正确: %+v", endpoint)
		}
	})

	t.Run("本机 Docker Socket 使用 LOCAL_DOCKER_HOST_ADDR", func(t *testing.T) {
		db := testutil.NewDB(t)
		host := seedHost(t, db, 3)
		if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
			Update("ip", "unix:///var/run/docker.sock").Error; err != nil {
			t.Fatal(err)
		}
		group := seedGroup(t, db, 1)
		env := seedRunningEnv(t, db, host, group, nil)
		factory := NewEnvFactory(db, " host.docker.internal ")
		endpoint, err := factory.ResolveClickHouseEndpoint(context.Background(), group.ID)
		if err != nil {
			t.Fatalf("本机 Socket 解析失败: %v", err)
		}
		if endpoint.Host != "host.docker.internal" ||
			endpoint.HTTPPort != env.BasePort+1 || endpoint.TCPPort != env.BasePort+2 {
			t.Fatalf("本机 Socket 端点不正确: %+v", endpoint)
		}
		// 事务内入口必须复用同一条解析逻辑。
		txEndpoint, err := factory.ResolveClickHouseEndpointTx(db, group.ID)
		if err != nil || txEndpoint.Host != endpoint.Host || txEndpoint.HTTPPort != endpoint.HTTPPort {
			t.Fatalf("事务内入口解析不一致: %v %+v", err, txEndpoint)
		}
	})

	t.Run("本机 Socket 缺少配置返回明确错误", func(t *testing.T) {
		db := testutil.NewDB(t)
		host := seedHost(t, db, 3)
		if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
			Update("ip", "unix:///var/run/docker.sock").Error; err != nil {
			t.Fatal(err)
		}
		group := seedGroup(t, db, 1)
		seedRunningEnv(t, db, host, group, nil)
		factory := NewEnvFactory(db, "")
		_, err := factory.ResolveClickHouseEndpoint(context.Background(), group.ID)
		var appErr *response.AppError
		if err == nil || !strings.Contains(err.Error(), "LOCAL_DOCKER_HOST_ADDR") {
			t.Fatalf("缺少配置应返回明确错误，实际 %v", err)
		}
		if !strings.Contains(err.Error(), "Docker Socket") {
			t.Fatalf("错误信息应说明本机 Socket 场景: %v", err)
		}
		if ok := errors.As(err, &appErr); !ok || appErr.HTTPStatus != 500 {
			t.Fatalf("应为配置类服务端错误，实际 %+v", appErr)
		}
	})

	t.Run("静态模式端点保持不变", func(t *testing.T) {
		db := testutil.NewDB(t)
		host := seedHost(t, db, 3)
		if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
			Update("managed", false).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
			Update("ip", "unix:///var/run/docker.sock").Error; err != nil {
			t.Fatal(err)
		}
		group := seedGroup(t, db, 1)
		override := &model.StaticOverride{
			SSHHost: "10.60.254.43", SSHPort: 20022, SSHUser: "root",
			CHHTTPHost: "10.60.254.43", CHHTTPPort: 28123, CHTCPPort: 29000,
		}
		env := model.GroupEnvironment{
			GroupID: group.ID, HostID: host.ID, ContainerIP: "192.168.241.1",
			BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
			Status: model.EnvStaticOnly, StaticOverride: override,
		}
		if err := db.Create(&env).Error; err != nil {
			t.Fatal(err)
		}
		factory := NewEnvFactory(db, "host.docker.internal")
		endpoint, err := factory.ResolveClickHouseEndpoint(context.Background(), group.ID)
		if err != nil {
			t.Fatalf("静态端点解析失败: %v", err)
		}
		if endpoint.Host != "10.60.254.43" || endpoint.HTTPPort != 28123 || endpoint.TCPPort != 29000 {
			t.Fatalf("静态端点被改动: %+v", endpoint)
		}
	})
}
