package envprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

const (
	probeAttempts   = 20
	probeInterval   = 100 * time.Millisecond
	cleanupKeepVers = 5
)

// StreamGateway 串行推进单机 desired 版本并在宿主机上完成 4 步热发布。
type StreamGateway struct {
	db        *gorm.DB
	transport GatewayTransport
	timeout   time.Duration
	hostLocks sync.Map
}

// NewStreamGateway 构造网关发布器；timeout 为单机发布/对账上限。
func NewStreamGateway(db *gorm.DB, transport GatewayTransport, timeout time.Duration) *StreamGateway {
	return &StreamGateway{db: db, transport: transport, timeout: timeout}
}

func (g *StreamGateway) opCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if g.timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, g.timeout)
}

// LockHost 获取宿主机发布锁；等待受 ctx 约束。
// 调用方必须在 RUNNING 持久化后再解锁。
func (g *StreamGateway) LockHost(ctx context.Context, hostID int64) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value, _ := g.hostLocks.LoadOrStore(hostID, make(chan struct{}, 1))
	ch := value.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Publish 获取宿主机锁后发布一次整机配置。
func (g *StreamGateway) Publish(ctx context.Context, hostID int64, includeEnvID *int64) error {
	ctx, cancel := g.opCtx(ctx)
	defer cancel()
	var host model.LabHost
	if err := g.db.WithContext(ctx).First(&host, hostID).Error; err != nil {
		return err
	}
	unlock, err := g.LockHost(ctx, hostID)
	if err != nil {
		return err
	}
	defer unlock()
	return g.PublishLocked(ctx, &host, includeEnvID)
}

// PublishLocked 要求调用方已持有宿主机锁，并自行负责随后写入 RUNNING。
func (g *StreamGateway) PublishLocked(ctx context.Context, host *model.LabHost, includeEnvID *int64) error {
	version, previous, err := g.nextVersion(ctx, host.ID, nil)
	if err != nil {
		return err
	}
	return g.apply(ctx, host, version, previous, includeEnvID)
}

// UpdatePorts 在宿主机锁内完成端口映射乐观锁更新与热发布。
func (g *StreamGateway) UpdatePorts(ctx context.Context, groupID int64, expectedVersion int, mappings []model.PortMapping) error {
	ctx, cancel := g.opCtx(ctx)
	defer cancel()
	var env model.GroupEnvironment
	if err := g.db.WithContext(ctx).Where("group_id = ?", groupID).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.New(response.CodeEnvNotReady, http.StatusNotFound, "本组尚未开通实验环境")
		}
		return err
	}
	unlock, err := g.LockHost(ctx, env.HostID)
	if err != nil {
		return err
	}
	defer unlock()

	var host model.LabHost
	version, previous, err := g.nextVersion(ctx, env.HostID, func(tx *gorm.DB) error {
		var locked model.GroupEnvironment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, env.ID).Error; err != nil {
			return err
		}
		if locked.PortConfigVersion != expectedVersion {
			return response.Conflict(response.CodePortVersionConflict, "端口配置已被他人修改，请刷新后重试")
		}
		raw, err := json.Marshal(mappings)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
			"port_mappings":       gorm.Expr("?::jsonb", string(raw)),
			"port_config_version": expectedVersion + 1,
		}).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := g.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		return err
	}
	return g.apply(ctx, &host, version, previous, nil)
}

func (g *StreamGateway) nextVersion(ctx context.Context, hostID int64, mutate func(tx *gorm.DB) error) (int64, model.HostSnapshot, error) {
	var version int64
	var previous model.HostSnapshot
	err := g.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var host model.LabHost
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&host, hostID).Error; err != nil {
			return err
		}
		previous = host.LastAppliedSnapshot
		if mutate != nil {
			if err := mutate(tx); err != nil {
				return err
			}
		}
		version = host.DesiredConfigVersion + 1
		return tx.Model(&model.LabHost{}).Where("id = ?", hostID).
			Update("desired_config_version", version).Error
	})
	return version, previous, err
}

func (g *StreamGateway) apply(ctx context.Context, host *model.LabHost, version int64,
	previous model.HostSnapshot, includeEnvID *int64) error {
	snapshot, err := g.buildSnapshot(ctx, host.ID, version, includeEnvID)
	if err != nil {
		return err
	}
	cfg := renderConfig(host, snapshot)
	if err := g.transport.Prepare(ctx, host, version, cfg); err != nil {
		slog.Error("准备网关候选配置失败", "host", host.Name, "version", version, "error", err)
		return g.rollback(ctx, host, previous)
	}
	if err := g.transport.Test(ctx, host, version); err != nil {
		slog.Warn("网关候选配置校验失败", "host", host.Name, "version", version, "error", err)
		return g.rollback(ctx, host, previous)
	}
	if err := g.transport.Activate(ctx, host, version); err != nil {
		slog.Warn("网关切换失败", "host", host.Name, "version", version, "error", err)
		return g.rollback(ctx, host, previous)
	}
	if !g.waitVersion(ctx, host, version) {
		slog.Warn("网关版本探活未确认", "host", host.Name, "version", version)
		return g.rollback(ctx, host, previous)
	}
	if err := g.markAppliedVersion(ctx, host.ID, snapshot, version); err != nil {
		return err
	}
	if err := g.transport.Cleanup(ctx, host, cleanupKeepVers); err != nil {
		slog.Warn("清理旧网关版本失败", "host", host.Name, "error", err)
	}
	return nil
}

