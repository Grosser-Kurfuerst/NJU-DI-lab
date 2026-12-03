package api_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"njudilab/internal/model"
)

func seedStudentGroup(t *testing.T, e *testEnv, groupNo int) (string, model.LabGroup) {
	t.Helper()
	student := seedUser(t, e.db, "20260001", "学生一", model.RoleStudent, "pass1234")
	group := model.LabGroup{GroupNo: groupNo, Name: "实验一组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: student.ID}).Error; err != nil {
		t.Fatal(err)
	}
	// 组长仅用于展示。
	if err := e.db.Model(&model.LabGroup{}).Where("id = ?", group.ID).Update("leader_id", student.ID).Error; err != nil {
		t.Fatal(err)
	}
	group.LeaderID = &student.ID
	return e.login(t, student.StudentID, "pass1234"), group
}

func seedEnvHost(t *testing.T, e *testEnv, maxGroups int) model.LabHost {
	t.Helper()
	host := model.LabHost{
		Name: "test-host", IP: "192.168.0.211", PublicIP: "10.60.254.43", DockerPort: 2376,
		GatewayContainer: "lab-stream-gateway", GatewayConfDir: "/etc/nginx/gateway",
		BaseImage: "lab-base:ubuntu2204-v1", Managed: true, MaxGroups: maxGroups,
		CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
	}
	if err := e.db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	return host
}

