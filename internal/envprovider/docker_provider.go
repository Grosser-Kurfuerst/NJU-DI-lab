package envprovider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/response"
)

var (
	errHostFull            = errors.New("宿主机容量已满")
	errAlreadyProvisioning = errors.New("环境正在开通中")
)

const initPasswordScript = `if [ ! -f /var/lib/lab-init/.initialized ]; then chpasswd && touch /var/lib/lab-init/.initialized && chmod 600 /var/lib/lab-init/.initialized; fi`

// DockerManagedProvider 实现两段式开通、启停、保数据重置与启动恢复。
type DockerManagedProvider struct {
	db         *gorm.DB
	cipher     *crypto.Cipher
	runtime    Runtime
	gateway    *StreamGateway
	maxGroupNo int
	timeout    time.Duration
	groupLocks KeyedMutex
	lockGroup  func(tx *gorm.DB, groupID int64) error
}

// NewDockerManagedProvider 构造托管环境提供器。
func NewDockerManagedProvider(db *gorm.DB, cipher *crypto.Cipher, runtime Runtime,
	gateway *StreamGateway, maxGroupNo int, timeout time.Duration,
	lockGroup func(tx *gorm.DB, groupID int64) error) *DockerManagedProvider {
	if lockGroup == nil {
		lockGroup = func(tx *gorm.DB, groupID int64) error {
			return tx.Model(&model.LabGroup{}).Where("id = ?", groupID).Update("locked", true).Error
		}
	}
	return &DockerManagedProvider{
		db: db, cipher: cipher, runtime: runtime, gateway: gateway,
		maxGroupNo: maxGroupNo, timeout: timeout, lockGroup: lockGroup,
	}
}

// LockGroup 获取组生命周期锁。
func (p *DockerManagedProvider) LockGroup(groupID int64) func() {
	return p.groupLocks.Lock(groupID)
}

func (p *DockerManagedProvider) opCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if p.timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, p.timeout)
}

// Provision 执行两段式开通；失败重试复用同一环境记录与远端容器。
func (p *DockerManagedProvider) Provision(ctx context.Context, groupID int64) (*model.GroupEnvironment, error) {
	unlock, ok := p.groupLocks.TryLock(groupID)
	if !ok {
		env, err := p.loadEnv(ctx, groupID)
		if err != nil {
			return nil, err
		}
		if env == nil {
			return nil, response.Conflict(response.CodeOwnershipConflict, "环境正在开通中，请稍候刷新")
		}
		var host model.LabHost
		if err := p.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
			return nil, err
		}
		if !host.Managed {
			return nil, response.New(response.CodeStaticReadOnly, http.StatusForbidden,
				"宿主机已切换为静态模式，无法执行托管操作")
		}
		if env.Status == model.EnvProvisioning || env.Status == model.EnvRunning {
			return env, nil
		}
		return nil, response.Conflict(response.CodeOwnershipConflict, "环境正在处理其他操作，请稍后刷新")
	}
	defer unlock()
	ctx, cancel := p.opCtx(ctx)
	defer cancel()

	group, err := p.loadGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if group.GroupNo < 1 || group.GroupNo > p.maxGroupNo {
		return nil, response.BadRequest(fmt.Sprintf("组号 %d 超出受管端口段 1..%d", group.GroupNo, p.maxGroupNo))
	}
	env, err := p.loadEnv(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if env != nil {
		switch env.Status {
		case model.EnvRunning, model.EnvStopped:
			return nil, response.Conflict(response.CodeOwnershipConflict, "实验环境已开通")
		case model.EnvProvisioning, model.EnvError:
			return p.recoverProvisioningLocked(ctx, group, env.ID, true)
		case model.EnvStaticOnly:
			// 纯静态组允许复用同一条记录转为托管。
		default:
			return nil, response.Conflict(response.CodeOwnershipConflict, "环境当前状态不允许开通")
		}
	}

	host, err := p.reserveHost(ctx, group)
	if err != nil {
		return nil, err
	}
	if env != nil {
		// reserveHost 已更新该记录。
		env, err = p.loadEnv(ctx, groupID)
		if err != nil {
			return nil, err
		}
	} else {
		env, err = p.loadEnv(ctx, groupID)
		if err != nil || env == nil {
			return nil, response.New(response.CodeInternal, http.StatusInternalServerError, "预占环境记录失败")
		}
	}
	return p.provisionOnHost(ctx, group, env, host)
}

