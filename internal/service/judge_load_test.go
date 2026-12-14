package service

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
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
	loadPayloadSize = 120
)

// loadCSVRows 让离线样本接近 20MB 上限（约 19MB）；-race 下按比例缩小以适配插桩开销。
var loadCSVRows = func() int {
	if raceInstrumented {
		return 15000
	}
	return 150000
}()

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
	csv      []byte
	writer   *timingWriter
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
	envs := NewEnvService(db, cipher, nil, "")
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
	out := &loadEnv{db: db, queue: queue, svc: svc, subs: subs, store: store, cipher: cipher,
		csv: loadCSV(), ctx: ctx}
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
	// 用包装后的写回器实测终态写回耗时（不改变生产路径，只做观测）。
	out.writer = &timingWriter{inner: queue}
	queue.runner.Writer = out.writer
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
				Expected: float64(loadCSVRows)},
		})
	}
	payload.OfflineSlotsAndRules.Slots = []judge.OfflineSlot{{
		SlotKey: "tables_summary", Filename: "tables_summary.csv", TableName: "tables_summary",
		Required: true, MaxRows: loadCSVRows + 1000,
		Columns: []judge.OfflineColumn{
			{Name: "table_name", Type: "TEXT", Required: true},
			{Name: "row_count", Type: "INTEGER", Required: true},
			{Name: "payload", Type: "TEXT"},
		},
	}}
	return payload
}

// loadCSV 生成接近 20MB 的离线样本；所有 row_count >= 10，满足全部 10 条规则。
func loadCSV() []byte {
	padding := strings.Repeat("x", loadPayloadSize)
	var b strings.Builder
	b.Grow(loadCSVRows * (loadPayloadSize + 24))
	b.WriteString("table_name,row_count,payload\n")
	for i := 0; i < loadCSVRows; i++ {
		fmt.Fprintf(&b, "t_%06d,%d,%s\n", i, 100+i%500, padding)
	}
	return []byte(b.String())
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
	saved, err := e.store.SaveTemp(bytes.NewReader(e.csv), MaxOfflineCSVTotalBytes, ".csv", nil)
	if err != nil {
		t.Fatalf("写入压测 CSV 失败: %v", err)
	}
	up.OfflineCSV["tables_summary"] = saved
	up.OfflineCSVName["tables_summary"] = "tables_summary.csv"
	return up
}

// loadAllTerminal 判断给定提交是否全部进入终态。
func loadAllTerminal(e *loadEnv, ids []int64) (bool, error) {
	var pending int64
	err := e.db.Model(&model.Submission{}).
		Where("id IN ? AND test_status IN ?", ids,
			[]string{model.TestStatusQueued, model.TestStatusTesting}).Count(&pending).Error
	return pending == 0, err
}

// loadTimings 是一轮压测的三段耗时与端到端统计。
type loadTimings struct {
	enqueue      time.Duration
	queueing     []time.Duration
	exec         []time.Duration
	writeBack    []time.Duration
	e2e          []time.Duration
	maxQueueing  time.Duration
	avgWriteBack time.Duration
	maxWriteBack time.Duration
	maxExec      time.Duration
	avgExec      time.Duration
	p95          time.Duration
	avgE2E       time.Duration
}

// timingWriter 包装终态写回器，实测每次写回耗时与完成时刻（只观测，不改变行为）。
type timingWriter struct {
	inner     judge.TerminalWriter
	mu        sync.Mutex
	durations map[int64]time.Duration
	finished  map[int64]time.Time
}

// WriteOutcome 记录写回耗时与完成时刻后委托真实写回。
func (w *timingWriter) WriteOutcome(ctx context.Context, out judge.Outcome) error {
	started := time.Now()
	err := w.inner.WriteOutcome(ctx, out)
	done := time.Now()
	w.mu.Lock()
	if w.durations == nil {
		w.durations = make(map[int64]time.Duration, loadGroups)
		w.finished = make(map[int64]time.Time, loadGroups)
	}
	w.durations[out.SubmissionID] += done.Sub(started)
	w.finished[out.SubmissionID] = done
	w.mu.Unlock()
	return err
}

// duration 返回指定提交的写回累计耗时。
func (w *timingWriter) duration(submissionID int64) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.durations[submissionID]
}

// finishedAt 返回指定提交的终态落库完成时刻。
func (w *timingWriter) finishedAt(submissionID int64) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.finished[submissionID]
}

// measure 汇总若干耗时。
type measure struct{ values []time.Duration }

// add 记录一次耗时。
func (m *measure) add(value time.Duration) {
	if value < 0 {
		value = 0
	}
	m.values = append(m.values, value)
}

// max 返回最大值。
func (m *measure) max() time.Duration {
	var out time.Duration
	for _, value := range m.values {
		if value > out {
			out = value
		}
	}
	return out
}

// avg 返回平均值。
func (m *measure) avg() time.Duration {
	if len(m.values) == 0 {
		return 0
	}
	var total time.Duration
	for _, value := range m.values {
		total += value
	}
	return total / time.Duration(len(m.values))
}