func TestEnvLifecycleAPI(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)

	_, resp := e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var view struct {
		State   string `json:"state"`
		GroupID int64  `json:"group_id"`
	}
	decodeData(t, resp, &view)
	if view.State != "UNPROVISIONED" || view.GroupID != group.ID {
		t.Fatalf("未开通视图不正确: %+v", view)
	}

	rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	type envView struct {
		State              string `json:"state"`
		Mode               string `json:"mode"`
		Status             string `json:"status"`
		SSHCommand         string `json:"ssh_command"`
		SSHPassword        string `json:"ssh_password"`
		PortConfigVersion  int    `json:"port_config_version"`
		GatewaySyncWarning bool   `json:"gateway_sync_warning"`
		LockedPorts        []struct {
			HostPort      int    `json:"host_port"`
			ContainerPort int    `json:"container_port"`
			Remark        string `json:"remark"`
		} `json:"locked_ports"`
		CustomPorts []struct {
			HostPort      int `json:"host_port"`
			ContainerPort int `json:"container_port"`
		} `json:"custom_ports"`
	}
	var managed envView
	decodeData(t, resp, &managed)
	if managed.State != "MANAGED" || managed.Mode != "MANAGED" || managed.Status != model.EnvRunning {
		t.Fatalf("开通后视图不正确: %+v", managed)
	}
	if managed.SSHPassword == "" || !strings.Contains(managed.SSHCommand, "10.60.254.43") {
		t.Fatalf("SSH 信息不正确: %+v", managed)
	}
	if len(managed.LockedPorts) != 3 || managed.LockedPorts[0].HostPort != 20020 ||
		managed.LockedPorts[0].ContainerPort != 22 || managed.PortConfigVersion != 1 {
		t.Fatalf("锁定端口/版本不正确: %+v", managed)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusConflict || resp.Code != 40903 {
		t.Fatalf("重复开通应 40903: %d %+v", rec.Code, resp)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/env/stop", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("停止失败: %d %+v", rec.Code, resp)
	}
	var stopped model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&stopped).Error; err != nil {
		t.Fatal(err)
	}
	if stopped.Status != model.EnvStopped {
		t.Fatalf("状态应为 STOPPED: %+v", stopped)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/start", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("启动失败: %d %+v", rec.Code, resp)
	}

	rec, resp = e.do(t, http.MethodPut, "/api/env/ports", token, map[string]any{
		"port_config_version": 1,
		"mappings":            []map[string]any{{"host_port": 20023, "container_port": 8080, "remark": "web"}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("改端口失败: %d %+v", rec.Code, resp)
	}
	decodeData(t, resp, &managed)
	if managed.PortConfigVersion != 2 || len(managed.CustomPorts) != 1 || managed.CustomPorts[0].HostPort != 20023 {
		t.Fatalf("端口未更新: %+v", managed)
	}

	rec, resp = e.do(t, http.MethodPut, "/api/env/ports", token, map[string]any{
		"port_config_version": 2,
		"mappings":            []map[string]any{{"host_port": 20022, "container_port": 80}},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("锁定端口应 400: %d %+v", rec.Code, resp)
	}
	rec, resp = e.do(t, http.MethodPut, "/api/env/ports", token, map[string]any{
		"port_config_version": 1,
		"mappings":            []map[string]any{{"host_port": 20024, "container_port": 80}},
	})
	if rec.Code != http.StatusConflict || resp.Code != 40908 {
		t.Fatalf("过期版本应 40908: %d %+v", rec.Code, resp)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/env/reset", token, map[string]string{"confirm_group_name": "错误名称"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("确认名称错误应 400: %d %+v", rec.Code, resp)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/reset", token, map[string]string{"confirm_group_name": group.Name})
	if rec.Code != http.StatusOK {
		t.Fatalf("重置失败: %d %+v", rec.Code, resp)
	}
	var after model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.EnvRunning || after.ContainerID == stopped.ContainerID ||
		after.HostID != host.ID || after.PortMappings[0].HostPort != 20023 {
		t.Fatalf("重置后状态不正确: %+v", after)
	}
}

func TestProvisionWithoutCapacityReturns40907(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusConflict || resp.Code != 40907 {
		t.Fatalf("无宿主机名额应 40907: %d %+v", rec.Code, resp)
	}
}

func TestStaticOverrideAndFallback(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")

	rec, resp := e.do(t, http.MethodPut, "/api/admin/groups/"+itoa(group.ID)+"/static-env", adminToken,
		map[string]any{
			"host_id": host.ID, "base_port": 20020, "ssh_user": "student", "ssh_password": "static-pass",
			"ch_http_host": "10.60.254.43", "ch_http_port": 28123, "ch_tcp_port": 29000,
			"port_range_hint": "20023-20039", "note": "旧集群静态入口",
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("写入静态覆盖失败: %d %+v", rec.Code, resp)
	}
	var env model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&env).Error; err != nil {
		t.Fatal(err)
	}
	if env.Status != model.EnvStaticOnly || env.StaticOverride == nil ||
		env.StaticOverride.SSHHost != host.PublicIP || env.StaticOverride.SSHPort != 20020 {
		t.Fatalf("静态覆盖缺省推导不正确: %+v", env)
	}
	if _, err := e.envSvc.ResolveClickHouseEndpoint(context.Background(), group.ID); err == nil {
		t.Fatal("托管宿主上的 STATIC_ONLY 不应解析静态端点")
	}
	// 托管宿主上的 STATIC_ONLY 视为待开通。
	_, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var view struct {
		State string `json:"state"`
	}
	decodeData(t, resp, &view)
	if view.State != "UNPROVISIONED" {
		t.Fatalf("托管宿主上的 STATIC_ONLY 应为 UNPROVISIONED: %+v", view)
	}

	if err := e.db.Model(&model.LabHost{}).Where("id = ?", host.ID).Update("managed", false).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var staticView struct {
		State       string `json:"state"`
		Mode        string `json:"mode"`
		SSHCommand  string `json:"ssh_command"`
		SSHUser     string `json:"ssh_user"`
		SSHPassword string `json:"ssh_password"`
		StaticNote  string `json:"static_note"`
	}
	decodeData(t, resp, &staticView)
	if staticView.State != "STATIC" || staticView.Mode != "STATIC" ||
		staticView.SSHPassword != "static-pass" || staticView.StaticNote != "旧集群静态入口" ||
		staticView.SSHUser != "student" || !strings.Contains(staticView.SSHCommand, "student@10.60.254.43") {
		t.Fatalf("静态视图不正确: %+v", staticView)
	}
	for _, action := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/env/start", nil},
		{http.MethodPost, "/api/env/stop", nil},
		{http.MethodPost, "/api/env/reset", map[string]string{"confirm_group_name": group.Name}},
		{http.MethodPut, "/api/env/ports", map[string]any{"port_config_version": 0, "mappings": []any{}}},
	} {
		rec, resp = e.do(t, action.method, action.path, token, action.body)
		if rec.Code != http.StatusForbidden || resp.Code != 40302 {
			t.Fatalf("静态模式 %s %s 应 40302: %d %+v", action.method, action.path, rec.Code, resp)
		}
	}
	endpoint, err := e.envSvc.ResolveClickHouseEndpoint(context.Background(), group.ID)
	if err != nil || endpoint.Host != "10.60.254.43" || endpoint.HTTPPort != 28123 || endpoint.TCPPort != 29000 {
		t.Fatalf("静态 ClickHouse 端点解析不正确: %+v %v", endpoint, err)
	}

	if err := e.db.Model(&model.LabHost{}).Where("id = ?", host.ID).Update("managed", true).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("切回托管后开通失败: %d %+v", rec.Code, resp)
	}
	var provisioned model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&provisioned).Error; err != nil {
		t.Fatal(err)
	}
	if provisioned.ID != env.ID || provisioned.Status != model.EnvRunning ||
		provisioned.SSHUser != "root" ||
		provisioned.StaticOverride == nil || provisioned.StaticOverride.SSHPasswordEnc == "" ||
		provisioned.StaticOverride.SSHUser != "student" {
		t.Fatalf("应复用静态环境记录、重置 root 并保留 static_override: %+v", provisioned)
	}
	_, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var managedView struct {
		SSHUser    string `json:"ssh_user"`
		SSHCommand string `json:"ssh_command"`
	}
	decodeData(t, resp, &managedView)
	if managedView.SSHUser != "root" || !strings.HasPrefix(managedView.SSHCommand, "ssh -p 20020 root@") {
		t.Fatalf("托管视图 SSH 用户应为 root: %+v", managedView)
	}
	if err := e.db.Model(&model.LabHost{}).Where("id = ?", host.ID).Update("managed", false).Error; err != nil {
		t.Fatal(err)
	}
	_, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	decodeData(t, resp, &staticView)
	if staticView.SSHUser != "student" || !strings.Contains(staticView.SSHCommand, "student@10.60.254.43") {
		t.Fatalf("切回静态后应恢复静态账号: %+v", staticView)
	}
}