func (p *DockerManagedProvider) loadGroup(ctx context.Context, groupID int64) (*model.LabGroup, error) {
	var group model.LabGroup
	if err := p.db.WithContext(ctx).First(&group, groupID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("小组不存在")
		}
		return nil, err
	}
	return &group, nil
}

func (p *DockerManagedProvider) loadEnv(ctx context.Context, groupID int64) (*model.GroupEnvironment, error) {
	var env model.GroupEnvironment
	err := p.db.WithContext(ctx).Where("group_id = ?", groupID).First(&env).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &env, nil
}

func (p *DockerManagedProvider) reserveHost(ctx context.Context, group *model.LabGroup) (*model.LabHost, error) {
	var hosts []model.LabHost
	if err := p.db.WithContext(ctx).Where("managed = ? AND enabled = ?", true, true).Find(&hosts).Error; err != nil {
		return nil, err
	}
	type candidate struct {
		host model.LabHost
		load int64
	}
	var candidates []candidate
	for _, host := range hosts {
		if !GroupAllowedByRange(host.AllowedGroupRange, group.GroupNo) {
			continue
		}
		var load int64
		if err := p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).
			Where("host_id = ? AND status IN ?", host.ID, model.CapacityEnvStatuses).
			Count(&load).Error; err != nil {
			return nil, err
		}
		candidates = append(candidates, candidate{host: host, load: load})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].load != candidates[j].load {
			return candidates[i].load < candidates[j].load
		}
		return candidates[i].host.ID < candidates[j].host.ID
	})
	for _, item := range candidates {
		host, err := p.reserveOne(ctx, group, item.host)
		if err == nil {
			return host, nil
		}
		if errors.Is(err, errHostFull) {
			continue
		}
		if errors.Is(err, errAlreadyProvisioning) {
			return nil, response.Conflict(response.CodeOwnershipConflict, "环境正在开通中，请稍候刷新")
		}
		return nil, err
	}
	return nil, response.Conflict(response.CodeHostFull, "所有宿主机托管名额已满，请联系管理员扩容")
}

func (p *DockerManagedProvider) reserveOne(ctx context.Context, group *model.LabGroup, candidate model.LabHost) (*model.LabHost, error) {
	err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var lockedGroup model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&lockedGroup, group.ID).Error; err != nil {
			return err
		}
		var env model.GroupEnvironment
		envErr := tx.Where("group_id = ?", group.ID).First(&env).Error
		if envErr != nil && !errors.Is(envErr, gorm.ErrRecordNotFound) {
			return envErr
		}
		if envErr == nil {
			if env.Status == model.EnvRunning || env.Status == model.EnvStopped {
				return response.Conflict(response.CodeOwnershipConflict, "实验环境已开通")
			}
			if env.Status == model.EnvProvisioning || env.Status == model.EnvError {
				return errAlreadyProvisioning
			}
			if env.Status != model.EnvStaticOnly {
				return response.Conflict(response.CodeOwnershipConflict, "环境当前状态不允许开通")
			}
		}
		var host model.LabHost
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&host, candidate.ID).Error; err != nil {
			return err
		}
		if !host.Managed || !host.Enabled || !GroupAllowedByRange(host.AllowedGroupRange, group.GroupNo) {
			return errHostFull
		}
		var used int64
		if err := tx.Model(&model.GroupEnvironment{}).
			Where("host_id = ? AND status IN ?", host.ID, model.CapacityEnvStatuses).
			Count(&used).Error; err != nil {
			return err
		}
		occupies := envErr == nil && env.HostID == host.ID && slices.Contains(model.CapacityEnvStatuses, env.Status)
		if !occupies {
			if used >= int64(host.MaxGroups) {
				return errHostFull
			}
		}
		password, err := randomPassword()
		if err != nil {
			return err
		}
		enc, err := p.cipher.Encrypt(password)
		if err != nil {
			return err
		}
		if envErr != nil {
			env = model.GroupEnvironment{
				GroupID: group.ID, HostID: host.ID, ContainerIP: fmt.Sprintf("192.168.241.%d", group.GroupNo),
				BasePort: 20000 + group.GroupNo*20, PortMappings: []model.PortMapping{},
				PortConfigVersion: 1, SSHUser: "root", SSHPasswordEnc: enc,
				Status: model.EnvProvisioning,
			}
			if err := tx.Create(&env).Error; err != nil {
				return err
			}
			name := fmt.Sprintf("lab-group-%d-env-%d", group.GroupNo, env.ID)
			return tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
				Update("container_name", name).Error
		}
		return tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
			"host_id": host.ID, "container_ip": fmt.Sprintf("192.168.241.%d", group.GroupNo),
			"base_port":        20000 + group.GroupNo*20,
			"container_name":   fmt.Sprintf("lab-group-%d-env-%d", group.GroupNo, env.ID),
			"ssh_user":         "root",
			"ssh_password_enc": enc, "status": model.EnvProvisioning, "last_error": "",
		}).Error
	})
	if err != nil {
		return nil, err
	}
	host := candidate
	return &host, nil
}