// percentile 按最近秩法（nearest-rank）返回分位值：rank = ceil(n*p)，空样本返回 0。
func (m *measure) percentile(p float64) time.Duration {
	if len(m.values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), m.values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := int(math.Ceil(float64(len(sorted)) * p))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

// run 在 Worker 已启动的前提下并发触发 10 组评测，并按 queued_at/started_at/judged_at
// 与实测写回耗时拆分排队、纯执行、终态写回三段。
func (e *loadEnv) run(t *testing.T, mode string) loadTimings {
	t.Helper()
	ids := make([]int64, 0, loadGroups)
	for i := 0; i < loadGroups; i++ {
		ids = append(ids, e.submitForLoad(t, i, mode))
	}

	// Worker 先启动，确保触发时已有 6 个空闲 Worker 可立即领取。
	if err := e.queue.Start(); err != nil {
		t.Fatalf("启动压测队列失败: %v", err)
	}

	// 10 组同时触发：用 barrier 让所有 RunJudge 尽量在同一时刻发起。
	start := make(chan struct{})
	errs := make(chan error, loadGroups)
	var wg sync.WaitGroup
	enqueueStart := time.Now()
	for i, id := range ids {
		wg.Add(1)
		go func(index int, submissionID int64) {
			defer wg.Done()
			<-start
			_, err := e.svc.RunJudge(e.ctx, e.userIDs[index], false, submissionID)
			errs <- err
		}(i, id)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("压测入队失败: %v", err)
		}
	}
	var timings loadTimings
	timings.enqueue = time.Since(enqueueStart)

	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		done, err := loadAllTerminal(e, ids)
		if err != nil {
			t.Fatalf("读取压测状态失败: %v", err)
		}
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	var queueing, exec, writeBack, e2e measure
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
		write := e.writer.duration(id)
		finished := e.writer.finishedAt(id)
		if finished.IsZero() {
			t.Fatalf("提交 %d 缺少写回完成时刻", id)
		}
		queueing.add(sub.StartedAt.Sub(*sub.QueuedAt))
		writeBack.add(write)
		// judged_at 由写回入口取时，故纯执行 = judged_at - started_at；
		// 端到端统计到写回真正落库完成，不把写回排除在外。
		exec.add(sub.JudgedAt.Sub(*sub.StartedAt))
		e2e.add(finished.Sub(*sub.QueuedAt))
	}
	timings.queueing = queueing.values
	timings.exec = exec.values
	timings.writeBack = writeBack.values
	timings.e2e = e2e.values
	timings.maxExec = exec.max()
	timings.avgExec = exec.avg()
	timings.maxQueueing = queueing.max()
	timings.avgWriteBack = writeBack.avg()
	timings.maxWriteBack = writeBack.max()
	timings.p95 = e2e.percentile(0.95)
	timings.avgE2E = e2e.avg()
	return timings
}

// TestLoadPercentileNearestRank 验证 P95 采用最近秩法：10 个样本取最大值，空样本返回 0。
func TestLoadPercentileNearestRank(t *testing.T) {
	var empty measure
	if got := empty.percentile(0.95); got != 0 {
		t.Fatalf("空样本应返回 0，实际 %v", got)
	}
	var single measure
	single.add(3 * time.Millisecond)
	if got := single.percentile(0.95); got != 3*time.Millisecond {
		t.Fatalf("单样本分位应为其本身，实际 %v", got)
	}
	var filled measure
	for i := 1; i <= 10; i++ {
		filled.add(time.Duration(i) * time.Millisecond)
	}
	if got := filled.percentile(0.95); got != 10*time.Millisecond {
		t.Fatalf("10 个样本的 P95 应取最大 10ms（ceil(10*0.95)-1=9），实际 %v", got)
	}
	if got := filled.percentile(0.5); got != 5*time.Millisecond {
		t.Fatalf("10 个样本的 P50 应取 5ms，实际 %v", got)
	}
}

// TestJudgeLoadConcurrentGroups 是 10 组并发压测（在线与离线各一轮）。
//
// 说明：在线轮次使用本地 httptest 模拟 ClickHouse（受控协议一致、零网络抖动），
// 与 docs/testing-guide.md §5.2 要求的真实 ClickHouse 验收明确区分：
// 真实实例的样本一致性需在集成环境另行执行，本压测只证明队列/Worker/写回链路与
// 离线真实 SQLite 的耗时满足 §7.2 指标。
func TestJudgeLoadConcurrentGroups(t *testing.T) {
	fake := newFakeClickHouse(t)
	fake.setHandler(func(string) (int, string) { return 200, `{"cnt":"10"}` })
	port := fake.port(t)

	for _, mode := range []string{model.EvalModeOnline, model.EvalModeOffline} {
		t.Run(mode, func(t *testing.T) {
			env := newLoadEnv(t, port)
			timings := env.run(t, mode)
			if mode == model.EvalModeOffline {
				t.Logf("离线 CSV 样本：%.2fMB / %d 行", float64(len(env.csv))/(1024*1024), loadCSVRows)
			}
			t.Logf("%s 压测：%d 组 / %d Workers / 并发入队总耗时 %v / 排队 平均 %v 最大 %v / "+
				"纯执行 平均 %v 最大 %v / 终态写回 平均 %v 最大 %v / 端到端 平均 %v P95 %v",
				mode, loadGroups, loadWorkers, timings.enqueue,
				avgOf(timings.queueing), timings.maxQueueing,
				timings.avgExec, timings.maxExec,
				timings.avgWriteBack, timings.maxWriteBack,
				timings.avgE2E, timings.p95)
			if timings.maxExec > loadMaxExecTime {
				t.Fatalf("纯执行耗时 %v 超过 %v 目标", timings.maxExec, loadMaxExecTime)
			}
			if timings.p95 > loadMaxP95 {
				t.Fatalf("端到端 P95 %v 超过 %v 目标", timings.p95, loadMaxP95)
			}
		})
	}
}

// avgOf 返回若干耗时的平均值（用于日志展示）。
func avgOf(values []time.Duration) time.Duration {
	if len(values) == 0 {
		return 0
	}
	var total time.Duration
	for _, value := range values {
		total += value
	}
	return total / time.Duration(len(values))
}
