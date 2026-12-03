package model

import "time"

// 环境状态常量。
const (
	EnvProvisioning = "PROVISIONING"
	EnvRunning      = "RUNNING"
	EnvStopped      = "STOPPED"
	EnvResetting    = "RESETTING"
	EnvStaticOnly   = "STATIC_ONLY"
	EnvError        = "ERROR"
)

// CapacityEnvStatuses 是占用宿主机容量的状态（ERROR 可能仍持有容器或工作区）。
var CapacityEnvStatuses = []string{EnvProvisioning, EnvRunning, EnvStopped, EnvResetting, EnvError}

// RenderEnvStatuses 是整机网关渲染集合；首次开通的 PROVISIONING 组需显式 include。
var RenderEnvStatuses = []string{EnvRunning, EnvStopped, EnvResetting}

// PortMapping 是学生自配的宿主机端口到容器端口映射。
type PortMapping struct {
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Remark        string `json:"remark"`
}

// StaticOverride 是静态模式的独立连接信息，与托管字段彻底隔离。
type StaticOverride struct {
	SSHHost        string `json:"ssh_host"`
	SSHPort        int    `json:"ssh_port"`
	SSHUser        string `json:"ssh_user"`
	SSHPasswordEnc string `json:"ssh_password_enc"`
	CHHTTPHost     string `json:"ch_http_host"`
	CHHTTPPort     int    `json:"ch_http_port"`
	CHTCPPort      int    `json:"ch_tcp_port"`
	PortRangeHint  string `json:"port_range_hint"`
	Note           string `json:"note"`
}

// GroupSnapshot 是整机网关快照中的托管组路由。
type GroupSnapshot struct {
	EnvID       int64         `json:"env_id"`
	GroupNo     int           `json:"group_no"`
	ContainerIP string        `json:"container_ip"`
	BasePort    int           `json:"base_port"`
	CustomPorts []PortMapping `json:"custom_ports"`
}

// HostSnapshot 是宿主机上一次确认生效的完整网关映射。
type HostSnapshot struct {
	Version int64           `json:"version"`
	Groups  []GroupSnapshot `json:"groups"`
}

// LabHost 是实验宿主机，managed 是托管/静态回退的唯一权威开关。
type LabHost struct {
	ID                   int64        `gorm:"column:id;primaryKey"`
	Name                 string       `gorm:"column:name"`
	IP                   string       `gorm:"column:ip"`
	PublicIP             string       `gorm:"column:public_ip"`
	DockerPort           int          `gorm:"column:docker_port"`
	TLSCertDir           string       `gorm:"column:tls_cert_dir"`
	GatewayContainer     string       `gorm:"column:gateway_container"`
	GatewayConfDir       string       `gorm:"column:gateway_conf_dir"`
	BaseImage            string       `gorm:"column:base_image"`
	Managed              bool         `gorm:"column:managed"`
	MaxGroups            int          `gorm:"column:max_groups"`
	AllowedGroupRange    *string      `gorm:"column:allowed_group_range"`
	CPULimitCores        int          `gorm:"column:cpu_limit_cores"`
	MemoryLimitMB        int          `gorm:"column:memory_limit_mb"`
	Enabled              bool         `gorm:"column:enabled"`
	DesiredConfigVersion int64        `gorm:"column:desired_config_version"`
	AppliedConfigVersion int64        `gorm:"column:applied_config_version"`
	LastAppliedSnapshot  HostSnapshot `gorm:"column:last_applied_snapshot;type:jsonb;serializer:json"`
	CreatedAt            time.Time    `gorm:"column:created_at"`
	UpdatedAt            time.Time    `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (LabHost) TableName() string { return "lab_hosts" }

// GroupEnvironment 是小组托管环境或纯静态环境。
type GroupEnvironment struct {
	ID                int64           `gorm:"column:id;primaryKey"`
	GroupID           int64           `gorm:"column:group_id"`
	HostID            int64           `gorm:"column:host_id"`
	ContainerID       string          `gorm:"column:container_id"`
	ContainerName     string          `gorm:"column:container_name"`
	ContainerIP       string          `gorm:"column:container_ip"`
	BasePort          int             `gorm:"column:base_port"`
	PortMappings      []PortMapping   `gorm:"column:port_mappings;type:jsonb;serializer:json"`
	PortConfigVersion int             `gorm:"column:port_config_version"`
	SSHUser           string          `gorm:"column:ssh_user"`
	SSHPasswordEnc    string          `gorm:"column:ssh_password_enc"`
	StaticOverride    *StaticOverride `gorm:"column:static_override;type:jsonb;serializer:json"`
	Status            string          `gorm:"column:status"`
	LastError         string          `gorm:"column:last_error"`
	CreatedAt         time.Time       `gorm:"column:created_at"`
	UpdatedAt         time.Time       `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (GroupEnvironment) TableName() string { return "group_environments" }