func (p *DockerManagedProvider) provisionOnHost(ctx context.Context, group *model.LabGroup,
	env *model.GroupEnvironment, host *model.LabHost) (*model.GroupEnvironment, error) {
	info, err := p.ensureContainer(ctx, host, env, group.GroupNo)
	if err != nil {
		p.markLastError(env.ID, err)
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError,
			"创建实验容器失败，请稍后重试")
	}
	enc, plain, err := p.ensurePassword(env)
	if err != nil {
		p.markLastError(env.ID, err)
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError, "初始化凭据失败")
	}
	if code, out, err := p.runtime.Exec(ctx, host, info.ID, []string{"sh", "-c", initPasswordScript},
		[]byte("root:"+plain+"\n")); err != nil || code != 0 {
		p.markLastError(env.ID, fmt.Errorf("密码初始化失败: %v %s", err, out))
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError, "初始化容器密码失败")
	}
	if err := p.persistContainer(ctx, env.ID, info.ID, enc); err != nil {
		return nil, err
	}
	unlock, err := p.gateway.LockHost(ctx, host.ID)
	if err != nil {
		return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机网关繁忙，请稍后重试")
	}
	defer unlock()
	if err := p.gateway.PublishLocked(ctx, host, &env.ID); err != nil {
		p.markLastError(env.ID, err)
		return nil, err
	}
	if err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
			"status": model.EnvRunning, "last_error": "", "container_id": info.ID,
		}).Error; err != nil {
			return err
		}
		return p.lockGroup(tx, group.ID)
	}); err != nil {
		return nil, err
	}
	return p.loadEnv(ctx, group.ID)
}

func (p *DockerManagedProvider) ensureContainer(ctx context.Context, host *model.LabHost,
	env *model.GroupEnvironment, groupNo int) (ContainerInfo, error) {
	if env.ContainerID != "" {
		info, found, err := p.runtime.Inspect(ctx, host, env.ContainerID)
		if err != nil {
			return ContainerInfo{}, err
		}
		if found {
			return p.ensureStarted(ctx, host, info)
		}
	}
	infos, err := p.runtime.FindByEnvID(ctx, host, env.ID)
	if err != nil {
		return ContainerInfo{}, err
	}
	if len(infos) > 0 {
		return p.ensureStarted(ctx, host, infos[0])
	}
	spec := p.containerSpec(host, env, groupNo)
	id, err := p.runtime.Create(ctx, host, spec)
	if err != nil {
		return ContainerInfo{}, err
	}
	if err := p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
		Update("container_id", id).Error; err != nil {
		return ContainerInfo{}, err
	}
	info, found, err := p.runtime.Inspect(ctx, host, id)
	if err != nil || !found {
		return ContainerInfo{}, fmt.Errorf("创建容器后无法 inspect: %v", err)
	}
	return p.ensureStarted(ctx, host, info)
}

