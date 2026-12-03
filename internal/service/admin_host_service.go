package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/envprovider"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/response"
)

var gatewayDirPattern = regexp.MustCompile(`^/[A-Za-z0-9/_.-]+$`)

// AdminHostService 负责宿主机配置、连通探活、静态覆盖与网关对账。
type AdminHostService struct {
	db       *gorm.DB
	cipher   *crypto.Cipher
	runtime  envprovider.Runtime
	gateway  *envprovider.StreamGateway
	certRoot string
	timeout  time.Duration
}

// NewAdminHostService 构造宿主机管理服务。
func NewAdminHostService(db *gorm.DB, cipher *crypto.Cipher, runtime envprovider.Runtime,
	gateway *envprovider.StreamGateway, certRoot string, timeout time.Duration) *AdminHostService {
	return &AdminHostService{
		db: db, cipher: cipher, runtime: runtime, gateway: gateway,
		certRoot: filepath.Clean(certRoot), timeout: timeout,
	}
}

// HostInput 是宿主机创建/更新请求体。
type HostInput struct {
	Name              string  `json:"name"`
	IP                string  `json:"ip"`
	PublicIP          string  `json:"public_ip"`
	DockerPort        int     `json:"docker_port"`
	TLSCertDir        string  `json:"tls_cert_dir"`
	GatewayContainer  string  `json:"gateway_container"`
	GatewayConfDir    string  `json:"gateway_conf_dir"`
	BaseImage         string  `json:"base_image"`
	Managed           bool    `json:"managed"`
	MaxGroups         int     `json:"max_groups"`
	AllowedGroupRange *string `json:"allowed_group_range"`
	CPULimitCores     int     `json:"cpu_limit_cores"`
	MemoryLimitMB     int     `json:"memory_limit_mb"`
	Enabled           bool    `json:"enabled"`
}

// HostDTO 是宿主机管理列表项。
type HostDTO struct {
	ID                   int64   `json:"id"`
	Name                 string  `json:"name"`
	IP                   string  `json:"ip"`
	PublicIP             string  `json:"public_ip"`
	DockerPort           int     `json:"docker_port"`
	TLSCertDir           string  `json:"tls_cert_dir"`
	GatewayContainer     string  `json:"gateway_container"`
	GatewayConfDir       string  `json:"gateway_conf_dir"`
	BaseImage            string  `json:"base_image"`
	Managed              bool    `json:"managed"`
	MaxGroups            int     `json:"max_groups"`
	Occupied             int64   `json:"occupied"`
	AllowedGroupRange    *string `json:"allowed_group_range"`
	CPULimitCores        int     `json:"cpu_limit_cores"`
	MemoryLimitMB        int     `json:"memory_limit_mb"`
	Enabled              bool    `json:"enabled"`
	DesiredConfigVersion int64   `json:"desired_config_version"`
	AppliedConfigVersion int64   `json:"applied_config_version"`
	Online               bool    `json:"online"`
}

// PingDTO 是宿主机连通性实测结果。
type PingDTO struct {
	DockerOK       bool   `json:"docker_ok"`
	GatewayOK      bool   `json:"gateway_ok"`
	GatewayVersion string `json:"gateway_version"`
	Error          string `json:"error,omitempty"`
}

// AdminEnvDTO 是宿主机容器总览项（绝不含明文密码）。
type AdminEnvDTO struct {
	ID           int64               `json:"id"`
	GroupID      int64               `json:"group_id"`
	GroupNo      int                 `json:"group_no"`
	GroupName    string              `json:"group_name"`
	ContainerID  string              `json:"container_id"`
	ContainerIP  string              `json:"container_ip"`
	BasePort     int                 `json:"base_port"`
	Status       string              `json:"status"`
	LastError    string              `json:"last_error"`
	PortMappings []model.PortMapping `json:"port_mappings"`
	StaticNote   string              `json:"static_note,omitempty"`
}

