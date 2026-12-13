package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/testutil"
)

// 压测目标（与 phase-4-5.md §7.2 M3-2B 一致）。
const (
	loadGroups      = 10
	loadSQLRules    = 10
	loadWatermark   = 10.0
	loadRuleScore   = 9.0
	loadWorkers     = 6
	loadMaxExecTime = 5 * time.Second
	loadMaxP95      = 15 * time.Second
)

// loadEnv 是 10 组并发压测夹具。
type loadEnv struct {
	db       *gorm.DB
	queue    *JudgeQueue
	svc      *JudgeService
	subs     *SubmissionService
	store    *filestore.Store
	cipher   *crypto.Cipher
	expID    int64
	userIDs  []int64
	groupIDs []int64
	ctx      context.Context
}

// newLoadEnv 创建 loadGroups 个小组、一个绑定“1 水印 + 10 SQL”规则的实验。
func newLoadEnv(t *testing.T, chPort int) *loadEnv {
	t.Helper()
	db := testutil.NewDB(t)
	store, err := filestore.New(t.TempDir())
	if err != nil {
		t.Fatalf("初始化文件存储失败: %v", err)
	}
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatalf("初始化加密器失败: %v", err)
	}
	envs := NewEnvService(db, cipher, nil)
	subs := NewSubmissionService(db, store, cipher, envs)
	queue := NewJudgeQueue(db, store, cipher, envs, loadWorkers)
	svc := NewJudgeService(db, envs, judge.NewPinger(judge.NewClickHouseClient(), time.Second), queue)
	ctx := context.Background()

	host := model.LabHost{
		Name: "load-host", IP: "127.0.0.1", PublicIP: "127.0.0.1", DockerPort: 2376,
		Managed: false, MaxGroups: loadGroups + 1, CPULimitCores: 8, MemoryLimitMB: 8192, Enabled: true,
	}
	if err := db.Create(&host).Error; err != nil {
		t.Fatalf("创建宿主机失败: %v", err)
	}
	out := &loadEnv{db: db, queue: queue, svc: svc, subs: subs, store: store, cipher: cipher, ctx: ctx}
	now := time.Now()
	for i := 0; i < loadGroups; i++ {
		watermark := fmt.Sprintf("wm-load-%02d", i+1)
		user := model.User{
			StudentID: fmt.Sprintf("load%03d", i+1), RealName: fmt.Sprintf("压测学生%d", i+1),
			Username: fmt.Sprintf("load%03d", i+1), PasswordHash: strPtr("hash"),
			AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建学生失败: %v", err)
		}
		group := model.LabGroup{GroupNo: i + 1, Name: fmt.Sprintf("压测组%d", i+1),
			ExpectedWatermarks: []string{watermark}}
		if err := db.Create(&group).Error; err != nil {
			t.Fatalf("创建小组失败: %v", err)
		}
		if err := db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: user.ID}).Error; err != nil {
			t.Fatalf("加入小组失败: %v", err)
		}
		basePort := 30000 + i*20
		env := model.GroupEnvironment{
			GroupID: group.ID, HostID: host.ID, BasePort: basePort, PortConfigVersion: 1,
			SSHUser: "student", PortMappings: []model.PortMapping{}, Status: model.EnvStaticOnly,
			StaticOverride: &model.StaticOverride{
				SSHHost: "127.0.0.1", SSHPort: basePort + 2, SSHUser: "student",
				CHHTTPHost: "127.0.0.1", CHHTTPPort: chPort, CHTCPPort: basePort + 3,
			},
		}
		if err := db.Create(&env).Error; err != nil {
			t.Fatalf("创建静态环境失败: %v", err)
		}
		out.userIDs = append(out.userIDs, user.ID)
		out.groupIDs = append(out.groupIDs, group.ID)
	}

	units := NewTestUnitService(db)
	unit, err := units.Create(ctx, TestUnitInput{Description: "压测规则", Payload: loadPayload()})
	if err != nil {
		t.Fatalf("创建规则失败: %v", err)
	}
	exps := NewExperimentService(db, store, subs, 1<<20, 2<<20)
	exp, err := exps.Create(ctx, ExperimentInput{
		Category: "阶段四", Title: "压测实验", EvalMode: model.EvalModeBoth,
		AutoMaxScore: loadWatermark + loadSQLRules*loadRuleScore, ManualMaxScore: 10,
	})
	if err != nil {
		t.Fatalf("创建实验失败: %v", err)
	}
	if err := units.BindExperiment(ctx, exp.ID, &unit.ID); err != nil {
		t.Fatalf("绑定规则失败: %v", err)
	}
	out.expID = exp.ID
	t.Cleanup(func() {
		queue.Shutdown()
		queue.Wait()
	})
	return out
}