func TestAdminHostAPIAndRBAC(t *testing.T) {
	e := newTestEnv(t)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	ta := seedUser(t, e.db, "20260002", "助教一", model.RoleTA, "tapass123")
	taToken := e.login(t, ta.StudentID, "tapass123")

	body := map[string]any{
		"name": "host-a", "ip": "192.168.0.211", "public_ip": "10.60.254.43",
		"docker_port": 2376, "tls_cert_dir": e.hostCertRoot + "/host-a",
		"base_image": "lab-base:ubuntu2204-v1", "managed": true, "max_groups": 13,
		"allowed_group_range": "1-10", "cpu_limit_cores": 4, "memory_limit_mb": 4096,
		"enabled": true,
	}
	rec, resp := e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建宿主机失败: %d %+v", rec.Code, resp)
	}
	var created struct {
		ID     int64  `json:"id"`
		Online bool   `json:"online"`
		Name   string `json:"name"`
	}
	decodeData(t, resp, &created)
	if created.ID == 0 || created.Name != "host-a" {
		t.Fatalf("创建响应不正确: %+v", created)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("重复宿主机应 409: %d %+v", rec.Code, resp)
	}
	body["tls_cert_dir"] = "/etc/ssl"
	body["ip"] = "192.168.0.212"
	rec, _ = e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("证书目录越界应 400: %d", rec.Code)
	}
	body["tls_cert_dir"] = e.hostCertRoot + "/host-b"
	body["memory_limit_mb"] = 128
	rec, _ = e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("内存低于 DB 约束应 400: %d", rec.Code)
	}
	body["memory_limit_mb"] = 4096
	body["tls_cert_dir"] = ""
	rec, _ = e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("托管宿主机缺证书目录应 400: %d", rec.Code)
	}
	body["tls_cert_dir"] = e.hostCertRoot + "/host-b"
	body["gateway_conf_dir"] = "/etc/nginx/gateway'; rm -rf /"
	rec, _ = e.do(t, http.MethodPost, "/api/admin/hosts", adminToken, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 gateway_conf_dir 应 400: %d", rec.Code)
	}

	_, resp = e.do(t, http.MethodGet, "/api/admin/hosts", adminToken, nil)
	var hosts []struct {
		ID       int64 `json:"id"`
		Occupied int64 `json:"occupied"`
		Desired  int64 `json:"desired_config_version"`
		Applied  int64 `json:"applied_config_version"`
		Online   bool  `json:"online"`
	}
	decodeData(t, resp, &hosts)
	if len(hosts) != 1 || !hosts[0].Online || hosts[0].Desired != 0 || hosts[0].Applied != 0 {
		t.Fatalf("宿主机列表不正确: %+v", hosts)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/admin/hosts/"+itoa(created.ID)+"/ping", adminToken, nil)
	var ping struct {
		DockerOK       bool   `json:"docker_ok"`
		GatewayOK      bool   `json:"gateway_ok"`
		GatewayVersion string `json:"gateway_version"`
	}
	decodeData(t, resp, &ping)
	if rec.Code != http.StatusOK || !ping.DockerOK || !ping.GatewayOK || ping.GatewayVersion != "v0" {
		t.Fatalf("探活结果不正确: %d %+v", rec.Code, ping)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/admin/hosts/"+itoa(created.ID)+"/reconcile-gateway", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("对账失败: %d %+v", rec.Code, resp)
	}

	rec, _ = e.do(t, http.MethodGet, "/api/admin/hosts", taToken, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("TA 不应访问宿主机列表: %d", rec.Code)
	}
	rec, _ = e.do(t, http.MethodGet, "/api/admin/hosts/"+itoa(created.ID)+"/environments", taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("TA 应可查看宿主机容器总览: %d", rec.Code)
	}
}