func (p *DockerManagedProvider) ensureStarted(ctx context.Context, host *model.LabHost, info ContainerInfo) (ContainerInfo, error) {
	if info.Running {
		return info, nil
	}
	if err := p.runtime.Start(ctx, host, info.ID); err != nil {
		return ContainerInfo{}, err
	}
	info.Running = true
	info.Status = "running"
	return info, nil
}

func (p *DockerManagedProvider) recoverProvisioningLocked(ctx context.Context, group *model.LabGroup,
	envID int64, allowCreate bool) (*model.GroupEnvironment, error) {
	var env model.GroupEnvironment
	if err := p.db.WithContext(ctx).First(&env, envID).Error; err != nil {
		return nil, err
	}
	if env.Status != model.EnvProvisioning && env.Status != model.EnvError {
		return &env, nil
	}
	var host model.LabHost
	if err := p.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		return nil, err
	}
	if !host.Managed {
		p.setStatus(env.ID, model.EnvError, "宿主机已切换为静态模式")
		return nil, response.New(response.CodeStaticReadOnly, http.StatusForbidden, "宿主机已切换为静态模式")
	}
	var info ContainerInfo
	var err error
	if allowCreate {
		info, err = p.ensureContainer(ctx, &host, &env, group.GroupNo)
	} else {
		infos, listErr := p.runtime.FindByEnvID(ctx, &host, env.ID)
		if listErr != nil {
			p.setStatus(env.ID, model.EnvError, listErr.Error())
			return nil, response.New(response.CodeInternal, http.StatusInternalServerError,
				"宿主机不可达，环境保留待重试")
		}
		if len(infos) == 0 {
			p.releaseReservation(ctx, &env)
			return nil, nil
		}
		info, err = p.ensureStarted(ctx, &host, infos[0])
		if err == nil {
			env.ContainerID = info.ID
		}
	}
	if err != nil {
		infos, listErr := p.runtime.FindByEnvID(ctx, &host, env.ID)
		if listErr == nil && len(infos) == 0 {
			p.releaseReservation(ctx, &env)
			return nil, response.Conflict(response.CodeEnvNotReady, "容器已不存在，预占已释放，请重新开通")
		}
		p.setStatus(env.ID, model.EnvError, err.Error())
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError,
			"宿主机不可达，环境保留待重试")
	}
	enc, plain, err := p.ensurePassword(&env)
	if err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError, "初始化凭据失败")
	}
	if code, out, err := p.runtime.Exec(ctx, &host, info.ID, []string{"sh", "-c", initPasswordScript},
		[]byte("root:"+plain+"\n")); err != nil || code != 0 {
		p.setStatus(env.ID, model.EnvError, fmt.Sprintf("密码初始化失败: %v %s", err, out))
		return nil, response.New(response.CodeInternal, http.StatusInternalServerError, "初始化容器密码失败")
	}
	if err := p.persistContainer(ctx, env.ID, info.ID, enc); err != nil {
		return nil, err
	}
	unlock, err := p.gateway.LockHost(ctx, host.ID)
	if err != nil {
		return nil, response.Conflict(response.CodeOwnershipConflict, "宿主机网关繁忙，请稍后重试")
	}
	defer unlock()
	if err := p.gateway.PublishLocked(ctx, &host, &env.ID); err != nil {
		p.markLastError(env.ID, err)
		return nil, err
	}
	if err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
			"status": model.EnvRunning, "last_error": "", "container_id": info.ID,
		}).Error; err != nil {
			return err
		}
		return p.lockGroup(tx, group.ID)
	}); err != nil {
		return nil, err
	}
	return p.loadEnv(ctx, group.ID)
}

func (p *DockerManagedProvider) releaseReservation(ctx context.Context, env *model.GroupEnvironment) {
	if env.StaticOverride != nil {
		_ = p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
			"status": model.EnvStaticOnly, "last_error": "",
		}).Error
		return
	}
	_ = p.db.WithContext(ctx).Delete(&model.GroupEnvironment{}, env.ID).Error
}

