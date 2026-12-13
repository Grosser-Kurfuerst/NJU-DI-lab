package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
)

// judgeEnv 在提交夹具之上装配评测队列与服务，队列由测试显式驱动以保持确定性。
type judgeEnv struct {
	*submissionEnv
	queue *JudgeQueue
	svc   *JudgeService
}

// newJudgeEnv 构造评测联调夹具；Worker 未启动，测试直接调用 claimOne + runner.Run。
func newJudgeEnv(t *testing.T) *judgeEnv {
	t.Helper()
	base := newSubmissionEnv(t)
	queue := NewJudgeQueue(base.db, base.store, base.cipher, base.envs, 4)
	svc := NewJudgeService(base.db, base.envs,
		judge.NewPinger(judge.NewClickHouseClient(), time.Second), queue)
	return &judgeEnv{submissionEnv: base, queue: queue, svc: svc}
}

// runPending 同步领取并执行一条排队任务，返回是否领取到任务。
func (e *judgeEnv) runPending(t *testing.T) bool {
	t.Helper()
	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil {
		t.Fatalf("领取任务失败: %v", err)
	}
	if !ok {
		return false
	}
	if err := e.queue.runner.Run(e.ctx, claimed); err != nil {
		t.Fatalf("执行评测失败: %v", err)
	}
	return true
}

// runAll 循环执行直到队列为空。
func (e *judgeEnv) runAll(t *testing.T) {
	t.Helper()
	for e.runPending(t) {
	}
}

// submitOffline 用指定 CSV 内容完成一次真实离线提交。
func (e *judgeEnv) submitOffline(t *testing.T, experimentID int64, csvContent string) *SubmissionDTO {
	t.Helper()
	up := e.upload(t)
	if csvContent != "" {
		e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
		saved, err := e.store.SaveTemp(strings.NewReader(csvContent), 1<<20, ".csv", nil)
		if err != nil {
			t.Fatalf("写入 CSV 失败: %v", err)
		}
		up.OfflineCSV["tables_summary"] = saved
	}
	dto, err := e.subs.Submit(e.ctx, e.userID, experimentID, e.groupID, up)
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	return dto
}

// submitOnline 用静态端点完成一次在线提交。
func (e *judgeEnv) submitOnline(t *testing.T, experimentID int64) *SubmissionDTO {
	t.Helper()
	e.seedStaticClickHouseEnv(t)
	up := e.upload(t)
	up.UsedEvalMode = model.EvalModeOnline
	up.CHDatabase = "di_lab"
	up.CHUsername = "default"
	up.CHPassword = "secret"
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}
	dto, err := e.subs.Submit(e.ctx, e.userID, experimentID, e.groupID, up)
	if err != nil {
		t.Fatalf("在线提交失败: %v", err)
	}
	return dto
}

// mustSubmission 读取提交行。
func (e *judgeEnv) mustSubmission(t *testing.T, id int64) *model.Submission {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, id).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	return &sub
}

// tenTablesCSV 是能让离线规则 cnt = 10 通过的 CSV。
func tenTablesCSV() string {
	names := []string{
		"pri_cust_contact_info", "dm_v_tr_etc_mx", "dm_v_tr_oth_mx", "dm_v_tr_card_mx",
		"dm_v_tr_loan_mx", "dm_v_tr_fund_mx", "dm_v_tr_insur_mx", "dm_v_tr_bond_mx",
		"dm_v_tr_wealth_mx", "dm_v_tr_deposit_mx",
	}
	var b strings.Builder
	b.WriteString("table_name,row_count\n")
	for i, name := range names {
		b.WriteString(name)
		b.WriteString(",")
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteString("\n")
	}
	return b.String()
}

// fakeClickHouse 是受控 ClickHouse HTTP 的联调替身，默认按断言期望返回 JSONEachRow。
type fakeClickHouse struct {
	server  *httptest.Server
	mu      sync.Mutex
	queries []string
	// handler 允许用例定制响应（例如返回语法错误）。
	handler func(sql string) (status int, body string)
}

// newFakeClickHouse 启动替身；默认把每条 SQL 都当作 cnt=10 的成功响应。
func newFakeClickHouse(t *testing.T) *fakeClickHouse {
	t.Helper()
	fake := &fakeClickHouse{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sqlText := string(body)
		fake.mu.Lock()
		fake.queries = append(fake.queries, sqlText)
		handler := fake.handler
		fake.mu.Unlock()
		if handler != nil {
			status, out := handler(sqlText)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(out))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"cnt":"10"}`))
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

// setHandler 替换响应策略。
func (f *fakeClickHouse) setHandler(handler func(sql string) (int, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = handler
}

// port 返回替身监听的端口。
func (f *fakeClickHouse) port(t *testing.T) int {
	t.Helper()
	parsed, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatalf("解析替身地址失败: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("解析替身端口失败: %v", err)
	}
	return port
}

// useFakeClickHouse 把本组静态端点指向替身。
func (e *judgeEnv) useFakeClickHouse(t *testing.T, fake *fakeClickHouse) {
	t.Helper()
	port := fake.port(t)
	if err := e.db.Model(&model.GroupEnvironment{}).Where("group_id = ?", e.groupID).
		Update("static_override", model.StaticOverride{
			SSHHost: "127.0.0.1", SSHPort: 20022, SSHUser: "student",
			CHHTTPHost: "127.0.0.1", CHHTTPPort: port, CHTCPPort: port + 1,
		}).Error; err != nil {
		t.Fatalf("更新静态端点失败: %v", err)
	}
}

// judgeResultJSON 把结果集序列化成可断言文本（用于脱敏检查）。
func judgeResultJSON(t *testing.T, dto *JudgeResultDTO) string {
	t.Helper()
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("序列化评测结果失败: %v", err)
	}
	return string(raw)
}

// newOtherStudent 创建一个不在本组的已注册学生。
func (e *judgeEnv) newOtherStudent(t *testing.T) int64 {
	t.Helper()
	user := model.User{
		StudentID: "2002", RealName: "李四", Username: "小李", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&user).Error; err != nil {
		t.Fatalf("创建其他学生失败: %v", err)
	}
	return user.ID
}

// newStaff 创建助教账号。
func (e *judgeEnv) newStaff(t *testing.T) int64 {
	t.Helper()
	user := model.User{
		StudentID: "9001", RealName: "助教", Username: "ta", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleTA, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&user).Error; err != nil {
		t.Fatalf("创建助教失败: %v", err)
	}
	return user.ID
}