func TestAdminEnvironmentsOmitPassword(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	rec, resp := e.do(t, http.MethodGet, "/api/admin/hosts/"+itoa(host.ID)+"/environments", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("容器总览失败: %d %+v", rec.Code, resp)
	}
	if strings.Contains(string(resp.Data), "ssh_password") || strings.Contains(string(resp.Data), `"password"`) {
		t.Fatalf("容器总览泄露密码字段: %s", string(resp.Data))
	}
	var envs []struct {
		GroupID     int64  `json:"group_id"`
		ContainerID string `json:"container_id"`
		Status      string `json:"status"`
	}
	decodeData(t, resp, &envs)
	if len(envs) != 1 || envs[0].GroupID != group.ID || envs[0].Status != model.EnvRunning {
		t.Fatalf("容器总览不正确: %+v", envs)
	}
}

func TestResolveClickHouseEndpointStates(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	endpoint, err := e.envSvc.ResolveClickHouseEndpoint(context.Background(), group.ID)
	if err != nil || endpoint.Host != "192.168.0.211" || endpoint.HTTPPort != 20021 || endpoint.TCPPort != 20022 {
		t.Fatalf("托管端点解析不正确: %+v %v", endpoint, err)
	}
}

func seedAdminUser(t *testing.T, e *testEnv) string {
	t.Helper()
	admin := seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "adminpass")
	return admin.StudentID
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	return string(digits)
}