// Start 启动已停止容器。
func (p *DockerManagedProvider) Start(ctx context.Context, groupID int64) error {
	unlock := p.LockGroup(groupID)
	defer unlock()
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	env, host, err := p.loadManagedEnv(ctx, groupID)
	if err != nil {
		return err
	}
	if env.Status == model.EnvRunning {
		return response.Conflict(response.CodeOwnershipConflict, "实验环境已在运行")
	}
	if env.Status != model.EnvStopped {
		return response.Conflict(response.CodeOwnershipConflict, "当前状态无法启动")
	}
	if err := p.runtime.Start(ctx, host, env.ContainerID); err != nil {
		return response.New(response.CodeInternal, http.StatusInternalServerError, "启动容器失败")
	}
	return p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
		Updates(map[string]any{"status": model.EnvRunning, "last_error": ""}).Error
}

// Stop 停止运行中容器。
func (p *DockerManagedProvider) Stop(ctx context.Context, groupID int64) error {
	unlock := p.LockGroup(groupID)
	defer unlock()
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	env, host, err := p.loadManagedEnv(ctx, groupID)
	if err != nil {
		return err
	}
	if env.Status != model.EnvRunning {
		return response.Conflict(response.CodeOwnershipConflict, "仅运行中的环境可停止")
	}
	if err := p.runtime.Stop(ctx, host, env.ContainerID); err != nil {
		return response.New(response.CodeInternal, http.StatusInternalServerError, "停止容器失败")
	}
	return p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
		Updates(map[string]any{"status": model.EnvStopped, "last_error": ""}).Error
}

// Reset 保留 /workspace 与端口重建空白容器。
func (p *DockerManagedProvider) Reset(ctx context.Context, groupID int64, confirmGroupName string) error {
	unlock := p.LockGroup(groupID)
	defer unlock()
	group, err := p.loadGroup(ctx, groupID)
	if err != nil {
		return err
	}
	env, host, err := p.loadManagedEnv(ctx, groupID)
	if err != nil {
		return err
	}
	if confirmGroupName != group.Name {
		return response.BadRequest("请输入正确的小组名称以确认重置")
	}
	if env.Status != model.EnvRunning && env.Status != model.EnvStopped && env.Status != model.EnvError && env.Status != model.EnvResetting {
		return response.Conflict(response.CodeOwnershipConflict, "当前状态无法重置")
	}
	oldID := env.ContainerID
	if err := p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
		Updates(map[string]any{"status": model.EnvResetting, "last_error": ""}).Error; err != nil {
		return err
	}
	if err := p.rebuildResetting(ctx, group, env, host, oldID); err != nil {
		return err
	}
	return nil
}

func (p *DockerManagedProvider) rebuildResetting(ctx context.Context, group *model.LabGroup,
	env *model.GroupEnvironment, host *model.LabHost, oldID string) error {
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	infos, err := p.runtime.FindByEnvID(ctx, host, env.ID)
	if err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return response.New(response.CodeInternal, http.StatusInternalServerError, "查询宿主机容器失败")
	}
	oldExists := false
	var newInfo *ContainerInfo
	for i := range infos {
		if infos[i].ID == oldID {
			oldExists = true
		} else {
			newInfo = &infos[i]
		}
	}
	if oldExists {
		if err := p.runtime.Remove(ctx, host, oldID); err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "删除旧容器失败")
		}
	}
	if newInfo == nil {
		id, err := p.runtime.Create(ctx, host, p.containerSpec(host, env, group.GroupNo))
		if err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "重建容器失败")
		}
		newInfo = &ContainerInfo{ID: id}
	}
	if !newInfo.Running {
		if err := p.runtime.Start(ctx, host, newInfo.ID); err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "启动新容器失败")
		}
	}
	enc, plain, err := p.ensurePassword(env)
	if err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return response.New(response.CodeInternal, http.StatusInternalServerError, "初始化凭据失败")
	}
	if code, out, err := p.runtime.Exec(ctx, host, newInfo.ID, []string{"sh", "-c", initPasswordScript},
		[]byte("root:"+plain+"\n")); err != nil || code != 0 {
		p.setStatus(env.ID, model.EnvError, fmt.Sprintf("密码初始化失败: %v %s", err, out))
		return response.New(response.CodeInternal, http.StatusInternalServerError, "初始化容器密码失败")
	}
	unlock, err := p.gateway.LockHost(ctx, host.ID)
	if err != nil {
		return response.Conflict(response.CodeOwnershipConflict, "宿主机网关繁忙，请稍后重试")
	}
	defer unlock()
	if err := p.gateway.PublishLocked(ctx, host, &env.ID); err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return err
	}
	return p.finishReset(ctx, env.ID, newInfo.ID, enc)
}