func (g *StreamGateway) rollback(ctx context.Context, host *model.LabHost, previous model.HostSnapshot) error {
	var rollbackVersion int64
	err := g.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked model.LabHost
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, host.ID).Error; err != nil {
			return err
		}
		rollbackVersion = locked.DesiredConfigVersion + 1
		if err := tx.Model(&model.LabHost{}).Where("id = ?", host.ID).
			Update("desired_config_version", rollbackVersion).Error; err != nil {
			return err
		}
		for _, group := range previous.Groups {
			raw, err := json.Marshal(group.CustomPorts)
			if err != nil {
				return err
			}
			if err := tx.Exec(`UPDATE group_environments SET port_mappings = ?::jsonb WHERE id = ?`,
				string(raw), group.EnvID).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Error("回滚目标态落库失败", "host", host.Name, "error", err)
		return response.New(response.CodeGatewayUnconfirmed, http.StatusInternalServerError,
			"宿主机网关重载失败且回滚尚未确认，请联系管理员执行网关对账")
	}
	rollbackSnapshot := previous
	rollbackSnapshot.Version = rollbackVersion
	cfg := renderConfig(host, rollbackSnapshot)
	rollback := func() error {
		if err := g.transport.Prepare(ctx, host, rollbackVersion, cfg); err != nil {
			return err
		}
		if err := g.transport.Test(ctx, host, rollbackVersion); err != nil {
			return err
		}
		if err := g.transport.Activate(ctx, host, rollbackVersion); err != nil {
			return err
		}
		if !g.waitVersion(ctx, host, rollbackVersion) {
			return fmt.Errorf("回滚版本 %d 未探活确认", rollbackVersion)
		}
		return nil
	}
	if err := rollback(); err != nil {
		slog.Error("网关回滚未确认", "host", host.Name, "version", rollbackVersion, "error", err)
		return response.New(response.CodeGatewayUnconfirmed, http.StatusInternalServerError,
			"宿主机网关重载失败且回滚尚未确认，请联系管理员执行网关对账")
	}
	if err := g.markAppliedVersion(ctx, host.ID, rollbackSnapshot, rollbackVersion); err != nil {
		return err
	}
	if err := g.transport.Cleanup(ctx, host, cleanupKeepVers); err != nil {
		slog.Warn("清理旧网关版本失败", "host", host.Name, "error", err)
	}
	return response.New(response.CodeGatewayRolledBack, http.StatusInternalServerError,
		"宿主机网关重载失败，已确认回滚至原配置")
}

func (g *StreamGateway) waitVersion(ctx context.Context, host *model.LabHost, version int64) bool {
	want := versionString(version)
	for i := 0; i < probeAttempts; i++ {
		got, err := g.transport.Probe(ctx, host)
		if err == nil && strings.TrimSpace(got) == want {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(probeInterval):
		}
	}
	return false
}

func (g *StreamGateway) markAppliedVersion(ctx context.Context, hostID int64, snapshot model.HostSnapshot, version int64) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return g.db.WithContext(ctx).Model(&model.LabHost{}).Where("id = ?", hostID).Updates(map[string]any{
		"applied_config_version": version,
		"last_applied_snapshot":  gorm.Expr("?::jsonb", string(raw)),
	}).Error
}

type snapshotRow struct {
	ID          int64  `gorm:"column:id"`
	GroupID     int64  `gorm:"column:group_id"`
	GroupNo     int    `gorm:"column:group_no"`
	ContainerIP string `gorm:"column:container_ip"`
	BasePort    int    `gorm:"column:base_port"`
	PortsRaw    []byte `gorm:"column:ports_raw"`
}

