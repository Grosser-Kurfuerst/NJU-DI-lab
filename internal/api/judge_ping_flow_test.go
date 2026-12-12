package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/service"
)

// seedStaticClickHouseEnv 把小组环境指向一个静态 ClickHouse 端点（本地 mock 服务）。
func seedStaticClickHouseEnv(t *testing.T, e *testEnv, groupID int64, httpPort int) {
	t.Helper()
	// 同一场景下的多个小组共用一个非托管宿主机。
	var host model.LabHost
	if err := e.db.Where("name = ?", "static-ch-host").First(&host).Error; err != nil {
		host = model.LabHost{
			Name: "static-ch-host", IP: "127.0.0.1", PublicIP: "127.0.0.1", DockerPort: 2376,
			GatewayContainer: "lab-stream-gateway", GatewayConfDir: "/etc/nginx/gateway",
			BaseImage: "lab-base:ubuntu2204-v1", Managed: false, MaxGroups: 10,
			CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
		}
		if createErr := e.db.Create(&host).Error; createErr != nil {
			t.Fatalf("创建静态宿主机失败: %v", createErr)
		}
	}
	env := model.GroupEnvironment{
		GroupID: groupID, HostID: host.ID, BasePort: 20020, PortConfigVersion: 1,
		SSHUser: "student", PortMappings: []model.PortMapping{}, Status: model.EnvStaticOnly,
		StaticOverride: &model.StaticOverride{
			SSHHost: "127.0.0.1", SSHPort: 20022, SSHUser: "student",
			CHHTTPHost: "127.0.0.1", CHHTTPPort: httpPort, CHTCPPort: httpPort + 1,
		},
	}
	if err := e.db.Create(&env).Error; err != nil {
		t.Fatalf("创建静态环境失败: %v", err)
	}
}

// mockClickHouse 启动一个只回版本的 ClickHouse 假服务并返回端口。
func mockClickHouse(t *testing.T, tables []string, version string) int {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sql := string(body)
		switch {
		case strings.Contains(sql, "version()"):
			_, _ = io.WriteString(w, `{"ver":"`+version+`"}`+"\n")
		case strings.Contains(sql, "system.tables"):
			for _, table := range tables {
				_, _ = io.WriteString(w, `{"name":"`+table+`"}`+"\n")
			}
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "Code: 62. DB::Exception: Syntax error")
		}
	}))
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("解析 mock 地址失败: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("解析 mock 端口失败: %v", err)
	}
	return port
}

func TestPingClickHouseStages(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	mockPort := mockClickHouse(t, []string{"pri_cust_contact_info"}, "23.8.1.1")
	seedStaticClickHouseEnv(t, e, group.ID, mockPort)

	// 容器控制台入口：不带 experiment_id，只做到认证阶段。
	rec, resp := e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", token, map[string]any{
		"database": "di_lab", "username": "default", "password": "secret",
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("预检失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var result struct {
		OK      bool   `json:"ok"`
		Stage   string `json:"stage"`
		Version string `json:"version"`
	}
	decodeData(t, resp, &result)
	if !result.OK || result.Stage != "AUTH" || result.Version != "23.8.1.1" {
		t.Fatalf("控制台入口预检结果不正确: %+v", result)
	}

	// 同组 3s 冷却：紧接着的请求返回 429/42901。
	rec, resp = e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", token, map[string]any{
		"database": "di_lab", "username": "default", "password": "secret",
	})
	if rec.Code != http.StatusTooManyRequests || resp.Code != 42901 {
		t.Fatalf("冷却期应 429/42901，得到 %d/%d", rec.Code, resp.Code)
	}

	// 未分组学生直接拒绝。
	other := seedUser(t, e.db, "20260002", "未分组学生", model.RoleStudent, "pass1234")
	otherToken := e.login(t, other.StudentID, "pass1234")
	rec, resp = e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", otherToken, map[string]any{
		"database": "di_lab", "username": "default", "password": "secret",
	})
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("未分组学生应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}

	// 管理员/助教无该端点权限。
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	if rec, _ := e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", adminToken, map[string]any{
		"database": "di_lab", "username": "default",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("管理员调用学生预检应 403，得到 %d", rec.Code)
	}

	// 缺数据库名直接 400。
	rec, _ = e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", token, map[string]any{
		"username": "default",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 database 应 400，得到 %d", rec.Code)
	}
}

func TestPingClickHouseComparesExpectedTables(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	mockPort := mockClickHouse(t, []string{"pri_cust_contact_info"}, "23.8.1.1")
	seedStaticClickHouseEnv(t, e, group.ID, mockPort)

	// 管理员创建规则单元并把实验绑定到该组学生的实验。
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	unit, _ := e.createTestUnit(t, adminToken, 20)
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "作业三", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 30, "manual_max_score": 40,
	})
	if rec, resp := e.do(t, http.MethodPut, "/api/admin/experiments/"+strconv.FormatInt(exp.ID, 10)+"/test-unit",
		adminToken, map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusOK {
		t.Fatalf("绑定规则失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	rec, resp := e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", token, map[string]any{
		"database": "di_lab", "username": "default", "password": "secret",
		"experiment_id": exp.ID,
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("预检失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var result struct {
		OK            bool     `json:"ok"`
		Stage         string   `json:"stage"`
		MatchedCount  int      `json:"matched_count"`
		TotalExpected int      `json:"total_expected"`
		MissingTables []string `json:"missing_tables"`
	}
	decodeData(t, resp, &result)
	if !result.OK || result.Stage != "TABLES" {
		t.Fatalf("带实验的预检应到表名阶段: %+v", result)
	}
	if result.TotalExpected != 2 || result.MatchedCount != 1 {
		t.Fatalf("表名比对数量不正确: %+v", result)
	}
	if len(result.MissingTables) != 1 || result.MissingTables[0] != "dm_v_tr_etc_mx" {
		t.Fatalf("缺失表名不正确: %+v", result.MissingTables)
	}

	// 归档实验直接 404；换第二组学生以避开同组 3s 冷却。
	second := seedUser(t, e.db, "20260009", "学生九", model.RoleStudent, "pass1234")
	secondGroup := model.LabGroup{GroupNo: 2, Name: "实验二组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&secondGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: secondGroup.ID, UserID: second.ID}).Error; err != nil {
		t.Fatal(err)
	}
	seedStaticClickHouseEnv(t, e, secondGroup.ID, mockPort)
	secondToken := e.login(t, second.StudentID, "pass1234")
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).Update("archived", true).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp = e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", secondToken, map[string]any{
		"database": "di_lab", "username": "default", "experiment_id": exp.ID,
	})
	if rec.Code != http.StatusNotFound || resp.Code != 40401 {
		t.Fatalf("归档实验预检应 404/40401，得到 %d/%d", rec.Code, resp.Code)
	}
}

// TestPingClickHouseWithoutExperimentEnv 验证未开通环境的小组拿到明确错误。
func TestPingClickHouseWithoutExperimentEnv(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	rec, resp := e.do(t, http.MethodPost, "/api/judge/ping-clickhouse", token, map[string]any{
		"database": "di_lab", "username": "default", "password": "secret",
	})
	if rec.Code != http.StatusNotFound || resp.Code != 40402 {
		t.Fatalf("未开通环境应 404/40402，得到 %d/%d", rec.Code, resp.Code)
	}
	var _ = service.PingInput{}
}
