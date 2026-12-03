// Package envprovider 管理宿主机容器生命周期与整机 Nginx Stream 网关发布。
package envprovider

import (
	"context"
	"fmt"
	"sync"

	"njudilab/internal/model"
)

// ContainerSpec 是一个小组容器的创建参数。
type ContainerSpec struct {
	Name          string
	Image         string
	EnvID         int64
	GroupNo       int
	IP            string
	CPUCores      int
	MemoryMB      int
	WorkspaceHost string
}

// ContainerInfo 是容器运行时的最小快照。
type ContainerInfo struct {
	ID      string
	Name    string
	Status  string
	Running bool
	IP      string
	Labels  map[string]string
}

// Runtime 抽象宿主机 Docker 操作，便于用假实现测试状态机。
type Runtime interface {
	Ping(ctx context.Context, host *model.LabHost) error
	Create(ctx context.Context, host *model.LabHost, spec ContainerSpec) (string, error)
	Start(ctx context.Context, host *model.LabHost, containerID string) error
	Stop(ctx context.Context, host *model.LabHost, containerID string) error
	Remove(ctx context.Context, host *model.LabHost, containerID string) error
	Inspect(ctx context.Context, host *model.LabHost, containerID string) (ContainerInfo, bool, error)
	FindByEnvID(ctx context.Context, host *model.LabHost, envID int64) ([]ContainerInfo, error)
	Exec(ctx context.Context, host *model.LabHost, containerID string, cmd []string, stdin []byte) (exitCode int, output string, err error)
	CopyFiles(ctx context.Context, host *model.LabHost, containerID, destDir string, files map[string]string) error
}

// StreamConfig 是一次整机发布需要的三个配置文本。
type StreamConfig struct {
	Stream  string
	Version string
	Test    string
}

// GatewayTransport 抽象宿主机网关容器上的文件写入、校验、切换与探活。
type GatewayTransport interface {
	Prepare(ctx context.Context, host *model.LabHost, version int64, cfg StreamConfig) error
	Test(ctx context.Context, host *model.LabHost, version int64) error
	Activate(ctx context.Context, host *model.LabHost, version int64) error
	Probe(ctx context.Context, host *model.LabHost) (string, error)
	Cleanup(ctx context.Context, host *model.LabHost, keep int64) error
}

// KeyedMutex 提供按 int64 键的进程内互斥锁。
type KeyedMutex struct {
	locks sync.Map
}

// Lock 获取键锁并返回解锁函数。
func (k *KeyedMutex) Lock(key int64) func() {
	value, _ := k.locks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// TryLock 尝试获取键锁；已被占用时返回 false，不阻塞。
func (k *KeyedMutex) TryLock(key int64) (func(), bool) {
	value, _ := k.locks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, false
	}
	return mu.Unlock, true
}

func versionString(version int64) string { return fmt.Sprintf("v%d", version) }