// StaticEnvInput 是静态覆盖录入请求体。
type StaticEnvInput struct {
	HostID        int64  `json:"host_id"`
	BasePort      int    `json:"base_port"`
	SSHHost       string `json:"ssh_host"`
	SSHPort       int    `json:"ssh_port"`
	SSHUser       string `json:"ssh_user"`
	SSHPassword   string `json:"ssh_password"`
	CHHTTPHost    string `json:"ch_http_host"`
	CHHTTPPort    int    `json:"ch_http_port"`
	CHTCPPort     int    `json:"ch_tcp_port"`
	PortRangeHint string `json:"port_range_hint"`
	Note          string `json:"note"`
}

// List 返回全部宿主机与在线状态。
func (s *AdminHostService) List(ctx context.Context) ([]HostDTO, error) {
	var hosts []model.LabHost
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&hosts).Error; err != nil {
		return nil, err
	}
	occupancy, err := s.occupancy(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]HostDTO, 0, len(hosts))
	for i := range hosts {
		online := false
		if s.runtime != nil {
			pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			online = s.runtime.Ping(pingCtx, &hosts[i]) == nil
			cancel()
		}
		result = append(result, hostDTO(&hosts[i], occupancy[hosts[i].ID], online))
	}
	return result, nil
}

// Create 新建宿主机并校验唯一性与证书目录边界。
func (s *AdminHostService) Create(ctx context.Context, input HostInput) (*HostDTO, error) {
	host, err := s.normalize(input)
	if err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Create(&host).Error; err != nil {
		if isUniqueViolation(err) {
			return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机名称或 IP+Docker 端口已存在")
		}
		return nil, err
	}
	dto := hostDTO(&host, 0, false)
	return &dto, nil
}

// Update 更新宿主机；切换托管模式时串行化并校验/发布网关。
func (s *AdminHostService) Update(ctx context.Context, id int64, input HostInput) (*HostDTO, error) {
	updated, err := s.normalize(input)
	if err != nil {
		return nil, err
	}
	updates := map[string]any{
		"name": updated.Name, "ip": updated.IP, "public_ip": updated.PublicIP,
		"docker_port": updated.DockerPort, "tls_cert_dir": updated.TLSCertDir,
		"gateway_container": updated.GatewayContainer, "gateway_conf_dir": updated.GatewayConfDir,
		"base_image": updated.BaseImage, "managed": updated.Managed,
		"max_groups": updated.MaxGroups, "allowed_group_range": updated.AllowedGroupRange,
		"cpu_limit_cores": updated.CPULimitCores, "memory_limit_mb": updated.MemoryLimitMB,
		"enabled": updated.Enabled,
	}
	var current model.LabHost
	if err := s.db.WithContext(ctx).First(&current, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("宿主机不存在")
		}
		return nil, err
	}
	updated.ID = id
	transition := current.Managed != updated.Managed
	if !transition {
		if err := s.db.WithContext(ctx).Model(&model.LabHost{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			if isUniqueViolation(err) {
				return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机名称或 IP+Docker 端口已存在")
			}
			return nil, err
		}
		return s.loadDTO(ctx, id)
	}

	unlock, lockErr := s.gateway.LockHost(ctx, id)
	if lockErr != nil {
		return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机网关正忙，请稍后重试")
	}
	if err := s.db.WithContext(ctx).First(&current, id).Error; err != nil {
		unlock()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("宿主机不存在")
		}
		return nil, err
	}
	turningManaged := !current.Managed && updated.Managed
	updates["managed"] = updated.Managed
	var envCount int64
	if turningManaged {
		if err = s.db.WithContext(ctx).Model(&model.GroupEnvironment{}).
			Where("host_id = ? AND container_id <> ''", id).Count(&envCount).Error; err != nil {
			unlock()
			return nil, err
		}
		if envCount > 0 {
			// 先持久化待发布意图：即使随后进程崩溃/请求取消，desired > applied 可被启动对账发现。
			updates["desired_config_version"] = gorm.Expr("desired_config_version + 1")
		}
	}
	err = s.db.WithContext(ctx).Model(&model.LabHost{}).Where("id = ?", id).Updates(updates).Error
	if err == nil && turningManaged && envCount > 0 {
		publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.timeout)
		err = s.gateway.PublishLocked(publishCtx, &updated, nil)
		cancel()
	}
	if err != nil {
		unlock()
		if isUniqueViolation(err) {
			return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机名称或 IP+Docker 端口已存在")
		}
		return nil, err
	}
	unlock()
	return s.loadDTO(ctx, id)
}