func (p *DockerManagedProvider) finishReset(ctx context.Context, envID int64, containerID, enc string) error {
	return p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", envID).Updates(map[string]any{
		"container_id": containerID, "ssh_password_enc": enc,
		"status": model.EnvRunning, "last_error": "",
	}).Error
}

// UpdatePorts 在组锁内执行乐观锁端口更新与热发布。
func (p *DockerManagedProvider) UpdatePorts(ctx context.Context, groupID int64, expectedVersion int,
	mappings []model.PortMapping) error {
	unlock := p.LockGroup(groupID)
	defer unlock()
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	env, _, err := p.loadManagedEnv(ctx, groupID)
	if err != nil {
		return err
	}
	if env.Status != model.EnvRunning && env.Status != model.EnvStopped {
		return response.Conflict(response.CodeOwnershipConflict, "仅运行或停止状态可修改端口")
	}
	if err := ValidatePortMappings(env.BasePort, mappings); err != nil {
		return err
	}
	return p.gateway.UpdatePorts(ctx, groupID, expectedVersion, mappings)
}

// ReconcileIncompleteEnvironments 扫描 PROVISIONING/RESETTING 并收敛三方状态。
func (p *DockerManagedProvider) ReconcileIncompleteEnvironments(ctx context.Context) {
	var envs []model.GroupEnvironment
	if err := p.db.WithContext(ctx).Where("status IN ?", []string{model.EnvProvisioning, model.EnvResetting}).
		Order("id ASC").Find(&envs).Error; err != nil {
		slog.Error("扫描未完成环境失败", "error", err)
		return
	}
	for _, item := range envs {
		if err := p.recoverOne(ctx, item.ID); err != nil {
			slog.Error("环境启动恢复失败", "env_id", item.ID, "error", err)
		}
	}
}

func (p *DockerManagedProvider) recoverOne(ctx context.Context, envID int64) error {
	var initial model.GroupEnvironment
	if err := p.db.WithContext(ctx).First(&initial, envID).Error; err != nil {
		return err
	}
	unlock := p.LockGroup(initial.GroupID)
	defer unlock()
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	var env model.GroupEnvironment
	if err := p.db.WithContext(ctx).First(&env, envID).Error; err != nil {
		return err
	}
	if env.Status != model.EnvProvisioning && env.Status != model.EnvResetting {
		return nil
	}
	group, err := p.loadGroup(ctx, env.GroupID)
	if err != nil {
		return err
	}
	var host model.LabHost
	if err := p.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return err
	}
	if !host.Managed {
		p.setStatus(env.ID, model.EnvError, "宿主机已切换为静态模式")
		return nil
	}
	switch env.Status {
	case model.EnvProvisioning:
		_, err = p.recoverProvisioningLocked(ctx, group, env.ID, false)
		return err
	case model.EnvResetting:
		return p.recoverResettingLocked(ctx, group, &env, &host)
	}
	return nil
}

