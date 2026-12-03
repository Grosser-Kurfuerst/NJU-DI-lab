package envprovider

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/response"
	"njudilab/internal/testutil"
)

type fakeContainer struct {
	info        ContainerInfo
	spec        ContainerSpec
	running     bool
	initialized bool
	password    string
}

type fakeRuntime struct {
	mu          sync.Mutex
	containers  map[string]*fakeContainer
	usedIDs     map[string]bool
	nextID      int
	created     int
	failCreate  bool
	failStart   int
	failRemove  int
	createDelay time.Duration
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{containers: make(map[string]*fakeContainer), usedIDs: make(map[string]bool)}
}

func (f *fakeRuntime) Ping(context.Context, *model.LabHost) error { return nil }

func (f *fakeRuntime) Create(ctx context.Context, _ *model.LabHost, spec ContainerSpec) (string, error) {
	if f.createDelay > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(f.createDelay):
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCreate {
		return "", errors.New("docker create failed")
	}
	var id string
	for {
		f.nextID++
		id = fmt.Sprintf("c%d", f.nextID)
		if !f.usedIDs[id] {
			break
		}
	}
	f.usedIDs[id] = true
	f.containers[id] = &fakeContainer{
		info: ContainerInfo{ID: id, Name: spec.Name, Status: "created", Labels: map[string]string{
			"lab_env_id": strconv.FormatInt(spec.EnvID, 10),
		}},
		spec: spec,
	}
	f.created++
	return id, nil
}

func (f *fakeRuntime) Start(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStart > 0 {
		f.failStart--
		return errors.New("start failed")
	}
	c, ok := f.containers[id]
	if !ok {
		return errors.New("not found")
	}
	c.running = true
	c.info.Running = true
	c.info.Status = "running"
	return nil
}

func (f *fakeRuntime) Stop(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return errors.New("not found")
	}
	c.running = false
	c.info.Running = false
	c.info.Status = "exited"
	return nil
}

func (f *fakeRuntime) Remove(_ context.Context, _ *model.LabHost, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRemove > 0 {
		f.failRemove--
		return errors.New("remove failed")
	}
	delete(f.containers, id)
	return nil
}

func (f *fakeRuntime) Inspect(_ context.Context, _ *model.LabHost, id string) (ContainerInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return ContainerInfo{}, false, nil
	}
	return c.info, true, nil
}

func (f *fakeRuntime) FindByEnvID(_ context.Context, _ *model.LabHost, envID int64) ([]ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	want := strconv.FormatInt(envID, 10)
	var infos []ContainerInfo
	for _, c := range f.containers {
		if c.info.Labels["lab_env_id"] == want {
			infos = append(infos, c.info)
		}
	}
	return infos, nil
}

func (f *fakeRuntime) Exec(_ context.Context, _ *model.LabHost, id string, cmd []string, stdin []byte) (int, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return 1, "not found", nil
	}
	if strings.Contains(cmd[len(cmd)-1], ".initialized") {
		if !c.initialized {
			c.password = strings.TrimSpace(string(stdin))
			c.initialized = true
		}
	}
	return 0, "", nil
}

func (f *fakeRuntime) CopyFiles(context.Context, *model.LabHost, string, string, map[string]string) error {
	return nil
}

func (f *fakeRuntime) add(id string, envID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usedIDs[id] = true
	f.containers[id] = &fakeContainer{info: ContainerInfo{
		ID: id, Status: "running", Running: true,
		Labels: map[string]string{"lab_env_id": strconv.FormatInt(envID, 10)},
	}}
}

type fakeTransport struct {
	mu           sync.Mutex
	current      map[int64]int64
	configs      map[int64]map[int64]StreamConfig
	failPrepare  int
	failTest     int
	failActivate int
	probeOffline bool
	onActivate   func(hostID, version int64)
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{current: make(map[int64]int64), configs: make(map[int64]map[int64]StreamConfig)}
}

func (f *fakeTransport) Prepare(_ context.Context, host *model.LabHost, version int64, cfg StreamConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPrepare > 0 {
		f.failPrepare--
		return errors.New("prepare failed")
	}
	if f.configs[host.ID] == nil {
		f.configs[host.ID] = make(map[int64]StreamConfig)
	}
	f.configs[host.ID][version] = cfg
	return nil
}

func (f *fakeTransport) Test(context.Context, *model.LabHost, int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failTest > 0 {
		f.failTest--
		return errors.New("nginx -t failed")
	}
	return nil
}

func (f *fakeTransport) Activate(_ context.Context, host *model.LabHost, version int64) error {
	f.mu.Lock()
	hook := f.onActivate
	f.mu.Unlock()
	if hook != nil {
		hook(host.ID, version)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failActivate > 0 {
		f.failActivate--
		return errors.New("activate failed")
	}
	f.current[host.ID] = version
	return nil
}

func (f *fakeTransport) Probe(_ context.Context, host *model.LabHost) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.probeOffline {
		return "", errors.New("offline")
	}
	return fmt.Sprintf("v%d", f.current[host.ID]), nil
}

func (f *fakeTransport) Cleanup(context.Context, *model.LabHost, int64) error { return nil }

func (f *fakeTransport) currentStream(hostID int64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	version := f.current[hostID]
	return f.configs[hostID][version].Stream
}

