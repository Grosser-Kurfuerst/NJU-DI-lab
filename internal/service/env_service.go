package service

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"njudilab/internal/envprovider"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/response"
)

// ManagedEnvProvider 是学生端环境生命周期所需的托管实现。
type ManagedEnvProvider interface {
	Provision(ctx context.Context, groupID int64) (*model.GroupEnvironment, error)
	Start(ctx context.Context, groupID int64) error
	Stop(ctx context.Context, groupID int64) error
	Reset(ctx context.Context, groupID int64, confirmGroupName string) error
	UpdatePorts(ctx context.Context, groupID int64, expectedVersion int,
		mappings []model.PortMapping) error
}

// EnvService 组装学生端环境视图与静态写保护。
type EnvService struct {
	db      *gorm.DB
	cipher  *crypto.Cipher
	managed ManagedEnvProvider
	static  *envprovider.StaticProvider
	factory *envprovider.EnvFactory
}

// NewEnvService 构造环境服务；localDockerHostAddr 是本机 Docker Socket 托管模式下的
// ClickHouse 主机地址（LOCAL_DOCKER_HOST_ADDR），普通远程部署可传空。
func NewEnvService(db *gorm.DB, cipher *crypto.Cipher, managed ManagedEnvProvider,
	localDockerHostAddr string) *EnvService {
	return &EnvService{
		db: db, cipher: cipher, managed: managed,
		static:  envprovider.NewStaticProvider(db, cipher),
		factory: envprovider.NewEnvFactory(db, localDockerHostAddr),
	}
}

// PortMappingDTO 是不可变的三条锁定端口。
type PortMappingDTO struct {
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Remark        string `json:"remark"`
}

// MyEnvDTO 是学生端环境卡片视图。
type MyEnvDTO struct {
	State              string              `json:"state"`
	Mode               string              `json:"mode,omitempty"`
	Status             string              `json:"status,omitempty"`
	LastError          string              `json:"last_error,omitempty"`
	GroupID            int64               `json:"group_id,omitempty"`
	GroupNo            int                 `json:"group_no,omitempty"`
	GroupName          string              `json:"group_name,omitempty"`
	GatewaySyncWarning bool                `json:"gateway_sync_warning"`
	SSHCommand         string              `json:"ssh_command,omitempty"`
	SSHUser            string              `json:"ssh_user,omitempty"`
	SSHPassword        string              `json:"ssh_password,omitempty"`
	PortConfigVersion  int                 `json:"port_config_version,omitempty"`
	LockedPorts        []PortMappingDTO    `json:"locked_ports,omitempty"`
	CustomPorts        []model.PortMapping `json:"custom_ports,omitempty"`
	StaticNote         string              `json:"static_note,omitempty"`
	PortRangeHint      string              `json:"port_range_hint,omitempty"`
}

// MyEnv 返回当前学生所在小组的环境状态；明文密码仅在此处按需解密。
func (s *EnvService) MyEnv(ctx context.Context, uid int64) (*MyEnvDTO, error) {
	group, err := s.memberGroup(ctx, uid)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return &MyEnvDTO{State: "UNPROVISIONED"}, nil
	}
	return s.myEnvForGroup(ctx, group)
}

// Provision 开通本组托管环境，在途重复请求返回当前状态。
func (s *EnvService) Provision(ctx context.Context, uid int64) (*MyEnvDTO, error) {
	group, err := s.memberGroup(ctx, uid)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, response.NotFound("你尚未加入小组")
	}
	if err := s.static.GuardWrite(ctx, group.ID); err != nil {
		return nil, err
	}
	if _, err := s.managed.Provision(ctx, group.ID); err != nil {
		return nil, err
	}
	return s.myEnvForGroup(ctx, group)
}

// Start 启动本组已停止的托管容器。
func (s *EnvService) Start(ctx context.Context, uid int64) error {
	group, err := s.requireMemberGroup(ctx, uid)
	if err != nil {
		return err
	}
	if err := s.static.GuardWrite(ctx, group.ID); err != nil {
		return err
	}
	return s.managed.Start(ctx, group.ID)
}

// Stop 停止本组运行中的托管容器。
func (s *EnvService) Stop(ctx context.Context, uid int64) error {
	group, err := s.requireMemberGroup(ctx, uid)
	if err != nil {
		return err
	}
	if err := s.static.GuardWrite(ctx, group.ID); err != nil {
		return err
	}
	return s.managed.Stop(ctx, group.ID)
}

// Reset 二次确认后保留 /workspace 重建容器。
func (s *EnvService) Reset(ctx context.Context, uid int64, confirmGroupName string) (*MyEnvDTO, error) {
	group, err := s.requireMemberGroup(ctx, uid)
	if err != nil {
		return nil, err
	}
	if err := s.static.GuardWrite(ctx, group.ID); err != nil {
		return nil, err
	}
	if err := s.managed.Reset(ctx, group.ID, confirmGroupName); err != nil {
		return nil, err
	}
	return s.myEnvForGroup(ctx, group)
}