// Ping 实测 Docker mTLS 与网关 /version。
func (s *AdminHostService) Ping(ctx context.Context, id int64) (*PingDTO, error) {
	host, err := s.loadHost(ctx, id)
	if err != nil {
		return nil, err
	}
	dto := &PingDTO{}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.runtime.Ping(pingCtx, host); err != nil {
		dto.Error = err.Error()
	} else {
		dto.DockerOK = true
	}
	version, err := s.gateway.ProbeHost(pingCtx, host)
	if err != nil {
		if dto.Error == "" {
			dto.Error = err.Error()
		}
	} else {
		dto.GatewayOK = true
		dto.GatewayVersion = version
	}
	return dto, nil
}

// Environments 返回宿主机容器总览，不含任何明文密码。
func (s *AdminHostService) Environments(ctx context.Context, hostID int64) ([]AdminEnvDTO, error) {
	if _, err := s.loadHost(ctx, hostID); err != nil {
		return nil, err
	}
	type row struct {
		model.GroupEnvironment
		GroupNo   int
		GroupName string
	}
	var rows []row
	if err := s.db.WithContext(ctx).Table("group_environments AS e").
		Select("e.*, g.group_no, g.name AS group_name").
		Joins("JOIN lab_groups AS g ON g.id = e.group_id").
		Where("e.host_id = ?", hostID).Order("g.group_no ASC").Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]AdminEnvDTO, 0, len(rows))
	for _, item := range rows {
		dto := AdminEnvDTO{
			ID: item.ID, GroupID: item.GroupID, GroupNo: item.GroupNo, GroupName: item.GroupName,
			ContainerID: item.ContainerID, ContainerIP: item.ContainerIP, BasePort: item.BasePort,
			Status: item.Status, LastError: item.LastError, PortMappings: item.PortMappings,
		}
		if item.StaticOverride != nil {
			dto.StaticNote = item.StaticOverride.Note
		}
		result = append(result, dto)
	}
	return result, nil
}