func seedHost(t *testing.T, db *gorm.DB, maxGroups int) model.LabHost {
	t.Helper()
	host := model.LabHost{
		Name: "host-a", IP: "192.168.0.211", PublicIP: "10.60.254.43", DockerPort: 2376,
		GatewayContainer: "lab-stream-gateway", GatewayConfDir: "/etc/nginx/gateway",
		BaseImage: "lab-base:ubuntu2204-v1", Managed: true, MaxGroups: maxGroups,
		CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
	}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	return host
}

func seedGroup(t *testing.T, db *gorm.DB, no int) model.LabGroup {
	t.Helper()
	group := model.LabGroup{GroupNo: no, Name: fmt.Sprintf("第%d组", no), ExpectedWatermarks: []string{}}
	if err := db.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	return group
}

func seedRunningEnv(t *testing.T, db *gorm.DB, host model.LabHost, group model.LabGroup, custom []model.PortMapping) model.GroupEnvironment {
	t.Helper()
	if custom == nil {
		custom = []model.PortMapping{}
	}
	env := model.GroupEnvironment{
		GroupID: group.ID, HostID: host.ID, ContainerID: "c0",
		ContainerName: fmt.Sprintf("lab-group-%d-env-1", group.GroupNo),
		ContainerIP:   fmt.Sprintf("192.168.241.%d", group.GroupNo),
		BasePort:      20000 + group.GroupNo*20, PortMappings: custom, PortConfigVersion: 1,
		Status: model.EnvRunning, SSHUser: "root",
	}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	return env
}

func newProvider(t *testing.T, db *gorm.DB) (*DockerManagedProvider, *fakeRuntime, *fakeTransport) {
	t.Helper()
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	runtime := newFakeRuntime()
	transport := newFakeTransport()
	gateway := NewStreamGateway(db, transport, 5*time.Second)
	provider := NewDockerManagedProvider(db, cipher, runtime, gateway, 70, 5*time.Second, nil)
	return provider, runtime, transport
}

func appErrorCode(err error) int {
	var appErr *response.AppError
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return 0
}

func TestProvisionLastSlotConcurrency(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 1)
	g1 := seedGroup(t, db, 1)
	g2 := seedGroup(t, db, 2)
	provider, _, _ := newProvider(t, db)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, group := range []model.LabGroup{g1, g2} {
		wg.Add(1)
		go func(idx int, groupID int64) {
			defer wg.Done()
			_, errs[idx] = provider.Provision(context.Background(), groupID)
		}(i, group.ID)
	}
	wg.Wait()
	success, hostFull := 0, 0
	for _, err := range errs {
		if err == nil {
			success++
			continue
		}
		if appErrorCode(err) == response.CodeHostFull {
			hostFull++
		}
	}
	if success != 1 || hostFull != 1 {
		t.Fatalf("最后 1 席并发争抢应 1 成功 1 40907，实际 success=%d hostFull=%d errs=%v", success, hostFull, errs)
	}
	var count int64
	if err := db.Model(&model.GroupEnvironment{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("应只留下 1 条环境记录，实际 %d", count)
	}
	var host model.LabHost
	if err := db.First(&host, 1).Error; err != nil {
		t.Fatal(err)
	}
	if host.DesiredConfigVersion != host.AppliedConfigVersion || len(host.LastAppliedSnapshot.Groups) != 1 {
		t.Fatalf("网关未收敛: desired=%d applied=%d snapshot=%+v",
			host.DesiredConfigVersion, host.AppliedConfigVersion, host.LastAppliedSnapshot)
	}
}

func TestProvisionRetryReusesContainerAfterGatewayFailure(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, transport := newProvider(t, db)
	transport.failActivate = 1

	if _, err := provider.Provision(context.Background(), group.ID); appErrorCode(err) != response.CodeGatewayRolledBack {
		t.Fatalf("首次发布失败应返回 50002，得到 %v", err)
	}
	env, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil || env == nil {
		t.Fatal(err)
	}
	if env.Status != model.EnvProvisioning || env.ContainerID == "" || env.LastError == "" {
		t.Fatalf("失败后应保留 PROVISIONING 与容器指纹: %+v", env)
	}
	if runtime.created != 1 {
		t.Fatalf("首次开通应只创建 1 个容器，实际 %d", runtime.created)
	}

	recovered, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatalf("重试开通失败: %v", err)
	}
	if recovered.Status != model.EnvRunning || recovered.ContainerID != env.ContainerID {
		t.Fatalf("重试应复用同一容器并置 RUNNING: %+v", recovered)
	}
	if runtime.created != 1 {
		t.Fatalf("重试不应创建第二个容器，实际创建 %d 个", runtime.created)
	}
	if stream := transport.currentStream(1); !strings.Contains(stream, env.ContainerIP) {
		t.Fatalf("重试发布必须纳入本组映射 %s:\n%s", env.ContainerIP, stream)
	}
	var locked model.LabGroup
	if err := db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !locked.Locked {
		t.Fatal("开通成功后应锁定小组")
	}
}