func TestStaticOverridePreservesManagedEnvironment(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	var before model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	rec, resp := e.do(t, http.MethodPut, "/api/admin/groups/"+itoa(group.ID)+"/static-env", adminToken,
		map[string]any{
			"host_id": host.ID, "base_port": 20020, "ssh_user": "root", "ssh_password": "new-static",
			"ch_http_host": "10.60.254.43", "ch_http_port": 28123, "ch_tcp_port": 29000,
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("写入静态覆盖失败: %d %+v", rec.Code, resp)
	}
	var after model.GroupEnvironment
	if err := e.db.First(&after, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.EnvRunning || after.ContainerID != before.ContainerID ||
		after.SSHPasswordEnc != before.SSHPasswordEnc || after.HostID != before.HostID ||
		after.PortConfigVersion != before.PortConfigVersion {
		t.Fatalf("静态覆盖不得破坏托管数据: before=%+v after=%+v", before, after)
	}
	if after.StaticOverride == nil || after.StaticOverride.SSHPasswordEnc == "" ||
		after.StaticOverride.SSHHost != host.PublicIP || after.StaticOverride.SSHPort != 20020 {
		t.Fatalf("static_override 未正确写入: %+v", after.StaticOverride)
	}
}

func TestHostManagedTogglePreservesEnvironment(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	var before model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	payload := map[string]any{
		"name": host.Name, "ip": host.IP, "public_ip": host.PublicIP, "docker_port": host.DockerPort,
		"tls_cert_dir": e.hostCertRoot + "/toggle", "base_image": host.BaseImage, "managed": false,
		"max_groups": host.MaxGroups, "allowed_group_range": nil, "cpu_limit_cores": host.CPULimitCores,
		"memory_limit_mb": host.MemoryLimitMB, "enabled": true,
	}
	rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("切换静态失败: %d %+v", rec.Code, resp)
	}
	var after model.GroupEnvironment
	if err := e.db.First(&after, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.ContainerID != before.ContainerID ||
		after.SSHPasswordEnc != before.SSHPasswordEnc || after.HostID != before.HostID {
		t.Fatalf("切换静态不得改变托管数据: before=%+v after=%+v", before, after)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/start", token, nil)
	if rec.Code != http.StatusForbidden || resp.Code != 40302 {
		t.Fatalf("静态模式启动应 40302: %d %+v", rec.Code, resp)
	}

	payload["managed"] = true
	rec, resp = e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("切回托管失败: %d %+v", rec.Code, resp)
	}
	var finalEnv model.GroupEnvironment
	if err := e.db.First(&finalEnv, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalEnv.Status != model.EnvRunning || finalEnv.ContainerID != before.ContainerID {
		t.Fatalf("切回托管后环境应保持 RUNNING: %+v", finalEnv)
	}
	var finalHost model.LabHost
	if err := e.db.First(&finalHost, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalHost.DesiredConfigVersion != finalHost.AppliedConfigVersion || finalHost.DesiredConfigVersion <= 1 {
		t.Fatalf("切回托管应重新发布网关: %+v", finalHost)
	}
}

func TestHostEditDoesNotRollbackGatewayVersions(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	var before model.LabHost
	if err := e.db.First(&before, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	payload := map[string]any{
		"name": "test-host-renamed", "ip": host.IP, "public_ip": host.PublicIP,
		"docker_port": host.DockerPort, "tls_cert_dir": e.hostCertRoot + "/edit",
		"base_image": host.BaseImage, "managed": true, "max_groups": 3,
		"allowed_group_range": "1-10", "cpu_limit_cores": host.CPULimitCores,
		"memory_limit_mb": host.MemoryLimitMB, "enabled": true,
	}
	rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("普通编辑失败: %d %+v", rec.Code, resp)
	}
	var after model.LabHost
	if err := e.db.First(&after, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.DesiredConfigVersion != before.DesiredConfigVersion ||
		after.AppliedConfigVersion != before.AppliedConfigVersion ||
		after.Name != "test-host-renamed" || after.MaxGroups != 3 {
		t.Fatalf("普通编辑不得修改网关版本: before=%+v after=%+v", before, after)
	}
	if !reflect.DeepEqual(before.LastAppliedSnapshot.Groups, after.LastAppliedSnapshot.Groups) {
		t.Fatalf("普通编辑不得改写快照: before=%+v after=%+v",
			before.LastAppliedSnapshot, after.LastAppliedSnapshot)
	}
}

func TestStaticViewWithoutOverrideStillRenders(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	if err := e.db.Model(&model.LabHost{}).Where("id = ?", host.ID).Update("managed", false).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp := e.do(t, http.MethodGet, "/api/env/my", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("静态无覆盖应返回可展示视图: %d %+v", rec.Code, resp)
	}
	var view struct {
		State string `json:"state"`
		Mode  string `json:"mode"`
	}
	decodeData(t, resp, &view)
	if view.State != "STATIC" || view.Mode != "STATIC" {
		t.Fatalf("静态视图不正确: %+v", view)
	}
	if _, err := e.envSvc.ResolveClickHouseEndpoint(context.Background(), group.ID); err == nil {
		t.Fatal("静态未配置端点应返回错误")
	}
}

func TestManagedTogglePublishFailureLeavesReconcilableState(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	host := seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	var before model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	payload := map[string]any{
		"name": host.Name, "ip": host.IP, "public_ip": host.PublicIP, "docker_port": host.DockerPort,
		"tls_cert_dir": e.hostCertRoot + "/toggle-fail", "base_image": host.BaseImage,
		"managed": false, "max_groups": host.MaxGroups, "allowed_group_range": nil,
		"cpu_limit_cores": host.CPULimitCores, "memory_limit_mb": host.MemoryLimitMB, "enabled": true,
	}
	if rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload); rec.Code != http.StatusOK {
		t.Fatalf("切换静态失败: %d %+v", rec.Code, resp)
	}
	e.envTransport.failTest = true
	payload["managed"] = true
	rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload)
	if rec.Code != http.StatusInternalServerError ||
		(resp.Code != 50002 && resp.Code != 50003) {
		t.Fatalf("切回托管时网关失败应返回 50002/50003: %d %+v", rec.Code, resp)
	}
	var failed model.LabHost
	if err := e.db.First(&failed, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !failed.Managed || failed.DesiredConfigVersion <= failed.AppliedConfigVersion {
		t.Fatalf("失败后应保留 managed=true 且 desired>applied 可对账: %+v", failed)
	}
	var unchanged model.GroupEnvironment
	if err := e.db.First(&unchanged, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unchanged.Status != before.Status || unchanged.ContainerID != before.ContainerID ||
		unchanged.SSHPasswordEnc != before.SSHPasswordEnc {
		t.Fatalf("发布失败不得破坏托管环境: before=%+v after=%+v", before, unchanged)
	}

	e.envTransport.failTest = false
	rec, resp = e.do(t, http.MethodPost, "/api/admin/hosts/"+itoa(host.ID)+"/reconcile-gateway", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("对账失败: %d %+v", rec.Code, resp)
	}
	var reconciled model.LabHost
	if err := e.db.First(&reconciled, host.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reconciled.DesiredConfigVersion != reconciled.AppliedConfigVersion ||
		len(reconciled.LastAppliedSnapshot.Groups) != 1 {
		t.Fatalf("对账后应收敛且包含本组: %+v", reconciled)
	}
}

func TestManualReconcileRejectsStaticAndUnreachableHost(t *testing.T) {
	e := newTestEnv(t)
	host := seedEnvHost(t, e, 2)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	payload := map[string]any{
		"name": host.Name, "ip": host.IP, "public_ip": host.PublicIP, "docker_port": host.DockerPort,
		"tls_cert_dir": e.hostCertRoot + "/reconcile", "base_image": host.BaseImage,
		"managed": false, "max_groups": host.MaxGroups, "allowed_group_range": nil,
		"cpu_limit_cores": host.CPULimitCores, "memory_limit_mb": host.MemoryLimitMB, "enabled": true,
	}
	if rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload); rec.Code != http.StatusOK {
		t.Fatalf("切换静态失败: %d %+v", rec.Code, resp)
	}
	rec, resp := e.do(t, http.MethodPost, "/api/admin/hosts/"+itoa(host.ID)+"/reconcile-gateway", adminToken, nil)
	if rec.Code != http.StatusForbidden || resp.Code != 40302 {
		t.Fatalf("静态宿主机手动对账应 40302: %d %+v", rec.Code, resp)
	}
	payload["managed"] = true
	if rec, resp := e.do(t, http.MethodPut, "/api/admin/hosts/"+itoa(host.ID), adminToken, payload); rec.Code != http.StatusOK {
		t.Fatalf("切回托管失败: %d %+v", rec.Code, resp)
	}
	e.envTransport.probeErr = errors.New("gateway offline")
	rec, resp = e.do(t, http.MethodPost, "/api/admin/hosts/"+itoa(host.ID)+"/reconcile-gateway", adminToken, nil)
	if rec.Code == http.StatusOK {
		t.Fatalf("不可达宿主机手动对账应返回错误: %+v", resp)
	}
}

func TestProvisionFailureExposesLastError(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	seedEnvHost(t, e, 2)
	e.envTransport.failTest = true
	rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code == http.StatusOK {
		t.Fatalf("发布失败不应成功: %+v", resp)
	}
	_, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var view struct {
		Status    string `json:"status"`
		LastError string `json:"last_error"`
	}
	decodeData(t, resp, &view)
	if view.LastError == "" || view.Status != model.EnvProvisioning {
		t.Fatalf("应下发 last_error 供重试: %+v", view)
	}
	var failedGroup model.LabGroup
	if err := e.db.First(&failedGroup, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if failedGroup.Locked {
		t.Fatal("开通失败不得锁定小组")
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/reset", token, map[string]string{"confirm_group_name": group.Name})
	if rec.Code != http.StatusConflict || resp.Code != 40903 {
		t.Fatalf("开通失败态不得通过重置恢复: %d %+v", rec.Code, resp)
	}
	e.envTransport.failTest = false
	rec, resp = e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("重试开通应成功: %d %+v", rec.Code, resp)
	}
	var locked model.LabGroup
	if err := e.db.First(&locked, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !locked.Locked {
		t.Fatal("重试开通成功后应锁定小组")
	}
}

func TestResetDeleteFailureUsesResetRetryPath(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	seedEnvHost(t, e, 2)
	if rec, resp := e.do(t, http.MethodPost, "/api/env/provision", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("开通失败: %d %+v", rec.Code, resp)
	}
	var before model.GroupEnvironment
	if err := e.db.Where("group_id = ?", group.ID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	e.envRuntime.failRemove = 1
	rec, resp := e.do(t, http.MethodPost, "/api/env/reset", token, map[string]string{"confirm_group_name": group.Name})
	if rec.Code == http.StatusOK {
		t.Fatalf("删除旧容器失败时重置应失败: %+v", resp)
	}
	_, resp = e.do(t, http.MethodGet, "/api/env/my", token, nil)
	var failedView struct {
		Status    string `json:"status"`
		LastError string `json:"last_error"`
	}
	decodeData(t, resp, &failedView)
	if failedView.Status != model.EnvResetting || failedView.LastError == "" {
		t.Fatalf("重置失败应保留 RESETTING + last_error: %+v", failedView)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/provision", token, nil)
	if rec.Code != http.StatusConflict || resp.Code != 40903 {
		t.Fatalf("重置失败态不得通过开通恢复: %d %+v", rec.Code, resp)
	}
	var still model.GroupEnvironment
	if err := e.db.First(&still, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if still.Status != model.EnvResetting || still.ContainerID != before.ContainerID {
		t.Fatalf("开通不得把旧容器标回 RUNNING: %+v", still)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/env/reset", token, map[string]string{"confirm_group_name": group.Name})
	if rec.Code != http.StatusOK {
		t.Fatalf("重试重置应成功: %d %+v", rec.Code, resp)
	}
	var final model.GroupEnvironment
	if err := e.db.First(&final, before.ID).Error; err != nil {
		t.Fatal(err)
	}
	if final.Status != model.EnvRunning || final.ContainerID == before.ContainerID {
		t.Fatalf("重试重置后应使用新容器并 RUNNING: %+v", final)
	}
}