// SetStaticEnv 仅写入 static_override；托管数据原封不动保留。
func (s *AdminHostService) SetStaticEnv(ctx context.Context, groupID int64, input StaticEnvInput) error {
	if input.HostID <= 0 {
		return response.BadRequest("host_id 必填")
	}
	if input.BasePort < 1024 || input.BasePort > 65000 {
		return response.BadRequest("base_port 必须在 1024..65000 之间")
	}
	if input.CHHTTPHost == "" || input.CHHTTPPort < 1 || input.CHHTTPPort > 65535 ||
		input.CHTCPPort < 1 || input.CHTCPPort > 65535 {
		return response.BadRequest("ClickHouse 静态端点不完整")
	}
	if input.SSHPort < 0 || input.SSHPort > 65535 {
		return response.BadRequest("ssh_port 必须在 0..65535 之间")
	}
	if utf8.RuneCountInString(input.Note) > 500 || utf8.RuneCountInString(input.PortRangeHint) > 100 {
		return response.BadRequest("说明或端口段提示过长")
	}
	group, err := s.loadGroup(ctx, groupID)
	if err != nil {
		return err
	}
	host, err := s.loadHost(ctx, input.HostID)
	if err != nil {
		return err
	}
	sshHost := strings.TrimSpace(input.SSHHost)
	if sshHost == "" {
		sshHost = host.PublicIP
	}
	if sshHost == "" {
		return response.BadRequest("ssh_host 必填或宿主机 public_ip 为空")
	}
	sshPort := input.SSHPort
	if sshPort == 0 {
		sshPort = input.BasePort
	}
	sshUser := strings.TrimSpace(input.SSHUser)
	if sshUser == "" {
		sshUser = "root"
	}
	var newEnc string
	if input.SSHPassword != "" {
		newEnc, err = s.cipher.Encrypt(input.SSHPassword)
		if err != nil {
			return err
		}
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var env model.GroupEnvironment
		envErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("group_id = ?", group.ID).First(&env).Error
		if envErr != nil && !errors.Is(envErr, gorm.ErrRecordNotFound) {
			return envErr
		}
		override := &model.StaticOverride{
			SSHHost: sshHost, SSHPort: sshPort, SSHUser: sshUser,
			CHHTTPHost: input.CHHTTPHost, CHHTTPPort: input.CHHTTPPort, CHTCPPort: input.CHTCPPort,
			PortRangeHint: input.PortRangeHint, Note: input.Note,
		}
		if newEnc != "" {
			override.SSHPasswordEnc = newEnc
		} else if envErr == nil && env.StaticOverride != nil {
			override.SSHPasswordEnc = env.StaticOverride.SSHPasswordEnc
		}
		if override.SSHPasswordEnc == "" {
			return response.BadRequest("静态 SSH 密码必填")
		}
		raw, err := json.Marshal(override)
		if err != nil {
			return err
		}
		if envErr == nil {
			if env.Status == model.EnvStaticOnly {
				return tx.Model(&model.GroupEnvironment{}).Where("id = ? AND status = ?", env.ID, model.EnvStaticOnly).
					Updates(map[string]any{
						"host_id": input.HostID, "base_port": input.BasePort,
						"container_ip":    fmt.Sprintf("192.168.241.%d", group.GroupNo),
						"static_override": gorm.Expr("?::jsonb", string(raw)), "last_error": "",
					}).Error
			}
			return tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
				Update("static_override", gorm.Expr("?::jsonb", string(raw))).Error
		}
		return tx.Create(&model.GroupEnvironment{
			GroupID: group.ID, HostID: input.HostID, ContainerIP: fmt.Sprintf("192.168.241.%d", group.GroupNo),
			BasePort: input.BasePort, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
			SSHUser: sshUser, StaticOverride: override, Status: model.EnvStaticOnly,
		}).Error
	})
}

// Reconcile 手动触发单机网关对账。
func (s *AdminHostService) Reconcile(ctx context.Context, id int64) (*HostDTO, error) {
	host, err := s.loadHost(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.gateway.ReconcileHost(ctx, host); err != nil {
		return nil, err
	}
	return s.loadDTO(ctx, id)
}

func (s *AdminHostService) normalize(input HostInput) (model.LabHost, error) {
	host := model.LabHost{
		Name:              strings.TrimSpace(input.Name),
		IP:                strings.TrimSpace(input.IP),
		PublicIP:          strings.TrimSpace(input.PublicIP),
		DockerPort:        input.DockerPort,
		TLSCertDir:        strings.TrimSpace(input.TLSCertDir),
		GatewayContainer:  strings.TrimSpace(input.GatewayContainer),
		GatewayConfDir:    strings.TrimSpace(input.GatewayConfDir),
		BaseImage:         strings.TrimSpace(input.BaseImage),
		Managed:           input.Managed,
		MaxGroups:         input.MaxGroups,
		AllowedGroupRange: input.AllowedGroupRange,
		CPULimitCores:     input.CPULimitCores,
		MemoryLimitMB:     input.MemoryLimitMB,
		Enabled:           input.Enabled,
	}
	if host.Name == "" || host.IP == "" {
		return host, response.BadRequest("name 与 ip 必填")
	}
	if utf8.RuneCountInString(host.Name) > 64 {
		return host, response.BadRequest("宿主机名称不能超过 64 个字符")
	}
	if host.DockerPort == 0 {
		host.DockerPort = 2376
	}
	if host.DockerPort < 1 || host.DockerPort > 65535 {
		return host, response.BadRequest("docker_port 必须在 1..65535 之间")
	}
	if host.MaxGroups < 1 || host.MaxGroups > 250 {
		return host, response.BadRequest("max_groups 必须在 1..250 之间")
	}
	if host.CPULimitCores < 1 || host.MemoryLimitMB < 512 {
		return host, response.BadRequest("cpu_limit_cores 与 memory_limit_mb 必须为正")
	}
	if host.GatewayContainer == "" {
		host.GatewayContainer = "lab-stream-gateway"
	}
	if host.GatewayConfDir == "" {
		host.GatewayConfDir = "/etc/nginx/gateway"
	}
	if !gatewayDirPattern.MatchString(host.GatewayConfDir) || strings.Contains(host.GatewayConfDir, "..") {
		return host, response.BadRequest("gateway_conf_dir 必须是合法绝对路径，仅允许字母、数字、/、_、.、-")
	}
	if input.AllowedGroupRange != nil {
		if err := envprovider.ValidateAllowedGroupRange(*input.AllowedGroupRange); err != nil {
			return host, response.BadRequest(err.Error())
		}
	}
	if host.Managed && host.BaseImage == "" {
		return host, response.BadRequest("托管宿主机必须配置 base_image")
	}
	if host.Managed && host.PublicIP == "" {
		return host, response.BadRequest("托管宿主机必须配置 public_ip")
	}
	if host.Managed && host.TLSCertDir == "" && !strings.HasPrefix(host.IP, "unix://") {
		return host, response.BadRequest("托管宿主机必须配置 mTLS 客户端证书目录")
	}
	if host.TLSCertDir != "" {
		clean := filepath.Clean(host.TLSCertDir)
		if !filepath.IsAbs(clean) {
			return host, response.BadRequest("tls_cert_dir 必须是绝对路径")
		}
		rel, err := filepath.Rel(s.certRoot, clean)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return host, response.BadRequest("tls_cert_dir 必须位于只读挂载目录 " + s.certRoot)
		}
	}
	return host, nil
}