func (p *DockerManagedProvider) recoverResettingLocked(ctx context.Context, group *model.LabGroup,
	env *model.GroupEnvironment, host *model.LabHost) error {
	ctx, cancel := p.opCtx(ctx)
	defer cancel()
	if env.Status != model.EnvResetting {
		return nil
	}
	infos, err := p.runtime.FindByEnvID(ctx, host, env.ID)
	if err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return response.New(response.CodeInternal, http.StatusInternalServerError, "宿主机不可达，环境保留待重试")
	}
	oldID := env.ContainerID
	var oldInfo, newInfo *ContainerInfo
	for i := range infos {
		if infos[i].ID == oldID {
			oldInfo = &infos[i]
		} else {
			newInfo = &infos[i]
		}
	}
	if oldInfo != nil {
		if err := p.runtime.Remove(ctx, host, oldInfo.ID); err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "删除旧容器失败")
		}
	}
	if newInfo == nil {
		id, err := p.runtime.Create(ctx, host, p.containerSpec(host, env, group.GroupNo))
		if err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "重建容器失败")
		}
		newInfo = &ContainerInfo{ID: id, Running: false}
	}
	if !newInfo.Running {
		if err := p.runtime.Start(ctx, host, newInfo.ID); err != nil {
			p.setStatus(env.ID, model.EnvError, err.Error())
			return response.New(response.CodeInternal, http.StatusInternalServerError, "启动容器失败")
		}
	}
	enc, plain, err := p.ensurePassword(env)
	if err != nil {
		p.setStatus(env.ID, model.EnvError, err.Error())
		return response.New(response.CodeInternal, http.StatusInternalServerError, "初始化凭据失败")
	}
	if code, out, err := p.runtime.Exec(ctx, host, newInfo.ID, []string{"sh", "-c", initPasswordScript},
		[]byte("root:"+plain+"\n")); err != nil || code != 0 {
		p.setStatus(env.ID, model.EnvError, fmt.Sprintf("密码初始化失败: %v %s", err, out))
		return response.New(response.CodeInternal, http.StatusInternalServerError, "初始化容器密码失败")
	}
	unlock, err := p.gateway.LockHost(ctx, host.ID)
	if err != nil {
		p.markLastError(env.ID, err)
		return response.Conflict(response.CodeOwnershipConflict, "宿主机网关繁忙，请稍后重试")
	}
	defer unlock()
	if err := p.gateway.PublishLocked(ctx, host, &env.ID); err != nil {
		p.markLastError(env.ID, err)
		return err
	}
	return p.finishReset(ctx, env.ID, newInfo.ID, enc)
}

func (p *DockerManagedProvider) loadManagedEnv(ctx context.Context, groupID int64) (*model.GroupEnvironment, *model.LabHost, error) {
	env, err := p.loadEnv(ctx, groupID)
	if err != nil {
		return nil, nil, err
	}
	if env == nil {
		return nil, nil, response.New(response.CodeEnvNotReady, http.StatusNotFound, "本组尚未开通实验环境")
	}
	var host model.LabHost
	if err := p.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		return nil, nil, err
	}
	if !host.Managed {
		return nil, nil, response.New(response.CodeStaticReadOnly, http.StatusForbidden, "宿主机处于静态模式，无法执行该操作")
	}
	return env, &host, nil
}

func (p *DockerManagedProvider) containerSpec(host *model.LabHost, env *model.GroupEnvironment, groupNo int) ContainerSpec {
	name := env.ContainerName
	if name == "" {
		name = fmt.Sprintf("lab-group-env-%d", env.ID)
	}
	return ContainerSpec{
		Name: name, Image: host.BaseImage, EnvID: env.ID, GroupNo: groupNo,
		IP: env.ContainerIP, CPUCores: host.CPULimitCores, MemoryMB: host.MemoryLimitMB,
		WorkspaceHost: fmt.Sprintf("/data/lab_groups/env_%d", env.ID),
	}
}

func (p *DockerManagedProvider) ensurePassword(env *model.GroupEnvironment) (string, string, error) {
	if env.SSHPasswordEnc != "" {
		plain, err := p.cipher.Decrypt(env.SSHPasswordEnc)
		return env.SSHPasswordEnc, plain, err
	}
	plain, err := randomPassword()
	if err != nil {
		return "", "", err
	}
	enc, err := p.cipher.Encrypt(plain)
	return enc, plain, err
}

func (p *DockerManagedProvider) persistContainer(ctx context.Context, envID int64, containerID, enc string) error {
	return p.db.WithContext(ctx).Model(&model.GroupEnvironment{}).Where("id = ?", envID).Updates(map[string]any{
		"container_id": containerID, "ssh_password_enc": enc,
	}).Error
}

func (p *DockerManagedProvider) markLastError(envID int64, err error) {
	_ = p.db.Model(&model.GroupEnvironment{}).Where("id = ?", envID).Update("last_error", err.Error()).Error
}

func (p *DockerManagedProvider) setStatus(envID int64, status, message string) {
	_ = p.db.Model(&model.GroupEnvironment{}).Where("id = ?", envID).Updates(map[string]any{
		"status": status, "last_error": message,
	}).Error
}

func randomPassword() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