// loadPayload 构造“1 水印 + 10 条 SQL”的双模同构规则。
func loadPayload() judge.TestUnitPayload {
	payload := judge.TestUnitPayload{
		ExpectedTables: []string{"tables_summary"},
		WatermarkRule: judge.WatermarkRule{
			CheckID: "wm_group_verify", Title: "Kafka 专属水印核验",
			Score: loadWatermark, MinMatchRatio: 1, MatchMode: judge.WatermarkMatchLine,
		},
	}
	for i := 0; i < loadSQLRules; i++ {
		payload.OnlineRules = append(payload.OnlineRules, judge.CheckRule{
			CheckID: fmt.Sprintf("rule_%02d", i+1), Title: fmt.Sprintf("在线检查项 %d", i+1),
			Score: loadRuleScore,
			SQL:   fmt.Sprintf("SELECT count() AS cnt FROM parts_%02d", i+1),
			Assertion: judge.Assertion{Op: judge.OpEq, Column: "cnt",
				Expected: float64(10)},
		})
		payload.OfflineSlotsAndRules.Rules = append(payload.OfflineSlotsAndRules.Rules, judge.CheckRule{
			CheckID: fmt.Sprintf("rule_%02d", i+1), Title: fmt.Sprintf("离线检查项 %d", i+1),
			Score: loadRuleScore,
			SQL: fmt.Sprintf("SELECT COUNT(*) AS cnt FROM tables_summary WHERE row_count >= %d",
				i+1),
			Assertion: judge.Assertion{Op: judge.OpEq, Column: "cnt",
				Expected: float64(10)},
		})
	}
	payload.OfflineSlotsAndRules.Slots = []judge.OfflineSlot{{
		SlotKey: "tables_summary", Filename: "tables_summary.csv", TableName: "tables_summary",
		Required: true, MaxRows: 500,
		Columns: []judge.OfflineColumn{
			{Name: "table_name", Type: "TEXT", Required: true},
			{Name: "row_count", Type: "INTEGER", Required: true},
		},
	}}
	return payload
}

// loadCSV 生成 10 行、行数均 >= 10 的离线 CSV（满足全部 10 条规则）。
func loadCSV() string {
	var b strings.Builder
	b.WriteString("table_name,row_count\n")
	for i := 0; i < loadSQLRules; i++ {
		fmt.Fprintf(&b, "t%02d,%d\n", i+1, 100+i)
	}
	return b.String()
}

// submitForLoad 为指定小组创建一次提交。
func (e *loadEnv) submitForLoad(t *testing.T, groupIndex int, mode string) int64 {
	t.Helper()
	dto, err := e.subs.Submit(e.ctx, e.userIDs[groupIndex], e.expID,
		e.groupIDs[groupIndex], e.buildUpload(t, groupIndex, mode))
	if err != nil {
		t.Fatalf("压测提交失败: %v", err)
	}
	return dto.ID
}

// buildUpload 构造指定小组的提交上传内容。
func (e *loadEnv) buildUpload(t *testing.T, groupIndex int, mode string) *SubmissionUpload {
	t.Helper()
	save := func(content, ext string) *filestore.Saved {
		saved, err := e.store.SaveTemp(strings.NewReader(content), 1<<20, ext, nil)
		if err != nil {
			t.Fatalf("写入临时文件失败: %v", err)
		}
		return saved
	}
	watermark := fmt.Sprintf("wm-load-%02d\n", groupIndex+1)
	up := &SubmissionUpload{
		UsedEvalMode:   mode,
		Report:         save("%PDF-1.4\nreport", ".pdf"),
		ReportName:     "报告.pdf",
		Code:           save("PK\x03\x04code", ".zip"),
		CodeName:       "code.zip",
		Watermark:      save(watermark, ".txt"),
		OfflineCSV:     map[string]*filestore.Saved{},
		OfflineCSVName: map[string]string{},
	}
	if mode == model.EvalModeOnline {
		up.CHDatabase = "di_lab"
		up.CHUsername = "default"
		up.CHPassword = "secret"
		return up
	}
	up.OfflineCSV["tables_summary"] = save(loadCSV(), ".csv")
	up.OfflineCSVName["tables_summary"] = "tables_summary.csv"
	return up
}