// UpdatePorts 乐观锁更新并热发布自配端口。
func (s *EnvService) UpdatePorts(ctx context.Context, uid int64, expectedVersion int,
	mappings []model.PortMapping) (*MyEnvDTO, error) {
	group, err := s.requireMemberGroup(ctx, uid)
	if err != nil {
		return nil, err
	}
	if err := s.static.GuardWrite(ctx, group.ID); err != nil {
		return nil, err
	}
	if err := s.managed.UpdatePorts(ctx, group.ID, expectedVersion, mappings); err != nil {
		return nil, err
	}
	return s.myEnvForGroup(ctx, group)
}

// ResolveClickHouseEndpoint 供 M3 数据源探活统一解析端点。
func (s *EnvService) ResolveClickHouseEndpoint(ctx context.Context, groupID int64) (*envprovider.ClickHouseEndpoint, error) {
	return s.factory.ResolveClickHouseEndpoint(ctx, groupID)
}

// ResolveClickHouseEndpointTx 在调用方事务内解析端点，供持有行锁的写事务复用同一连接。
func (s *EnvService) ResolveClickHouseEndpointTx(tx *gorm.DB, groupID int64) (*envprovider.ClickHouseEndpoint, error) {
	return s.factory.ResolveClickHouseEndpointTx(tx, groupID)
}

func (s *EnvService) memberGroup(ctx context.Context, uid int64) (*model.LabGroup, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", uid).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var group model.LabGroup
	if err := s.db.WithContext(ctx).First(&group, member.GroupID).Error; err != nil {
		return nil, err
	}
	return &group, nil
}

func (s *EnvService) requireMemberGroup(ctx context.Context, uid int64) (*model.LabGroup, error) {
	group, err := s.memberGroup(ctx, uid)
	if err != nil {
		return nil, err
	}
	if group == nil {
		return nil, response.NotFound("你尚未加入小组")
	}
	return group, nil
}

func (s *EnvService) myEnvForGroup(ctx context.Context, group *model.LabGroup) (*MyEnvDTO, error) {
	dto := &MyEnvDTO{State: "UNPROVISIONED", GroupID: group.ID, GroupNo: group.GroupNo, GroupName: group.Name}
	var env model.GroupEnvironment
	err := s.db.WithContext(ctx).Where("group_id = ?", group.ID).First(&env).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return dto, nil
	}
	if err != nil {
		return nil, err
	}
	var host model.LabHost
	if err := s.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		return nil, err
	}
	if !host.Managed {
		return s.staticView(ctx, dto, &env, &host)
	}
	if env.Status == model.EnvStaticOnly {
		return dto, nil
	}
	dto.State = "MANAGED"
	dto.Mode = "MANAGED"
	dto.Status = env.Status
	dto.LastError = env.LastError
	dto.SSHUser = env.SSHUser
	dto.GatewaySyncWarning = host.DesiredConfigVersion > host.AppliedConfigVersion
	dto.PortConfigVersion = env.PortConfigVersion
	dto.CustomPorts = env.PortMappings
	dto.LockedPorts = lockedPorts(env.BasePort)
	if env.SSHPasswordEnc != "" {
		password, err := s.cipher.Decrypt(env.SSHPasswordEnc)
		if err != nil {
			return nil, err
		}
		dto.SSHPassword = password
	}
	sshHost := host.PublicIP
	if sshHost == "" {
		sshHost = host.IP
	}
	dto.SSHCommand = sshCommand(sshHost, env.BasePort, dto.SSHUser)
	return dto, nil
}

func (s *EnvService) staticView(ctx context.Context, dto *MyEnvDTO, env *model.GroupEnvironment,
	host *model.LabHost) (*MyEnvDTO, error) {
	dto.State = "STATIC"
	dto.Mode = "STATIC"
	dto.Status = env.Status
	if env.StaticOverride == nil {
		return dto, nil
	}
	override := env.StaticOverride
	password, err := s.static.DecryptPassword(override)
	if err != nil {
		return nil, err
	}
	dto.SSHUser = override.SSHUser
	dto.SSHPassword = password
	dto.SSHCommand = sshCommand(override.SSHHost, override.SSHPort, override.SSHUser)
	dto.StaticNote = override.Note
	dto.PortRangeHint = override.PortRangeHint
	return dto, nil
}

func lockedPorts(basePort int) []PortMappingDTO {
	return []PortMappingDTO{
		{HostPort: basePort, ContainerPort: 22, Remark: "SSH"},
		{HostPort: basePort + 1, ContainerPort: 8123, Remark: "ClickHouse HTTP"},
		{HostPort: basePort + 2, ContainerPort: 9000, Remark: "ClickHouse TCP"},
	}
}

func sshCommand(host string, port int, user string) string {
	return fmt.Sprintf("ssh -p %d %s@%s", port, user, host)
}