func TestResetRecoveryDistinguishesOldAndNewContainer(t *testing.T) {
	cases := []struct {
		name        string
		oldExists   bool
		newExists   bool
		wantNewID   string
		wantCreated int
	}{
		{"crash-before-delete", true, false, "", 1},
		{"crash-after-create-before-init", false, true, "c2", 0},
		{"crash-after-delete-before-create", false, false, "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.NewDB(t)
			host := seedHost(t, db, 2)
			group := seedGroup(t, db, 1)
			cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
			if err != nil {
				t.Fatal(err)
			}
			enc, err := cipher.Encrypt("initial-pass")
			if err != nil {
				t.Fatal(err)
			}
			env := model.GroupEnvironment{
				GroupID: group.ID, HostID: host.ID, ContainerID: "c1",
				ContainerName: "lab-group-1-env-1", ContainerIP: "192.168.241.1",
				BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
				SSHUser: "root", SSHPasswordEnc: enc, Status: model.EnvResetting,
			}
			if err := db.Create(&env).Error; err != nil {
				t.Fatal(err)
			}
			runtime := newFakeRuntime()
			runtime.usedIDs["c1"] = true
			transport := newFakeTransport()
			provider := NewDockerManagedProvider(db, cipher, runtime, NewStreamGateway(db, transport, 5*time.Second), 70, 5*time.Second, nil)
			if tc.oldExists {
				runtime.add("c1", env.ID)
			}
			if tc.newExists {
				runtime.add("c2", env.ID)
				tc.wantNewID = "c2"
			}
			provider.ReconcileIncompleteEnvironments(context.Background())
			var got model.GroupEnvironment
			if err := db.First(&got, env.ID).Error; err != nil {
				t.Fatal(err)
			}
			if got.Status != model.EnvRunning {
				t.Fatalf("恢复后应 RUNNING，实际 %+v", got)
			}
			if got.ContainerID == "c1" {
				t.Fatalf("恢复后不得保留旧容器 id")
			}
			if tc.wantNewID != "" && got.ContainerID != tc.wantNewID {
				t.Fatalf("应复用已建好的新容器 %s，实际 %s", tc.wantNewID, got.ContainerID)
			}
			if runtime.created != tc.wantCreated {
				t.Fatalf("新建容器数应为 %d，实际 %d", tc.wantCreated, runtime.created)
			}
			if _, ok := runtime.containers["c1"]; ok {
				t.Fatal("旧容器应被删除")
			}
			container := runtime.containers[got.ContainerID]
			if container == nil || !container.initialized {
				t.Fatal("新容器应完成密码初始化")
			}
			wantWorkspace := fmt.Sprintf("/data/lab_groups/env_%d", env.ID)
			if tc.wantCreated > 0 && container.spec.WorkspaceHost != wantWorkspace {
				t.Fatalf("必须保留原 workspace 挂载 %s，实际 %s", wantWorkspace, container.spec.WorkspaceHost)
			}
		})
	}
}

func TestInterleavedPublishKeepsBothMappings(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	g1 := seedGroup(t, db, 1)
	g2 := seedGroup(t, db, 2)
	provider, _, transport := newProvider(t, db)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	transport.onActivate = func(int64, int64) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}

	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, errs[0] = provider.Provision(context.Background(), g1.ID)
	}()
	<-entered
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, errs[1] = provider.Provision(context.Background(), g2.ID)
	}()
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("两组开通应成功: %v / %v", errs[0], errs[1])
	}
	var finalHost model.LabHost
	if err := db.First(&finalHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(finalHost.LastAppliedSnapshot.Groups) != 2 {
		t.Fatalf("最终快照应包含两组映射，实际 %+v", finalHost.LastAppliedSnapshot)
	}
	stream := transport.currentStream(host.ID)
	for _, ip := range []string{"192.168.241.1", "192.168.241.2"} {
		if !strings.Contains(stream, ip) {
			t.Fatalf("最终 stream.conf 缺少 %s:\n%s", ip, stream)
		}
	}
}