// loadTimings 是一轮压测的耗时统计。
type loadTimings struct {
	enqueue   time.Duration
	execMax   time.Duration
	execSum   time.Duration
	writeBack time.Duration
	e2e       []time.Duration
}

// percentile 返回指定分位耗时（升序取样）。
func (l *loadTimings) percentile(p float64) time.Duration {
	if len(l.e2e) == 0 {
		return 0
	}
	idx := int(float64(len(l.e2e)-1) * p)
	return l.e2e[idx]
}

// run 触发并发入队并等待全部终态，按 DB 时间戳统计三段耗时。
func (e *loadEnv) run(t *testing.T, mode string) *loadTimings {
	t.Helper()
	ids := make([]int64, 0, loadGroups)
	for i := 0; i < loadGroups; i++ {
		ids = append(ids, e.submitForLoad(t, i, mode))
	}
	start := time.Now()
	for i, id := range ids {
		if _, err := e.svc.RunJudge(e.ctx, e.userIDs[i], false, id); err != nil {
			t.Fatalf("压测入队失败: %v", err)
		}
	}
	timings := &loadTimings{enqueue: time.Since(start)}
	if err := e.queue.Start(); err != nil {
		t.Fatalf("启动压测队列失败: %v", err)
	}

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		pending := 0
		for _, id := range ids {
			var sub model.Submission
			if err := e.db.First(&sub, id).Error; err != nil {
				t.Fatalf("读取提交失败: %v", err)
			}
			switch sub.TestStatus {
			case model.TestStatusQueued, model.TestStatusTesting:
				pending++
			}
		}
		if pending == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	for _, id := range ids {
		var sub model.Submission
		if err := e.db.First(&sub, id).Error; err != nil {
			t.Fatalf("读取提交失败: %v", err)
		}
		if sub.TestStatus != model.TestStatusPassed {
			t.Fatalf("压测任务应全部通过，提交 %d 实际 %s（%s）",
				id, sub.TestStatus, sub.LastError)
		}
		if sub.QueuedAt == nil || sub.StartedAt == nil || sub.JudgedAt == nil {
			t.Fatalf("时间戳不完整: %+v", sub)
		}
		exec := sub.JudgedAt.Sub(*sub.StartedAt)
		timings.execMax = maxDuration(timings.execMax, exec)
		timings.execSum += exec
		timings.e2e = append(timings.e2e, sub.JudgedAt.Sub(*sub.QueuedAt))
	}
	sort.Slice(timings.e2e, func(i, j int) bool { return timings.e2e[i] < timings.e2e[j] })
	timings.writeBack = timings.execMax - timings.execSum/time.Duration(loadGroups)
	if timings.writeBack < 0 {
		timings.writeBack = 0
	}
	return timings
}

// maxDuration 返回较大值。
func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// TestJudgeLoadConcurrentGroups 是 10 组并发压测（在线与离线各一轮）。
func TestJudgeLoadConcurrentGroups(t *testing.T) {
	fake := newFakeClickHouse(t)
	fake.setHandler(func(string) (int, string) { return 200, `{"cnt":"10"}` })
	port := fake.port(t)

	for _, mode := range []string{model.EvalModeOnline, model.EvalModeOffline} {
		t.Run(mode, func(t *testing.T) {
			env := newLoadEnv(t, port)
			timings := env.run(t, mode)
			p95 := timings.percentile(0.95)
			t.Logf("%s 压测：%d 组 / %d Workers / 入队 %v / 平均纯执行 %v / 最大纯执行 %v / 估算写回 %v / 端到端 P95 %v",
				mode, loadGroups, loadWorkers, timings.enqueue,
				timings.execSum/time.Duration(loadGroups), timings.execMax, timings.writeBack, p95)
			if timings.execMax > loadMaxExecTime {
				t.Fatalf("纯执行耗时 %v 超过 %v 目标", timings.execMax, loadMaxExecTime)
			}
			if p95 > loadMaxP95 {
				t.Fatalf("端到端 P95 %v 超过 %v 目标", p95, loadMaxP95)
			}
		})
	}
}