func (g *StreamGateway) buildSnapshot(ctx context.Context, hostID, version int64, includeEnvID *int64) (model.HostSnapshot, error) {
	query := g.db.WithContext(ctx).Table("group_environments AS e").
		Select("e.id, e.group_id, g.group_no, e.container_ip, e.base_port, e.port_mappings AS ports_raw").
		Joins("JOIN lab_groups AS g ON g.id = e.group_id").
		Where("e.host_id = ? AND e.container_ip <> ''", hostID)
	if includeEnvID != nil {
		query = query.Where("(e.status IN ? OR e.id = ?)",
			model.RenderEnvStatuses, *includeEnvID)
	} else {
		query = query.Where("e.status IN ?", model.RenderEnvStatuses)
	}
	var rows []snapshotRow
	if err := query.Order("g.group_no ASC").Scan(&rows).Error; err != nil {
		return model.HostSnapshot{}, err
	}
	snapshot := model.HostSnapshot{Version: version, Groups: make([]model.GroupSnapshot, 0, len(rows))}
	for _, row := range rows {
		var ports []model.PortMapping
		if len(row.PortsRaw) > 0 {
			if err := json.Unmarshal(row.PortsRaw, &ports); err != nil {
				return model.HostSnapshot{}, fmt.Errorf("解析小组 %d 端口映射失败: %w", row.GroupNo, err)
			}
		}
		snapshot.Groups = append(snapshot.Groups, model.GroupSnapshot{
			EnvID: row.ID, GroupNo: row.GroupNo, ContainerIP: row.ContainerIP,
			BasePort: row.BasePort, CustomPorts: ports,
		})
	}
	return snapshot, nil
}

// ReconcileHost 由管理员手动触发对账；静态宿主机与不可达宿主机返回明确错误。
func (g *StreamGateway) ReconcileHost(ctx context.Context, host *model.LabHost) error {
	return g.reconcileHost(ctx, host, false)
}

// ReconcileHostOnStartup 用于启动对账：静态宿主机跳过，不可达仅记录日志。
func (g *StreamGateway) ReconcileHostOnStartup(ctx context.Context, host *model.LabHost) error {
	return g.reconcileHost(ctx, host, true)
}

func (g *StreamGateway) reconcileHost(ctx context.Context, host *model.LabHost, startup bool) error {
	ctx, cancel := g.opCtx(ctx)
	defer cancel()
	unlock, err := g.LockHost(ctx, host.ID)
	if err != nil {
		return err
	}
	defer unlock()
	var current model.LabHost
	if err := g.db.WithContext(ctx).First(&current, host.ID).Error; err != nil {
		return err
	}
	host = &current
	if !host.Managed {
		if startup {
			return nil
		}
		return response.New(response.CodeStaticReadOnly, http.StatusForbidden, "宿主机处于静态模式，无需对账")
	}
	remote, err := g.transport.Probe(ctx, host)
	if err != nil {
		if startup {
			slog.Warn("宿主机网关不可达，跳过启动对账", "host", host.Name, "error", err)
			return nil
		}
		return response.New(response.CodeInternal, http.StatusBadGateway,
			"宿主机网关不可达，请检查 Docker 与网关容器: "+err.Error())
	}
	remoteVersion := strings.TrimSpace(remote)
	if remoteVersion == versionString(host.DesiredConfigVersion) {
		if host.AppliedConfigVersion == host.DesiredConfigVersion {
			return nil
		}
		snapshot, err := g.buildSnapshot(ctx, host.ID, host.DesiredConfigVersion, nil)
		if err != nil {
			return err
		}
		return g.markAppliedVersion(ctx, host.ID, snapshot, host.DesiredConfigVersion)
	}
	return g.PublishLocked(ctx, host, nil)
}

// ProbeHost 返回宿主机网关注册版本。
func (g *StreamGateway) ProbeHost(ctx context.Context, host *model.LabHost) (string, error) {
	return g.transport.Probe(ctx, host)
}

// renderConfig 生成整机 stream/version/test 三个配置。
func renderConfig(host *model.LabHost, snapshot model.HostSnapshot) StreamConfig {
	groups := append([]model.GroupSnapshot(nil), snapshot.Groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].GroupNo < groups[j].GroupNo })
	var stream strings.Builder
	fmt.Fprintf(&stream, "# generated version %d\n", snapshot.Version)
	for _, group := range groups {
		type route struct{ hostPort, containerPort int }
		routes := []route{
			{group.BasePort, 22},
			{group.BasePort + 1, 8123},
			{group.BasePort + 2, 9000},
		}
		for _, mapping := range group.CustomPorts {
			routes = append(routes, route{mapping.HostPort, mapping.ContainerPort})
		}
		for _, item := range routes {
			fmt.Fprintf(&stream, "server {\n    listen %d;\n    proxy_connect_timeout 5s;\n    proxy_timeout 12h;\n    proxy_pass %s:%d;\n}\n",
				item.hostPort, group.ContainerIP, item.containerPort)
		}
	}
	version := fmt.Sprintf(`server {
    listen 127.0.0.1:18080;
    location = /version {
        default_type text/plain;
        return 200 "v%d";
    }
}
`, snapshot.Version)
	test := fmt.Sprintf("worker_processes 1;\nevents {}\nstream {\n    include %s/releases/v%d/stream.conf;\n}\nhttp {\n    include %s/releases/v%d/version.conf;\n}\n",
		host.GatewayConfDir, snapshot.Version, host.GatewayConfDir, snapshot.Version)
	return StreamConfig{Stream: stream.String(), Version: version, Test: test}
}