func (s *AdminHostService) occupancy(ctx context.Context) (map[int64]int64, error) {
	type row struct {
		HostID int64
		Total  int64
	}
	var rows []row
	if err := s.db.WithContext(ctx).Model(&model.GroupEnvironment{}).
		Select("host_id, count(*) AS total").
		Where("status IN ?", model.CapacityEnvStatuses).
		Group("host_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[int64]int64, len(rows))
	for _, item := range rows {
		result[item.HostID] = item.Total
	}
	return result, nil
}

func (s *AdminHostService) loadHost(ctx context.Context, id int64) (*model.LabHost, error) {
	var host model.LabHost
	if err := s.db.WithContext(ctx).First(&host, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("宿主机不存在")
		}
		return nil, err
	}
	return &host, nil
}

func (s *AdminHostService) loadGroup(ctx context.Context, id int64) (*model.LabGroup, error) {
	var group model.LabGroup
	if err := s.db.WithContext(ctx).First(&group, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("小组不存在")
		}
		return nil, err
	}
	return &group, nil
}

func (s *AdminHostService) loadDTO(ctx context.Context, id int64) (*HostDTO, error) {
	host, err := s.loadHost(ctx, id)
	if err != nil {
		return nil, err
	}
	occupancy, err := s.occupancy(ctx)
	if err != nil {
		return nil, err
	}
	online := false
	if s.runtime != nil {
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		online = s.runtime.Ping(pingCtx, host) == nil
		cancel()
	}
	dto := hostDTO(host, occupancy[id], online)
	return &dto, nil
}

func hostDTO(host *model.LabHost, occupied int64, online bool) HostDTO {
	return HostDTO{
		ID: host.ID, Name: host.Name, IP: host.IP, PublicIP: host.PublicIP,
		DockerPort: host.DockerPort, TLSCertDir: host.TLSCertDir,
		GatewayContainer: host.GatewayContainer, GatewayConfDir: host.GatewayConfDir,
		BaseImage: host.BaseImage, Managed: host.Managed, MaxGroups: host.MaxGroups,
		Occupied: occupied, AllowedGroupRange: host.AllowedGroupRange,
		CPULimitCores: host.CPULimitCores, MemoryLimitMB: host.MemoryLimitMB,
		Enabled: host.Enabled, DesiredConfigVersion: host.DesiredConfigVersion,
		AppliedConfigVersion: host.AppliedConfigVersion, Online: online,
	}
}