func TestGatewayRollbackKeepsVersionMonotonic(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	oldPorts := []model.PortMapping{{HostPort: 20022, ContainerPort: 22}}
	env := seedRunningEnv(t, db, host, group, oldPorts)
	snapshot := model.HostSnapshot{Version: 1, Groups: []model.GroupSnapshot{{
		EnvID: env.ID, GroupNo: group.GroupNo, ContainerIP: env.ContainerIP, BasePort: env.BasePort, CustomPorts: oldPorts,
	}}}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).Updates(map[string]any{
		"desired_config_version": 1, "applied_config_version": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Update("last_applied_snapshot", snapshot).Error; err != nil {
		t.Fatal(err)
	}
	provider, _, transport := newProvider(t, db)
	newPorts := []model.PortMapping{{HostPort: 20023, ContainerPort: 80}}

	transport.failTest = 1
	err := provider.UpdatePorts(context.Background(), group.ID, 1, newPorts)
	if appErrorCode(err) != response.CodeGatewayRolledBack {
		t.Fatalf("nginx -t 失败应回滚并返回 50002，得到 %v", err)
	}
	var after model.GroupEnvironment
	if err := db.First(&after, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(after.PortMappings) != 1 || after.PortMappings[0].HostPort != 20022 {
		t.Fatalf("回滚应恢复旧端口映射，实际 %+v", after.PortMappings)
	}
	var afterHost model.LabHost
	if err := db.First(&afterHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterHost.DesiredConfigVersion != afterHost.AppliedConfigVersion || afterHost.AppliedConfigVersion <= 1 {
		t.Fatalf("回滚确认后版本应单调递增并 applied=desired: %+v", afterHost)
	}
	firstVersion := afterHost.AppliedConfigVersion

	if err := provider.UpdatePorts(context.Background(), group.ID, 2, newPorts); err != nil {
		t.Fatalf("回滚后再次修改端口应成功: %v", err)
	}
	if err := db.First(&afterHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterHost.AppliedConfigVersion <= firstVersion || afterHost.DesiredConfigVersion != afterHost.AppliedConfigVersion {
		t.Fatalf("版本未单调递增: prev=%d now=%+v", firstVersion, afterHost)
	}
	var updated model.GroupEnvironment
	if err := db.First(&updated, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if len(updated.PortMappings) != 1 || updated.PortMappings[0].HostPort != 20023 {
		t.Fatalf("新映射未生效: %+v", updated.PortMappings)
	}
}

func TestGatewayRollbackUnconfirmedReturns50003(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	oldPorts := []model.PortMapping{{HostPort: 20022, ContainerPort: 22}}
	env := seedRunningEnv(t, db, host, group, oldPorts)
	snapshot := model.HostSnapshot{Version: 1, Groups: []model.GroupSnapshot{{
		EnvID: env.ID, GroupNo: group.GroupNo, ContainerIP: env.ContainerIP, BasePort: env.BasePort, CustomPorts: oldPorts,
	}}}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).Updates(map[string]any{
		"desired_config_version": 1, "applied_config_version": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Update("last_applied_snapshot", snapshot).Error; err != nil {
		t.Fatal(err)
	}
	provider, _, transport := newProvider(t, db)
	transport.failActivate = 2
	err := provider.UpdatePorts(context.Background(), group.ID, 1,
		[]model.PortMapping{{HostPort: 20023, ContainerPort: 80}})
	if appErrorCode(err) != response.CodeGatewayUnconfirmed {
		t.Fatalf("回滚未确认应返回 50003，得到 %v", err)
	}
	var afterHost model.LabHost
	if err := db.First(&afterHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if afterHost.AppliedConfigVersion >= afterHost.DesiredConfigVersion {
		t.Fatalf("回滚未确认时应保留 applied<desired 可对账状态: %+v", afterHost)
	}
	var after model.GroupEnvironment
	if err := db.First(&after, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.PortMappings[0].HostPort != 20022 {
		t.Fatalf("回滚目标态应先落库恢复旧映射，实际 %+v", after.PortMappings)
	}
}

func TestValidatePortMappings(t *testing.T) {
	base := 20020
	if err := ValidatePortMappings(base, []model.PortMapping{{HostPort: base + 3, ContainerPort: 80}}); err != nil {
		t.Fatalf("合法映射被拒: %v", err)
	}
	bad := []struct {
		name     string
		mappings []model.PortMapping
	}{
		{"locked-port", []model.PortMapping{{HostPort: base + 1, ContainerPort: 80}}},
		{"out-of-range", []model.PortMapping{{HostPort: base + 20, ContainerPort: 80}}},
		{"duplicate", []model.PortMapping{{HostPort: base + 3, ContainerPort: 22}, {HostPort: base + 3, ContainerPort: 80}}},
		{"bad-container-port", []model.PortMapping{{HostPort: base + 3, ContainerPort: 0}}},
	}
	for _, tc := range bad {
		if err := ValidatePortMappings(base, tc.mappings); err == nil {
			t.Fatalf("%s 应被拒绝", tc.name)
		}
	}
	many := make([]model.PortMapping, 18)
	for i := range many {
		many[i] = model.PortMapping{HostPort: base + 3 + i, ContainerPort: 1000 + i}
	}
	if err := ValidatePortMappings(base, many); err == nil {
		t.Fatal("超过 17 条应被拒绝")
	}
}

func TestReconcileHostSkipsHealthyAndRepairsVersion(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	env := seedRunningEnv(t, db, host, group, nil)
	snapshot := model.HostSnapshot{Version: 1, Groups: []model.GroupSnapshot{{
		EnvID: env.ID, GroupNo: group.GroupNo, ContainerIP: env.ContainerIP, BasePort: env.BasePort,
	}}}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).Updates(map[string]any{
		"desired_config_version": 1, "applied_config_version": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Update("last_applied_snapshot", snapshot).Error; err != nil {
		t.Fatal(err)
	}
	transport := newFakeTransport()
	transport.current[host.ID] = 1
	gateway := NewStreamGateway(db, transport, 5*time.Second)

	reload := func() model.LabHost {
		var h model.LabHost
		if err := db.First(&h, host.ID).Error; err != nil {
			t.Fatal(err)
		}
		return h
	}
	if err := gateway.ReconcileHost(context.Background(), ptrHost(reload())); err != nil {
		t.Fatal(err)
	}
	if got := reload(); got.DesiredConfigVersion != 1 || got.AppliedConfigVersion != 1 {
		t.Fatalf("健康宿主机不应重放: %+v", got)
	}

	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Updates(map[string]any{"desired_config_version": 3, "applied_config_version": 2}).Error; err != nil {
		t.Fatal(err)
	}
	transport.current[host.ID] = 3
	if err := gateway.ReconcileHost(context.Background(), ptrHost(reload())); err != nil {
		t.Fatal(err)
	}
	if got := reload(); got.AppliedConfigVersion != 3 {
		t.Fatalf("远端已等于 desired 时应补平 applied: %+v", got)
	}

	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Updates(map[string]any{"desired_config_version": 5, "applied_config_version": 3}).Error; err != nil {
		t.Fatal(err)
	}
	transport.current[host.ID] = 3
	if err := gateway.ReconcileHost(context.Background(), ptrHost(reload())); err != nil {
		t.Fatal(err)
	}
	if got := reload(); got.AppliedConfigVersion <= 3 || got.DesiredConfigVersion != got.AppliedConfigVersion {
		t.Fatalf("远端落后时应推进新版本重放: %+v", got)
	}

	before := reload()
	transport.probeOffline = true
	if err := gateway.ReconcileHost(context.Background(), ptrHost(before)); err == nil {
		t.Fatal("手动对账在宿主机不可达时应返回错误")
	}
	if err := gateway.ReconcileHostOnStartup(context.Background(), ptrHost(before)); err != nil {
		t.Fatalf("启动对账在不可达时不应阻塞: %v", err)
	}
	if got := reload(); got.DesiredConfigVersion != before.DesiredConfigVersion {
		t.Fatalf("不可达时不应改版本: before=%+v after=%+v", before, got)
	}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).Update("managed", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := gateway.ReconcileHost(context.Background(), ptrHost(reload())); err == nil {
		t.Fatal("静态宿主机手动对账应返回错误")
	}
	if err := gateway.ReconcileHostOnStartup(context.Background(), ptrHost(reload())); err != nil {
		t.Fatalf("静态宿主机启动对账应跳过: %v", err)
	}
}

func ptrHost(host model.LabHost) *model.LabHost { return &host }

func TestConcurrentPortUpdatesSerializePerHost(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	g1 := seedGroup(t, db, 1)
	g2 := seedGroup(t, db, 2)
	old1 := []model.PortMapping{{HostPort: 20023, ContainerPort: 22}}
	old2 := []model.PortMapping{{HostPort: 20043, ContainerPort: 22}}
	env1 := seedRunningEnv(t, db, host, g1, old1)
	env2 := seedRunningEnv(t, db, host, g2, old2)
	snapshot := model.HostSnapshot{Version: 1, Groups: []model.GroupSnapshot{
		{EnvID: env1.ID, GroupNo: g1.GroupNo, ContainerIP: env1.ContainerIP, BasePort: env1.BasePort, CustomPorts: old1},
		{EnvID: env2.ID, GroupNo: g2.GroupNo, ContainerIP: env2.ContainerIP, BasePort: env2.BasePort, CustomPorts: old2},
	}}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).Updates(map[string]any{
		"desired_config_version": 1, "applied_config_version": 1,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.LabHost{}).Where("id = ?", host.ID).
		Update("last_applied_snapshot", snapshot).Error; err != nil {
		t.Fatal(err)
	}
	provider, _, transport := newProvider(t, db)
	new1 := []model.PortMapping{{HostPort: 20024, ContainerPort: 8080}}
	new2 := []model.PortMapping{{HostPort: 20044, ContainerPort: 9001}}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, pair := range []struct {
		groupID int64
		ports   []model.PortMapping
	}{{g1.ID, new1}, {g2.ID, new2}} {
		wg.Add(1)
		go func(idx int, groupID int64, ports []model.PortMapping) {
			defer wg.Done()
			errs[idx] = provider.UpdatePorts(context.Background(), groupID, 1, ports)
		}(i, pair.groupID, pair.ports)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("同机两组并发改端口应都成功: %v / %v", errs[0], errs[1])
	}
	var finalHost model.LabHost
	if err := db.First(&finalHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalHost.DesiredConfigVersion != finalHost.AppliedConfigVersion {
		t.Fatalf("最终版本应一致: %+v", finalHost)
	}
	if len(finalHost.LastAppliedSnapshot.Groups) != 2 {
		t.Fatalf("最终快照应包含两组: %+v", finalHost.LastAppliedSnapshot)
	}
	stream := transport.currentStream(host.ID)
	for _, port := range []string{"20024", "20044"} {
		if !strings.Contains(stream, "listen "+port+";") {
			t.Fatalf("最终 stream.conf 缺少端口 %s:\n%s", port, stream)
		}
	}
}

func TestProvisionStaticOnlyAtFullCapacityRejected(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 1)
	staticGroup := seedGroup(t, db, 1)
	busyGroup := seedGroup(t, db, 2)
	override := &model.StaticOverride{SSHHost: "10.60.254.43", SSHPort: 20020, SSHUser: "root"}
	staticEnv := model.GroupEnvironment{
		GroupID: staticGroup.ID, HostID: host.ID, ContainerIP: "192.168.241.1",
		BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
		Status: model.EnvStaticOnly, StaticOverride: override,
	}
	if err := db.Create(&staticEnv).Error; err != nil {
		t.Fatal(err)
	}
	seedRunningEnv(t, db, host, busyGroup, nil)
	provider, runtime, _ := newProvider(t, db)
	_, err := provider.Provision(context.Background(), staticGroup.ID)
	if appErrorCode(err) != response.CodeHostFull {
		t.Fatalf("满员宿主机上的静态组开通应 40907，得到 %v", err)
	}
	if runtime.created != 0 {
		t.Fatalf("不得创建容器，实际 %d", runtime.created)
	}
}

func TestPublishExcludesOtherProvisioningGroup(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 3)
	halfGroup := seedGroup(t, db, 1)
	readyGroup := seedGroup(t, db, 2)
	half := model.GroupEnvironment{
		GroupID: halfGroup.ID, HostID: host.ID, ContainerID: "c-half",
		ContainerIP: "192.168.241.1", BasePort: 20020, PortMappings: []model.PortMapping{},
		PortConfigVersion: 1, Status: model.EnvProvisioning,
	}
	if err := db.Create(&half).Error; err != nil {
		t.Fatal(err)
	}
	provider, _, transport := newProvider(t, db)
	if _, err := provider.Provision(context.Background(), readyGroup.ID); err != nil {
		t.Fatal(err)
	}
	stream := transport.currentStream(host.ID)
	if !strings.Contains(stream, "192.168.241.2") {
		t.Fatalf("新开通组映射缺失:\n%s", stream)
	}
	if strings.Contains(stream, "192.168.241.1") {
		t.Fatalf("不得纳入其他半成品 PROVISIONING 组:\n%s", stream)
	}
}

func TestConcurrentDuplicateProvisionReturnsCurrentState(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, transport := newProvider(t, db)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	transport.onActivate = func(int64, int64) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	first := make(chan *model.GroupEnvironment, 1)
	firstErr := make(chan error, 1)
	go func() {
		env, err := provider.Provision(context.Background(), group.ID)
		first <- env
		firstErr <- err
	}()
	<-entered
	second, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatalf("重复开通应直接返回当前状态: %v", err)
	}
	if second.Status != model.EnvProvisioning {
		t.Fatalf("重复开通应返回 PROVISIONING，实际 %s", second.Status)
	}
	close(release)
	env := <-first
	if err := <-firstErr; err != nil {
		t.Fatalf("首次开通失败: %v", err)
	}
	if env.Status != model.EnvRunning {
		t.Fatalf("首次开通最终应 RUNNING: %+v", env)
	}
	var count int64
	if err := db.Model(&model.GroupEnvironment{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 || runtime.created != 1 {
		t.Fatalf("应只留 1 环境/容器，实际 env=%d container=%d", count, runtime.created)
	}
}

func TestResetRetryAfterStartFailure(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, _ := newProvider(t, db)
	seeded, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldID := seeded.ContainerID
	runtime.failStart = 1
	if err := provider.Reset(context.Background(), group.ID, group.Name); err == nil {
		t.Fatal("首次重置启动应失败")
	}
	afterFail, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.Status != model.EnvResetting || afterFail.ContainerID != oldID || afterFail.LastError == "" {
		t.Fatalf("失败后应保留 RESETTING、last_error 与旧 id 以便重试: %+v", afterFail)
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); err != nil {
		t.Fatalf("再次重置应复用已建新容器并成功: %v", err)
	}
	final, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.EnvRunning || final.ContainerID == oldID {
		t.Fatalf("重试后应 RUNNING 且使用新容器: %+v", final)
	}
	if runtime.created != 2 {
		t.Fatalf("应只创建 2 个容器（初次开通+重置一次），实际 %d", runtime.created)
	}
}

func TestProvisionHonorsOperationTimeout(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	runtime := newFakeRuntime()
	runtime.createDelay = 300 * time.Millisecond
	provider := NewDockerManagedProvider(db, cipher, runtime, NewStreamGateway(db, newFakeTransport(), time.Second),
		70, 50*time.Millisecond, nil)
	start := time.Now()
	if _, err := provider.Provision(context.Background(), group.ID); err == nil {
		t.Fatal("超时应失败")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("DOCKER_TLS_TIMEOUT_SEC 未生效，耗时 %v", elapsed)
	}
	env, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil || env == nil || env.Status != model.EnvProvisioning {
		t.Fatalf("超时后应保留 PROVISIONING 可重试: %+v", env)
	}
	runtime.createDelay = 0
	if _, err := provider.Provision(context.Background(), group.ID); err != nil {
		t.Fatalf("超时后重试应成功: %v", err)
	}
}

func TestResetPublishesGatewayForPreviouslyFailedEnv(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, _, transport := newProvider(t, db)
	env, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	transport.current = map[int64]int64{}
	transport.configs = map[int64]map[int64]StreamConfig{}
	transport.mu.Unlock()
	if err := db.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).
		Update("status", model.EnvResetting).Error; err != nil {
		t.Fatal(err)
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); err != nil {
		t.Fatalf("RESETTING 状态重置失败: %v", err)
	}
	if stream := transport.currentStream(host.ID); !strings.Contains(stream, env.ContainerIP) {
		t.Fatalf("重置后必须发布本组网关路由 %s:\n%s", env.ContainerIP, stream)
	}
	var final model.GroupEnvironment
	if err := db.First(&final, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if final.Status != model.EnvRunning {
		t.Fatalf("重置后应 RUNNING: %+v", final)
	}
}

func TestResetWithoutExistingContainerPublishesAndRuns(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, transport := newProvider(t, db)
	env, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtime.Remove(context.Background(), &host, env.ContainerID)
	if err := db.Model(&model.GroupEnvironment{}).Where("id = ?", env.ID).Updates(map[string]any{
		"status": model.EnvResetting, "container_id": "",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); err != nil {
		t.Fatalf("无容器重置失败: %v", err)
	}
	if stream := transport.currentStream(host.ID); !strings.Contains(stream, env.ContainerIP) {
		t.Fatalf("重置后必须发布本组网关路由:\n%s", stream)
	}
}

func TestStartupReconcileCompletesProvisioning(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	runtime := newFakeRuntime()
	transport := newFakeTransport()
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	env := model.GroupEnvironment{
		GroupID: group.ID, HostID: host.ID, ContainerID: "c1",
		ContainerName: "lab-group-1-env-1", ContainerIP: "192.168.241.1",
		BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
		SSHUser: "root", Status: model.EnvProvisioning,
	}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	runtime.add("c1", env.ID)
	provider := NewDockerManagedProvider(db, cipher, runtime, NewStreamGateway(db, transport, 5*time.Second),
		70, 5*time.Second, nil)
	provider.ReconcileIncompleteEnvironments(context.Background())
	var got model.GroupEnvironment
	if err := db.First(&got, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.EnvRunning {
		t.Fatalf("PROVISIONING 对账后应 RUNNING: %+v", got)
	}
	if stream := transport.currentStream(host.ID); !strings.Contains(stream, env.ContainerIP) {
		t.Fatalf("对账后必须发布本组路由:\n%s", stream)
	}
	var locked model.LabGroup
	if err := db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !locked.Locked {
		t.Fatal("对账完成开通后应锁定小组")
	}
}

func TestResetRecoveryKeepsInitializedNewContainer(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := cipher.Encrypt("initial-pass")
	if err != nil {
		t.Fatal(err)
	}
	env := model.GroupEnvironment{
		GroupID: group.ID, HostID: host.ID, ContainerID: "c1",
		ContainerName: "lab-group-1-env-1", ContainerIP: "192.168.241.1",
		BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
		SSHUser: "root", SSHPasswordEnc: enc, Status: model.EnvResetting,
	}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	runtime := newFakeRuntime()
	runtime.usedIDs["c1"] = true
	// c2 已启动并完成 chpasswd，模拟“置 RUNNING 前重启”。
	runtime.containers["c2"] = &fakeContainer{
		info: ContainerInfo{ID: "c2", Running: true, Status: "running",
			Labels: map[string]string{"lab_env_id": fmt.Sprintf("%d", env.ID)}},
		initialized: true, password: "root:initial-pass",
	}
	runtime.usedIDs["c2"] = true
	provider := NewDockerManagedProvider(db, cipher, runtime, NewStreamGateway(db, newFakeTransport(), 5*time.Second),
		70, 5*time.Second, nil)
	provider.ReconcileIncompleteEnvironments(context.Background())
	var got model.GroupEnvironment
	if err := db.First(&got, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.EnvRunning || got.ContainerID != "c2" {
		t.Fatalf("应保留已初始化的新容器并置 RUNNING: %+v", got)
	}
	if runtime.created != 0 {
		t.Fatalf("不得额外创建容器，实际 %d", runtime.created)
	}
}

func TestStartupReconcileReleasesEmptyProvisioningReservation(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	env := model.GroupEnvironment{
		GroupID: group.ID, HostID: host.ID, ContainerIP: "192.168.241.1",
		BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
		Status: model.EnvProvisioning,
	}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	provider, runtime, _ := newProvider(t, db)
	provider.ReconcileIncompleteEnvironments(context.Background())
	var count int64
	if err := db.Model(&model.GroupEnvironment{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("空预占应被释放，实际仍剩 %d 条", count)
	}
	if runtime.created != 0 {
		t.Fatalf("启动收敛不得创建容器，实际 %d", runtime.created)
	}
	var locked model.LabGroup
	if err := db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if locked.Locked {
		t.Fatal("释放空预占不得锁定小组")
	}
	var hostCount int64
	if err := db.Model(&model.GroupEnvironment{}).Where("host_id = ?", host.ID).Count(&hostCount).Error; err != nil {
		t.Fatal(err)
	}
	if hostCount != 0 {
		t.Fatal("宿主机容量未释放")
	}
}

func TestStartupReconcileReleasesReservationWithStaticOverride(t *testing.T) {
	db := testutil.NewDB(t)
	host := seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	override := &model.StaticOverride{SSHHost: "10.0.0.1", SSHPort: 2022, SSHUser: "student"}
	env := model.GroupEnvironment{
		GroupID: group.ID, HostID: host.ID, ContainerIP: "192.168.241.1",
		BasePort: 20020, PortMappings: []model.PortMapping{}, PortConfigVersion: 1,
		Status: model.EnvProvisioning, StaticOverride: override,
	}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	provider, runtime, _ := newProvider(t, db)
	provider.ReconcileIncompleteEnvironments(context.Background())
	var got model.GroupEnvironment
	if err := db.First(&got, env.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.Status != model.EnvStaticOnly || got.StaticOverride == nil {
		t.Fatalf("有静态覆盖时应退回 STATIC_ONLY: %+v", got)
	}
	if runtime.created != 0 {
		t.Fatalf("不得创建容器，实际 %d", runtime.created)
	}
	var locked model.LabGroup
	if err := db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if locked.Locked {
		t.Fatal("退回静态不得锁定小组")
	}
}

func TestRenderConfigBindsVersionToLoopback(t *testing.T) {
	host := &model.LabHost{GatewayConfDir: "/etc/nginx/gateway"}
	cfg := renderConfig(host, model.HostSnapshot{Version: 7})
	if !strings.Contains(cfg.Version, "listen 127.0.0.1:18080;") {
		t.Fatalf("version.conf 必须只绑定回环: %s", cfg.Version)
	}
	if strings.Contains(cfg.Version, "listen 18080;") {
		t.Fatalf("version.conf 不得绑定所有地址: %s", cfg.Version)
	}
}

func TestResetFailureKeepsOldContainerFingerprint(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, transport := newProvider(t, db)
	env, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldID := env.ContainerID
	if oldID == "" {
		t.Fatal("开通后应持久化 container_id")
	}
	transport.failTest = 1
	if err := provider.Reset(context.Background(), group.ID, group.Name); err == nil {
		t.Fatal("首次重置发布应失败")
	}
	afterFail, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterFail.ContainerID != oldID || afterFail.Status != model.EnvResetting || afterFail.LastError == "" {
		t.Fatalf("发布失败前不得把新容器 ID 写回，应保留旧指纹与 RESETTING: old=%s now=%+v", oldID, afterFail)
	}
	if runtime.created != 2 {
		t.Fatalf("应创建新容器且仅一次，实际 %d", runtime.created)
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); err != nil {
		t.Fatalf("重试重置应复用已建新容器: %v", err)
	}
	final, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.EnvRunning || final.ContainerID == oldID {
		t.Fatalf("重试后应 RUNNING 且使用新容器: %+v", final)
	}
	if runtime.created != 2 {
		t.Fatalf("重试不得再创建容器，实际 %d", runtime.created)
	}
}

func TestResetDeleteFailureBlocksProvisionAndRetrySucceeds(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, runtime, transport := newProvider(t, db)
	env, err := provider.Provision(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldID := env.ContainerID
	runtime.failRemove = 1
	if err := provider.Reset(context.Background(), group.ID, group.Name); err == nil {
		t.Fatal("删除旧容器失败时 Reset 应失败")
	}
	failed, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != model.EnvResetting || failed.ContainerID != oldID || failed.LastError == "" {
		t.Fatalf("失败后应保留 RESETTING/last_error/旧容器: %+v", failed)
	}
	if _, err := provider.Provision(context.Background(), group.ID); appErrorCode(err) != response.CodeOwnershipConflict {
		t.Fatalf("重置失败态不得通过 Provision 恢复: %v", err)
	}
	still, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if still.Status == model.EnvRunning || still.ContainerID != oldID {
		t.Fatalf("Provision 不得把旧容器标回 RUNNING: %+v", still)
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); err != nil {
		t.Fatalf("重试重置应成功: %v", err)
	}
	final, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.EnvRunning || final.ContainerID == oldID {
		t.Fatalf("重试后应使用新容器并 RUNNING: %+v", final)
	}
	if runtime.created != 2 {
		t.Fatalf("应只创建 2 个容器，实际 %d", runtime.created)
	}
	container := runtime.containers[final.ContainerID]
	if container == nil || container.spec.WorkspaceHost != fmt.Sprintf("/data/lab_groups/env_%d", env.ID) {
		t.Fatalf("重置后 /workspace 挂载应保持不变: %+v", container)
	}
	if stream := transport.currentStream(1); !strings.Contains(stream, env.ContainerIP) {
		t.Fatalf("重置后网关路由应生效: %s", stream)
	}
}

func TestProvisioningFailureRejectsReset(t *testing.T) {
	db := testutil.NewDB(t)
	seedHost(t, db, 2)
	group := seedGroup(t, db, 1)
	provider, _, transport := newProvider(t, db)
	transport.failTest = 1
	if _, err := provider.Provision(context.Background(), group.ID); err == nil {
		t.Fatal("首次开通应失败")
	}
	failed, err := provider.loadEnv(context.Background(), group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != model.EnvProvisioning || failed.LastError == "" {
		t.Fatalf("开通失败应保留 PROVISIONING + last_error: %+v", failed)
	}
	var locked model.LabGroup
	if err := db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if locked.Locked {
		t.Fatal("开通失败不得锁定小组")
	}
	if err := provider.Reset(context.Background(), group.ID, group.Name); appErrorCode(err) != response.CodeOwnershipConflict {
		t.Fatalf("开通失败态不得通过 Reset: %v", err)
	}
	if _, err := provider.Provision(context.Background(), group.ID); err != nil {
		t.Fatalf("重试开通应成功: %v", err)
	}
	var final model.LabGroup
	if err := db.First(&final, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !final.Locked {
		t.Fatal("重试开通成功后应锁定小组")
	}
}
