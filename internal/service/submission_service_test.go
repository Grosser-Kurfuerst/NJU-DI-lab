package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
	"njudilab/internal/testutil"
)

// submissionEnv 组装提交、规则与实验服务，共用真实 PostgreSQL 16 schema。
type submissionEnv struct {
	db      *gorm.DB
	subs    *SubmissionService
	units   *TestUnitService
	exps    *ExperimentService
	store   *filestore.Store
	cipher  *crypto.Cipher
	envs    *EnvService
	ctx     context.Context
	groupID int64
	userID  int64
}

func newSubmissionEnv(t *testing.T) *submissionEnv {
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
	now := time.Now()
	user := model.User{
		StudentID: "1001", RealName: "张三", Username: "小张", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	group := model.LabGroup{GroupNo: 1, Name: "第一组", ExpectedWatermarks: []string{"wm-a"}}
	if err := db.Create(&group).Error; err != nil {
		t.Fatalf("创建小组失败: %v", err)
	}
	if err := db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("加入小组失败: %v", err)
	}
	envs := NewEnvService(db, cipher, nil, "")
	subs := NewSubmissionService(db, store, cipher, envs)
	return &submissionEnv{
		db: db, subs: subs, units: NewTestUnitService(db),
		exps:   NewExperimentService(db, store, subs, 1<<20, 2<<20),
		store:  store,
		cipher: cipher, envs: envs,
		ctx:     context.Background(),
		groupID: group.ID, userID: user.ID,
	}
}

func strPtr(v string) *string { return &v }

// seedStaticClickHouseEnv 为本组写入静态 ClickHouse 端点，供在线提交复核使用（可重复调用）。
func (e *submissionEnv) seedStaticClickHouseEnv(t *testing.T) {
	t.Helper()
	var existing int64
	if err := e.db.Model(&model.GroupEnvironment{}).Where("group_id = ?", e.groupID).
		Count(&existing).Error; err != nil {
		t.Fatalf("检查静态环境失败: %v", err)
	}
	if existing > 0 {
		return
	}
	host := model.LabHost{
		Name: "static-host", IP: "127.0.0.1", PublicIP: "127.0.0.1", DockerPort: 2376,
		Managed: false, MaxGroups: 10, CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
	}
	if err := e.db.Create(&host).Error; err != nil {
		t.Fatalf("创建静态宿主机失败: %v", err)
	}
	env := model.GroupEnvironment{
		GroupID: e.groupID, HostID: host.ID, BasePort: 20020, PortConfigVersion: 1,
		SSHUser: "student", PortMappings: []model.PortMapping{}, Status: model.EnvStaticOnly,
		StaticOverride: &model.StaticOverride{
			SSHHost: "127.0.0.1", SSHPort: 20022, SSHUser: "student",
			CHHTTPHost: "127.0.0.1", CHHTTPPort: 28123, CHTCPPort: 29000,
		},
	}
	if err := e.db.Create(&env).Error; err != nil {
		t.Fatalf("创建静态环境失败: %v", err)
	}
}

// upload 构造一份离线双模提交（水印 + 一个 CSV 槽位）。
func (e *submissionEnv) upload(t *testing.T) *SubmissionUpload {
	t.Helper()
	save := func(content, ext string) *filestore.Saved {
		saved, err := e.store.SaveTemp(strings.NewReader(content), 1<<20, ext, nil)
		if err != nil {
			t.Fatalf("写入临时文件失败: %v", err)
		}
		return saved
	}
	return &SubmissionUpload{
		UsedEvalMode: model.EvalModeOffline,
		Report:       save("%PDF-1.4\nreport", ".pdf"),
		ReportName:   "报告.pdf",
		Code:         save("PK\x03\x04code", ".zip"),
		CodeName:     "code.zip",
		Watermark:    save("wm-a\n", ".txt"),
		OfflineCSV: map[string]*filestore.Saved{
			"tables_summary": save("table_name,row_count\npri_cust_contact_info,5\n", ".csv"),
		},
		OfflineCSVName: map[string]string{"tables_summary": "tables_summary.csv"},
	}
}

func (e *submissionEnv) offlineExperiment(t *testing.T) *ExperimentDetailDTO {
	t.Helper()
	unit := e.units
	dto, err := unit.Create(e.ctx, TestUnitInput{Payload: rulePayload(20), Description: "典型作业"})
	if err != nil {
		t.Fatalf("创建规则失败: %v", err)
	}
	exp, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "作业三", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40,
	})
	if err != nil {
		t.Fatalf("创建实验失败: %v", err)
	}
	if err := e.units.BindExperiment(e.ctx, exp.ID, &dto.ID); err != nil {
		t.Fatalf("绑定规则失败: %v", err)
	}
	detail, err := e.exps.Get(e.ctx, exp.ID, true)
	if err != nil {
		t.Fatalf("读取实验失败: %v", err)
	}
	return detail
}

func TestSubmitOfflineCreatesFinalSubmission(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if dto.TestStatus != model.TestStatusNotTested || dto.RunSeq != 0 {
		t.Fatalf("新提交应为未评测状态: %+v", dto)
	}
	if !dto.IsFinal {
		t.Fatal("首次提交应成为正式版")
	}
	if dto.UsedEvalMode != model.EvalModeOffline {
		t.Fatalf("评测模式应记录为 OFFLINE，实际 %s", dto.UsedEvalMode)
	}
	if dto.ReportFilename != "报告.pdf" || dto.CodeFilename != "code.zip" || !dto.HasWatermark {
		t.Fatalf("文件元数据不正确: %+v", dto)
	}
	if dto.OfflineFiles["tables_summary"].Path == "" {
		t.Fatalf("离线 CSV 未落盘: %+v", dto.OfflineFiles)
	}

	// 文件确实落在 submissions/{exp}/{group}/{sub}/ 下且不可覆盖。
	for _, name := range []string{"report.pdf", "code.zip", "watermark.txt", "csv_tables_summary.csv"} {
		rel := "submissions/" + strconv.FormatInt(exp.ID, 10) + "/" + strconv.FormatInt(e.groupID, 10) +
			"/" + strconv.FormatInt(dto.ID, 10) + "/" + name
		f, _, err := e.store.Open(rel)
		if err != nil {
			t.Fatalf("提交文件 %s 缺失: %v", rel, err)
		}
		f.Close()
	}
	// 小组被自动锁定。
	var group model.LabGroup
	if err := e.db.First(&group, e.groupID).Error; err != nil {
		t.Fatal(err)
	}
	if !group.Locked {
		t.Fatal("提交后应自动锁组")
	}
	// 凭据密文为空（离线模式）。
	var stored model.Submission
	if err := e.db.First(&stored, dto.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.CHAuthParamsEnc != "" || stored.TestUnitID != nil || stored.WatermarkSnapshot != nil {
		t.Fatalf("离线提交不应带凭据或规则快照: %+v", stored)
	}
}

func TestSubmitOnlineEncryptsCredentials(t *testing.T) {
	e := newSubmissionEnv(t)
	e.seedStaticClickHouseEnv(t)
	exp := e.offlineExperiment(t)
	up := e.upload(t)
	up.UsedEvalMode = model.EvalModeOnline
	up.CHDatabase = "di_lab"
	up.CHUsername = "default"
	up.CHPassword = "secret"
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}

	dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err != nil {
		t.Fatalf("在线提交失败: %v", err)
	}
	var stored model.Submission
	if err := e.db.First(&stored, dto.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.CHAuthParamsEnc, "v1:") {
		t.Fatalf("凭据必须 AES-GCM 加密存储，实际 %q", stored.CHAuthParamsEnc)
	}
	if strings.Contains(stored.CHAuthParamsEnc, "secret") {
		t.Fatal("凭据密文中不得出现明文")
	}
}

func TestSubmitOnlineRequiresClickHouseEndpoint(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	up := e.upload(t)
	up.UsedEvalMode = model.EvalModeOnline
	up.CHDatabase = "di_lab"
	up.CHUsername = "default"
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}

	_, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if appErr := asAppError(t, err, response.CodeEnvNotReady); !strings.Contains(appErr.Message, "尚未开通") {
		t.Fatalf("无 ClickHouse 端点时应拒绝在线提交，实际 %q", appErr.Message)
	}
}

func TestSubmitPureManualExperimentNeedsOnlyReportAndCode(t *testing.T) {
	e := newSubmissionEnv(t)
	exp, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "纯人工", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 0, ManualMaxScore: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	up := e.upload(t)
	up.UsedEvalMode = ""
	up.Watermark = nil
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}
	dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err != nil {
		t.Fatalf("纯人工实验提交失败: %v", err)
	}
	if dto.UsedEvalMode != model.EvalModeOffline {
		t.Fatalf("纯人工提交应记为 OFFLINE，实际 %s", dto.UsedEvalMode)
	}
	if dto.HasWatermark {
		t.Fatal("纯人工提交不应有水印")
	}
}

func TestSubmitRejections(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	// 模式不允许。
	up := e.upload(t)
	up.UsedEvalMode = model.EvalModeOnline
	up.CHDatabase = "di_lab"
	up.CHUsername = "default"
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).Update("eval_mode", model.EvalModeOffline).Error; err != nil {
		t.Fatal(err)
	}
	_, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "仅支持离线") {
		t.Fatalf("应提示模式不允许，实际 %q", appErr.Message)
	}

	// 超期提交返回 40303。
	past := time.Now().Add(-time.Minute)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Updates(map[string]any{"eval_mode": model.EvalModeBoth, "deadline": past}).Error; err != nil {
		t.Fatal(err)
	}
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if appErr := asAppError(t, err, response.CodeDeadlineExceeded); !strings.Contains(appErr.Message, "截止") {
		t.Fatalf("超期应返回 40303，实际 %q", appErr.Message)
	}

	// 未绑定规则但有自动满分时拒绝提交。
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Updates(map[string]any{"deadline": nil, "test_unit_id": nil}).Error; err != nil {
		t.Fatal(err)
	}
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "尚未配置自动评测规则") {
		t.Fatalf("应拒绝草稿实验提交，实际 %q", appErr.Message)
	}
}

func TestSubmitRollbackCleansPublishedFiles(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	// 注入故障：锁组写入阶段失败，此时文件已发布、事务应回滚并清理目录。
	called := false
	err := e.db.Callback().Update().Before("gorm:update").Register("test:fail_group_lock", func(tx *gorm.DB) {
		if tx.Statement.Table == "lab_groups" {
			called = true
			_ = tx.AddError(errors.New("注入的锁组失败"))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = e.db.Callback().Update().Remove("test:fail_group_lock")
	}()

	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err == nil {
		t.Fatal("注入故障后提交应失败")
	}
	if !called {
		t.Fatal("故障未注入成功，测试无效")
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("事务失败后不应残留提交记录，实际 %d 条", count)
	}
	groupDir := filepath.Join(e.store.Root(), "submissions", strconv.FormatInt(exp.ID, 10),
		strconv.FormatInt(e.groupID, 10))
	if entries, err := os.ReadDir(groupDir); err == nil && len(entries) > 0 {
		t.Fatalf("事务失败后提交目录应被清理，实际残留 %d 个提交目录", len(entries))
	}
}

func TestRecomputeFinalSubmissionPrefersHighestValidScore(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	first, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatalf("首次提交失败: %v", err)
	}
	second, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatalf("第二次提交失败: %v", err)
	}

	// 两次都未评测：应选最新提交。
	finalID := func() int64 {
		t.Helper()
		var current model.Submission
		if err := e.db.Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
			exp.ID, e.groupID).First(&current).Error; err != nil {
			t.Fatalf("读取正式版失败: %v", err)
		}
		return current.ID
	}
	if got := finalID(); got != second.ID {
		t.Fatalf("全未测时应选最新提交 %d，实际 %d", second.ID, got)
	}

	// 给首版写入有效高分后重算：高分优先，即使它是旧版本。
	valid := 1
	if err := e.db.Model(&model.Submission{}).Where("id = ?", first.ID).Updates(map[string]any{
		"valid_run_seq": valid, "auto_score": 85.5, "valid_judged_at": time.Now(),
		"test_status": model.TestStatusPartialPassed,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Transaction(func(tx *gorm.DB) error {
		_, err := RecomputeFinalSubmissionTx(tx, exp.ID, e.groupID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := finalID(); got != first.ID {
		t.Fatalf("有效高分应胜出，期望 %d 实际 %d", first.ID, got)
	}

	// 助教手动指定后，重算不得覆盖。
	if err := e.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Submission{}).
			Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
			Update("is_final", false).Error; err != nil {
			return err
		}
		return tx.Model(&model.Submission{}).Where("id = ?", second.ID).
			Updates(map[string]any{"is_final": true, "final_manual_selected": true}).Error
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Transaction(func(tx *gorm.DB) error {
		_, err := RecomputeFinalSubmissionTx(tx, exp.ID, e.groupID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := finalID(); got != second.ID {
		t.Fatalf("手动指定版不应被覆盖，期望 %d 实际 %d", second.ID, got)
	}
}

func TestSubmissionFileAuthorization(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}

	// 本组成员可读报告与源码。
	if rel, name, err := e.subs.SubmissionFile(e.ctx, e.userID, false, dto.ID, "report"); err != nil || name != "报告.pdf" || rel == "" {
		t.Fatalf("本组成员应可读取报告: %v %q", err, name)
	}
	// 其他学生 403。
	other := model.User{
		StudentID: "1002", RealName: "李四", Username: "小李", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	_, _, err = e.subs.SubmissionFile(e.ctx, other.ID, false, dto.ID, "report")
	asAppError(t, err, response.CodeForbidden)
	// 助教可读。
	if _, _, err := e.subs.SubmissionFile(e.ctx, other.ID, true, dto.ID, "code"); err != nil {
		t.Fatalf("助教应可读取源码包: %v", err)
	}
	// 不存在的提交 404。
	asAppError(t, func() error {
		_, _, err := e.subs.SubmissionFile(e.ctx, e.userID, false, 999999, "report")
		return err
	}(), response.CodeNotFound)
}

func TestGroupSubmissionsReturnsHistory(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	first, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t)); err != nil {
		t.Fatal(err)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatalf("读取提交历史失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("应有 2 条提交，实际 %d", len(items))
	}
	if items[0].SubmitterName != "张三" || items[0].ID == first.ID {
		t.Fatalf("历史应按 id 倒序且带提交人信息: %+v", items[0])
	}
	if items[0].MyFinalScore != nil {
		t.Fatal("未批阅提交的个人最终成绩应为 null")
	}
	// 未分组学生返回空历史而非报错。
	lonely := model.User{
		StudentID: "1003", RealName: "王五", Username: "小王", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&lonely).Error; err != nil {
		t.Fatal(err)
	}
	empty, err := e.subs.GroupSubmissions(e.ctx, lonely.ID, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("未分组学生应返回空历史: %v %+v", err, empty)
	}
}

// TestGroupSubmissionsUsesReviewedFinalScore 验证个人最终成绩取自该实验当前正式已批阅版本。
func TestGroupSubmissionsUsesReviewedFinalScore(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	first, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t)); err != nil {
		t.Fatal(err)
	}

	// 把首版设为已批阅正式版并固化成员快照（模拟 M3-3 批阅结果）。
	graded := 24.0
	manual := 10.0
	reviewedAt := time.Now()
	if err := e.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Submission{}).
			Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
			Update("is_final", false).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Submission{}).Where("id = ?", first.ID).Updates(map[string]any{
			"is_final": true, "final_manual_selected": true, "reviewed_at": reviewedAt,
			"graded_auto_score": graded, "manual_score": manual, "bonus_score": 5.0,
		}).Error; err != nil {
			return err
		}
		snapshot, err := json.Marshal([]model.MemberSnapshot{{UserID: e.userID, Weight: 1, Offset: 0}})
		if err != nil {
			return err
		}
		return tx.Exec("UPDATE submissions SET member_snapshot = ?::jsonb WHERE id = ?",
			string(snapshot), first.ID).Error
	}); err != nil {
		t.Fatal(err)
	}

	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应有 2 条历史，实际 %d", len(items))
	}
	for _, item := range items {
		if item.MyFinalScore == nil {
			t.Fatalf("提交 %d 应带个人最终成绩", item.ID)
		}
		if *item.MyFinalScore != 39 {
			t.Fatalf("个人最终成绩应为 24+10+5=39，实际 %v", *item.MyFinalScore)
		}
	}
}

func TestFinalScoreForStudentFormula(t *testing.T) {
	reviewed := time.Now()
	graded := 60.0
	manual := 30.0
	sub := &model.Submission{
		ID: 101, AutoScore: 0, GradedAutoScore: &graded, ManualScore: &manual, BonusScore: 5,
		ReviewedAt: &reviewed,
		MemberSnapshot: []model.MemberSnapshot{
			{UserID: 1, Weight: 1, Offset: 0},
			{UserID: 2, Weight: 0.8, Offset: -2},
		},
	}
	cap := 90.0
	got, obj, err := finalScoreForStudent(sub, 1, nil, false, &cap)
	if err != nil || got == nil || *got != 90 || obj == nil || obj.Score != 60 || obj.SubmissionID != 101 {
		t.Fatalf("封顶后应得 90（来源自身 60），实际 %v/%v/%+v", got, err, obj)
	}
	got, _, err = finalScoreForStudent(sub, 2, nil, false, &cap)
	if err != nil || got == nil || *got != 70 {
		t.Fatalf("个人系数折算应得 70，实际 %v/%v", got, err)
	}
	if got, obj, err := finalScoreForStudent(sub, 3, nil, false, nil); err != nil || got != nil || obj != nil {
		t.Fatalf("不在快照中的成员应为 null，实际 %v/%v/%+v", got, err, obj)
	}
	if got, obj, err := finalScoreForStudent(&model.Submission{}, 1, nil, false, nil); err != nil || got != nil || obj != nil {
		t.Fatalf("未批阅应为 null，实际 %v/%v/%+v", got, err, obj)
	}

	// best == nil / best < graded / best == graded（含容差内抖动）/ best > graded / 纯人工忽略 best。
	lower := &objectiveScore{SubmissionID: 202, Score: 50}
	got, obj, err = finalScoreForStudent(sub, 1, lower, false, nil)
	if err != nil || got == nil || *got != 95 || obj == nil || obj.Score != 60 || obj.SubmissionID != 101 {
		t.Fatalf("best < graded 应保留批阅快照 60：%v/%v/%+v", got, err, obj)
	}
	equal := &objectiveScore{SubmissionID: 202, Score: 60}
	if _, obj, err = finalScoreForStudent(sub, 1, equal, false, nil); err != nil || obj == nil ||
		obj.Score != 60 || obj.SubmissionID != 101 {
		t.Fatalf("best == graded 来源应保留被批阅提交：%v/%+v", err, obj)
	}
	withinEpsilon := &objectiveScore{SubmissionID: 202, Score: 60 + judge.ScoreEpsilon/2}
	if _, obj, err = finalScoreForStudent(sub, 1, withinEpsilon, false, nil); err != nil || obj == nil ||
		obj.Score != 60 || obj.SubmissionID != 101 {
		t.Fatalf("容差内抖动不应漂移来源：%v/%+v", err, obj)
	}
	higher := &objectiveScore{SubmissionID: 202, Score: 80}
	got, obj, err = finalScoreForStudent(sub, 1, higher, false, nil)
	if err != nil || got == nil || *got != 115 || obj == nil || obj.Score != 80 || obj.SubmissionID != 202 {
		t.Fatalf("best > graded 应采用 80 与来源 202：%v/%v/%+v", got, err, obj)
	}
	got, obj, err = finalScoreForStudent(sub, 1, higher, true, nil)
	if err != nil || got == nil || *got != 95 || obj == nil || obj.Score != 60 || obj.SubmissionID != 101 {
		t.Fatalf("纯人工实验应忽略更高 best：%v/%v/%+v", got, err, obj)
	}

	// 已批阅但缺少固化字段必须显式报错，绝不回退实时分或默认 0 分。
	missingGraded := &model.Submission{
		ID: 102, AutoScore: 88, ManualScore: &manual, ReviewedAt: &reviewed,
		MemberSnapshot: []model.MemberSnapshot{{UserID: 1, Weight: 1, Offset: 0}},
	}
	if _, _, err := finalScoreForStudent(missingGraded, 1, higher, false, nil); err == nil {
		t.Fatal("缺少固化客观分应返回数据异常")
	}
	missingManual := &model.Submission{
		ID: 103, AutoScore: 88, GradedAutoScore: &graded, ReviewedAt: &reviewed,
		MemberSnapshot: []model.MemberSnapshot{{UserID: 1, Weight: 1, Offset: 0}},
	}
	if _, _, err := finalScoreForStudent(missingManual, 1, nil, false, nil); err == nil {
		t.Fatal("缺少人工分应返回数据异常")
	}
	// 固化客观分为 0 时应正常计算。
	zero := 0.0
	zeroSub := &model.Submission{
		ID: 104, AutoScore: 88, GradedAutoScore: &zero, ManualScore: &manual, BonusScore: 0,
		ReviewedAt:     &reviewed,
		MemberSnapshot: []model.MemberSnapshot{{UserID: 1, Weight: 1, Offset: 0}},
	}
	got, obj, err = finalScoreForStudent(zeroSub, 1, nil, false, nil)
	if err != nil || got == nil || *got != 30 || obj == nil || obj.Score != 0 || obj.SubmissionID != 104 {
		t.Fatalf("固化 0 分应得 30，实际 %v/%v/%+v", got, err, obj)
	}
}

// TestConcurrentSubmissionsKeepSingleFinal 并发提交必须始终保持唯一正式版且不互相阻塞失败。
func TestConcurrentSubmissionsKeepSingleFinal(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	const workers = 4
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, e.upload(t))
			errCh <- err
		}()
	}
	for i := 0; i < workers; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("并发提交失败: %v", err)
		}
	}

	var total, finals int64
	if err := e.db.Model(&model.Submission{}).Where("experiment_id = ?", exp.ID).Count(&total).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
		Count(&finals).Error; err != nil {
		t.Fatal(err)
	}
	if total != workers {
		t.Fatalf("应写入 %d 条提交，实际 %d", workers, total)
	}
	if finals != 1 {
		t.Fatalf("同一小组同一实验必须只有 1 条正式版，实际 %d", finals)
	}
}

// TestSubmitFailsBeforeWriteWhenResponseDataQueryFails 验证响应所需数据在任何写入前读取：
// 提交人信息查询失败时不得留下提交记录、正式文件或小组锁定。
func TestSubmitFailsBeforeWriteWhenResponseDataQueryFails(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	// 注入故障：事务提交后不存在响应构造查询，这里验证其唯一前置读取（提交人姓名）失败即整体失败。
	err := e.db.Callback().Query().Before("gorm:query").Register("test:fail_user_query", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(errors.New("注入的提交人查询失败"))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = e.db.Callback().Query().Remove("test:fail_user_query")
	}()

	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err == nil {
		t.Fatal("注入故障后提交应失败")
	}
	if got := e.countSubmissions(t, e.groupID); got != 0 {
		t.Fatalf("响应数据读取失败不得残留提交记录，实际 %d", got)
	}
	e.assertNoTempFiles(t)
	var group model.LabGroup
	if err := e.db.First(&group, e.groupID).Error; err != nil {
		t.Fatal(err)
	}
	if group.Locked {
		t.Fatal("响应数据读取失败不得锁定小组")
	}
}

// signalOnExperimentLock 注册一次性探针：Submit 发出 experiments ... FOR UPDATE 查询时关闭信号，
// 用于确定性确认「事务外校验已完成、事务已进入实验行锁等待」，避免依赖 sleep 猜测进度。
func (e *submissionEnv) signalOnExperimentLock(t *testing.T) (wait func(), cleanup func()) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	err := e.db.Callback().Query().Before("gorm:query").Register("test:experiment_lock_probe",
		func(tx *gorm.DB) {
			// 事务内的第一条 experiments 查询即加锁读取（事务外读取走连接池，不是 *sql.Tx）。
			if tx.Statement.Table != "experiments" {
				return
			}
			if _, inTx := tx.Statement.ConnPool.(*sql.Tx); !inTx {
				return
			}
			once.Do(func() { close(done) })
		})
	if err != nil {
		t.Fatalf("注册实验行锁探针失败: %v", err)
	}
	return func() {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("提交未进入实验行锁等待阶段")
			}
		}, func() {
			_ = e.db.Callback().Query().Remove("test:experiment_lock_probe")
		}
}

// TestSubmitDoesNotReparseFilesWhileHoldingLocks 验证取得实验行锁后不再解析离线 CSV：
// 等待锁期间把真实参与提交的 CSV 改成非法内容，提交仍按事务外解析结果成功并落盘。
func TestSubmitDoesNotReparseFilesWhileHoldingLocks(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	holdTx, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	txCtx, err := holdTx.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = txCtx.Rollback()
	}()
	if _, err := txCtx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
		t.Fatalf("持有实验行锁失败: %v", err)
	}

	// 真实离线提交：CSV 参与校验与落盘。
	up := e.upload(t)
	csvPath := up.OfflineCSV["tables_summary"].TempPath
	if csvPath == "" {
		t.Fatal("离线提交缺少 CSV 临时文件")
	}
	wait, cleanup := e.signalOnExperimentLock(t)
	defer cleanup()

	result := make(chan error, 1)
	go func() {
		_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
		result <- err
	}()

	// 探针触发即代表事务外 CSV 校验已经完成且已进入行锁等待。
	wait()
	// 破坏临时 CSV（NUL 字节 + 非法 UTF-8）：若持锁阶段重新解析/校验必然失败。
	if err := os.WriteFile(csvPath, []byte{0x00, 0xff, 0xfe}, 0o600); err != nil {
		t.Fatalf("破坏临时 CSV 失败: %v", err)
	}
	if _, err := txCtx.Exec("COMMIT"); err != nil {
		t.Fatalf("释放实验行锁失败: %v", err)
	}

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("持锁阶段不应重新解析文件: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("提交在锁释放后未返回")
	}

	var stored model.Submission
	if err := e.db.Where("experiment_id = ? AND group_id = ?", exp.ID, e.groupID).First(&stored).Error; err != nil {
		t.Fatalf("离线提交应成功落库: %v", err)
	}
	published := stored.OfflineFiles["tables_summary"]
	if published.Path == "" {
		t.Fatalf("离线 CSV 应随提交发布: %+v", stored.OfflineFiles)
	}
	if _, _, err := e.store.Open(published.Path); err != nil {
		t.Fatalf("发布的 CSV 文件应存在: %v", err)
	}
	e.assertNoTempFiles(t)
}

// TestSubmitRevalidatesLatestRulesWithoutReparsing 验证取得实验行锁后按最新规则复核：
// 等待锁期间规则新增必选列（已提交入库），提交必须按最新规则拒绝且不重新解析文件。
func TestSubmitRevalidatesLatestRulesWithoutReparsing(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	unitID := *mustExperimentTestUnitID(t, e, exp.ID)

	holdTx, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	txCtx, err := holdTx.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = txCtx.Rollback()
	}()
	if _, err := txCtx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
		t.Fatalf("持有实验行锁失败: %v", err)
	}

	up := e.upload(t)
	result := make(chan error, 1)
	wait, cleanup := e.signalOnExperimentLock(t)
	defer cleanup()
	go func() {
		_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
		result <- err
	}()
	// 探针触发即代表事务已进入实验行锁等待，此刻提交尚未读取最新规则。
	wait()

	// 模拟规则更新在提交取得实验行锁之前完成提交（绕过会争用实验锁的服务层校验）。
	updated := rulePayload(20)
	updated.OfflineSlotsAndRules.Slots[0].Columns = append(updated.OfflineSlotsAndRules.Slots[0].Columns,
		judge.OfflineColumn{Name: "extra_required", Type: "TEXT", Required: true})
	body, err := json.Marshal(updated.OfflineSlotsAndRules)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec("UPDATE test_units SET offline_slots_and_rules = ?::jsonb, version = version + 1 WHERE id = ?",
		string(body), unitID).Error; err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	if _, err := txCtx.Exec("COMMIT"); err != nil {
		t.Fatalf("释放实验行锁失败: %v", err)
	}

	select {
	case err := <-result:
		appErr := asAppError(t, err, response.CodeBadRequest)
		if !strings.Contains(appErr.Message, "缺少必选列") {
			t.Fatalf("应按最新规则拒绝，实际 %q", appErr.Message)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("提交在锁释放后未返回")
	}
	if got := e.countSubmissions(t, e.groupID); got != 0 {
		t.Fatalf("规则复核失败不得写入提交，实际 %d", got)
	}
	e.assertNoTempFiles(t)
}

// mustExperimentTestUnitID 返回实验绑定的规则单元 ID。
func mustExperimentTestUnitID(t *testing.T, e *submissionEnv, experimentID int64) *int64 {
	t.Helper()
	var row struct {
		TestUnitID *int64
	}
	if err := e.db.Model(&model.Experiment{}).Select("test_unit_id").
		Where("id = ?", experimentID).Take(&row).Error; err != nil {
		t.Fatalf("读取实验规则绑定失败: %v", err)
	}
	if row.TestUnitID == nil {
		t.Fatal("实验未绑定规则")
	}
	return row.TestUnitID
}

// TestGroupSubmissionsExposesCorruptedReviewedScore 验证已批阅但缺固化字段的数据异常会向上暴露，
// 不会静默回退实时分或被当作 0 分。
func TestGroupSubmissionsExposesCorruptedReviewedScore(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	created, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	reviewedAt := time.Now()
	if err := e.db.Model(&model.Submission{}).Where("id = ?", created.ID).Updates(map[string]any{
		"reviewed_at": reviewedAt, "manual_score": 10.0, "is_final": true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	snapshot, err := json.Marshal([]model.MemberSnapshot{{UserID: e.userID, Weight: 1, Offset: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec("UPDATE submissions SET member_snapshot = ?::jsonb WHERE id = ?",
		string(snapshot), created.ID).Error; err != nil {
		t.Fatal(err)
	}

	_, err = e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err == nil {
		t.Fatal("缺少固化客观分时应返回数据异常")
	}
	if !strings.Contains(err.Error(), "graded_auto_score") {
		t.Fatalf("错误信息应指明缺失字段，实际 %q", err.Error())
	}
}

// markReviewedFinal 把指定提交固化为已批阅正式版（模拟 M3-3 批阅结果）。
func (e *submissionEnv) markReviewedFinal(t *testing.T, submissionID int64, graded, manual, bonus float64) {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, submissionID).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	snapshot, err := json.Marshal([]model.MemberSnapshot{
		{UserID: sub.SubmitterID, Weight: 1, Offset: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = e.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Submission{}).
			Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", sub.ExperimentID, sub.GroupID).
			Update("is_final", false).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Submission{}).Where("id = ?", submissionID).Updates(map[string]any{
			"is_final": true, "final_manual_selected": true, "reviewed_at": time.Now(),
			"graded_auto_score": graded, "manual_score": manual, "bonus_score": bonus,
		}).Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE submissions SET member_snapshot = ?::jsonb WHERE id = ?",
			string(snapshot), submissionID).Error
	})
	if err != nil {
		t.Fatalf("固化为已批阅正式版失败: %v", err)
	}
}

// TestFinalScoresConsistentAcrossSubmitResponseAndHistory 验证提交响应与提交历史使用同一成绩口径，
// 且多实验之间不会串用封顶值。
func TestFinalScoresConsistentAcrossSubmitResponseAndHistory(t *testing.T) {
	e := newSubmissionEnv(t)
	expA := e.offlineExperiment(t)
	capA := 90.0
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", expA.ID).
		Update("score_cap", capA).Error; err != nil {
		t.Fatal(err)
	}
	unitID := *mustExperimentTestUnitID(t, e, expA.ID)
	capB := 50.0
	expB, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "作业四", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40, ScoreCap: &capB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.units.BindExperiment(e.ctx, expB.ID, &unitID); err != nil {
		t.Fatal(err)
	}

	firstA, err := e.subs.Submit(e.ctx, e.userID, expA.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	firstB, err := e.subs.Submit(e.ctx, e.userID, expB.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	// 两个实验的固化原始分相同（60+40=100），封顶不同：A 得 90，B 得 50。
	e.markReviewedFinal(t, firstA.ID, 60, 40, 0)
	e.markReviewedFinal(t, firstB.ID, 60, 40, 0)

	secondA, err := e.subs.Submit(e.ctx, e.userID, expA.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	if secondA.IsFinal {
		t.Fatal("已批阅正式版受保护，新提交不应成为正式版")
	}
	if secondA.MyFinalScore == nil || *secondA.MyFinalScore != 90 {
		t.Fatalf("提交响应个人成绩应取已批阅版本并按 A 封顶 90，实际 %v", secondA.MyFinalScore)
	}

	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("应有 3 条历史，实际 %d", len(items))
	}
	for _, item := range items {
		want := 90.0
		if item.ExperimentID == expB.ID {
			want = 50.0
		}
		if item.MyFinalScore == nil || *item.MyFinalScore != want {
			t.Fatalf("实验 %d 提交 %d 的个人成绩应为 %v，实际 %v",
				item.ExperimentID, item.ID, want, item.MyFinalScore)
		}
	}
}

// TestFinalScoreFollowsReviewedSnapshotAfterGroupMove 验证批阅后调组仍按原组快照归属成绩。
func TestFinalScoreFollowsReviewedSnapshotAfterGroupMove(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	first, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	e.markReviewedFinal(t, first.ID, 24, 10, 0) // 34 分

	newGroupID := e.moveMemberToNewGroup(t, e.userID)
	moved, err := e.subs.Submit(e.ctx, e.userID, exp.ID, newGroupID, e.upload(t))
	if err != nil {
		t.Fatalf("调组后提交失败: %v", err)
	}
	if moved.MyFinalScore == nil || *moved.MyFinalScore != 34 {
		t.Fatalf("调组后提交响应应沿用原组已批阅快照 34，实际 %v", moved.MyFinalScore)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 34 {
		t.Fatalf("新组历史也应显示原组快照成绩 34: %+v", items)
	}
}

// TestSubmitRollsBackWhenFinalScoreQueryFails 验证成绩查询失败时整个提交事务回滚。
func TestSubmitRollsBackWhenFinalScoreQueryFails(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	first, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	e.markReviewedFinal(t, first.ID, 20, 10, 0)

	// 注入故障：仅让事务内的「批量已批阅正式版」查询失败（历史查询在事务外不受影响）。
	if err := e.db.Callback().Query().Before("gorm:query").Register("test:fail_final_score",
		func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]model.Submission); !ok {
				return
			}
			if _, inTx := tx.Statement.ConnPool.(*sql.Tx); !inTx {
				return
			}
			_ = tx.AddError(errors.New("注入的成绩查询失败"))
		}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = e.db.Callback().Query().Remove("test:fail_final_score")
	}()

	if _, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t)); err == nil {
		t.Fatal("成绩查询失败时提交应失败")
	}
	if got := e.countSubmissions(t, e.groupID); got != 1 {
		t.Fatalf("成绩查询失败应整体回滚，仅保留历史提交，实际 %d", got)
	}
	e.assertNoTempFiles(t)
}

// setSubmissionScoreState 直接写入提交的实时评测状态，用于构造最高有效客观分、截止边界与存量历史场景。
func (e *submissionEnv) setSubmissionScoreState(t *testing.T, id int64,
	autoScore float64, runSeq int, validJudgedAt *time.Time, createdAt time.Time) {
	t.Helper()
	var judged any
	if validJudgedAt != nil {
		judged = *validJudgedAt
	}
	if err := e.db.Exec(`UPDATE submissions
		SET auto_score = ?, test_status = 'PASSED', run_seq = ?, valid_run_seq = ?,
		    valid_judged_at = ?, created_at = ?
		WHERE id = ?`, autoScore, runSeq, runSeq, judged, createdAt, id).Error; err != nil {
		t.Fatalf("写入提交评测状态失败: %v", err)
	}
}

// loadGroupSubmissions 直接读取某实验某小组的全部提交，供 SQL 与内存选优对比。
func (e *submissionEnv) loadGroupSubmissions(t *testing.T, experimentID, groupID int64) []model.Submission {
	t.Helper()
	var submissions []model.Submission
	if err := e.db.Where("experiment_id = ? AND group_id = ?", experimentID, groupID).
		Order("id ASC").Find(&submissions).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	return submissions
}

// TestBestObjectiveCutoffAndOrdering 验证最高有效客观分的排序规则、截止边界与纯人工排除，
// 且 SQL 批量查询与内存选优 pickBestObjective 返回完全相同的候选。
func TestBestObjectiveCutoffAndOrdering(t *testing.T) {
	e := newSubmissionEnv(t)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
	t0 := base.Add(-10 * time.Minute)
	t1 := base

	// 同分排序：valid_judged_at 非空优于空值、较新者优先、仍相同取较大提交 ID。
	tieExp := e.offlineExperiment(t)
	tieSub := func(score float64, judgedAt *time.Time) int64 {
		dto, err := e.subs.Submit(e.ctx, e.userID, tieExp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatalf("提交失败: %v", err)
		}
		e.setSubmissionScoreState(t, dto.ID, score, 1, judgedAt, base)
		return dto.ID
	}
	_ = tieSub(30, &t0)
	_ = tieSub(60, nil)
	_ = tieSub(60, &t0)
	_ = tieSub(60, &t1)
	winner := tieSub(60, &t1)
	_ = tieSub(60, nil)

	loaded := e.loadGroupSubmissions(t, tieExp.ID, e.groupID)
	picked := pickBestObjective(loaded, nil)
	if picked == nil || picked.SubmissionID != winner || picked.Score != 60 {
		t.Fatalf("内存选优应取最新时间且 ID 更大的 %d，实际 %+v", winner, picked)
	}
	scores, err := bestObjectiveScoresTx(e.db, []int64{tieExp.ID},
		map[int64]experimentScoringMeta{tieExp.ID: {}})
	if err != nil {
		t.Fatalf("查询最高客观分失败: %v", err)
	}
	got, ok := scores[groupExpKey{ExperimentID: tieExp.ID, GroupID: e.groupID}]
	if !ok || got.SubmissionID != winner || got.Score != 60 {
		t.Fatalf("SQL 选优应与内存一致取 %d，实际 %+v/%v", winner, got, ok)
	}
	// 纯人工实验不参与取最高：SQL 不返回该实验条目。
	pureScores, err := bestObjectiveScoresTx(e.db, []int64{tieExp.ID},
		map[int64]experimentScoringMeta{tieExp.ID: {PureManual: true}})
	if err != nil || len(pureScores) != 0 {
		t.Fatalf("纯人工实验不应查询组最高客观分: %v %+v", err, pureScores)
	}

	// 截止边界：created_at == deadline 排除；截止前提交即使截止后完成评测仍纳入；deadline 为空不限制。
	cutExp := e.offlineExperiment(t)
	deadline := base.Add(10 * time.Minute)
	cutSub := func(score float64, judgedAt time.Time, createdAt time.Time) int64 {
		dto, err := e.subs.Submit(e.ctx, e.userID, cutExp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatalf("提交失败: %v", err)
		}
		e.setSubmissionScoreState(t, dto.ID, score, 1, &judgedAt, createdAt)
		return dto.ID
	}
	atDeadline := cutSub(90, t0, deadline)
	judgedAfterDeadline := cutSub(60, base.Add(20*time.Minute), base)
	_ = cutSub(40, t1, base.Add(-5*time.Minute))
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", cutExp.ID).
		Update("deadline", deadline).Error; err != nil {
		t.Fatal(err)
	}
	checkCut := func(expectDeadline *time.Time, want int64) {
		t.Helper()
		loaded := e.loadGroupSubmissions(t, cutExp.ID, e.groupID)
		if picked := pickBestObjective(loaded, expectDeadline); picked == nil || picked.SubmissionID != want {
			t.Fatalf("内存选优应为 %d，实际 %+v", want, picked)
		}
		scores, err := bestObjectiveScoresTx(e.db, []int64{cutExp.ID},
			map[int64]experimentScoringMeta{cutExp.ID: {}})
		if err != nil {
			t.Fatalf("查询最高客观分失败: %v", err)
		}
		got, ok := scores[groupExpKey{ExperimentID: cutExp.ID, GroupID: e.groupID}]
		if !ok || got.SubmissionID != want {
			t.Fatalf("SQL 选优应为 %d，实际 %+v/%v", want, got, ok)
		}
	}
	checkCut(&deadline, judgedAfterDeadline)
	// deadline 为空：created_at == deadline 的候选重新纳入并因 90 分胜出。
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", cutExp.ID).
		Update("deadline", nil).Error; err != nil {
		t.Fatal(err)
	}
	checkCut(nil, atDeadline)
}

// TestStudentQueriesUseSingleRepeatableReadSnapshot 验证 MyGrades 与 GroupSubmissions 的只读
// REPEATABLE READ 事务：首条查询后由另一连接提交提分/降分，同一次响应内部不混用不同时间点的成绩。
func TestStudentQueriesUseSingleRepeatableReadSnapshot(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	sub, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	e.setSubmissionScoreState(t, sub.ID, 30, 1, &now, now)
	e.markReviewedFinal(t, sub.ID, 20, 10, 0) // 快照 30+10=40

	var fired atomic.Bool
	cbName := "test:separate_scoring_snapshot"
	if err := e.db.Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table != "submissions" || !fired.CompareAndSwap(false, true) {
			return
		}
		// 在只读事务完成首条查询后、后续查询前，由另一连接提交分数变更。
		if err := e.db.Session(&gorm.Session{NewDB: true}).
			Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", sub.ID).Error; err != nil {
			t.Errorf("并发更新 auto_score 失败: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = e.db.Callback().Query().Remove(cbName)
	}()

	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatalf("读取个人成绩失败: %v", err)
	}
	if !fired.Load() {
		t.Fatal("未触发并发更新")
	}
	if len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != 40 ||
		grades[0].AutoScore == nil || *grades[0].AutoScore != 30 {
		t.Fatalf("MyGrades 单次响应应来自同一快照（30+10=40），实际 %+v", grades)
	}
	grades, err = e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != 70 ||
		grades[0].AutoScore == nil || *grades[0].AutoScore != 60 {
		t.Fatalf("新请求应读取最新成绩 70，实际 %v %+v", err, grades)
	}

	// GroupSubmissions：历史查询后发生并发提分，同一次响应仍应保持旧快照（40）。
	if err := e.db.Exec("UPDATE submissions SET auto_score = 30 WHERE id = ?", sub.ID).Error; err != nil {
		t.Fatal(err)
	}
	fired.Store(false)
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatalf("读取提交历史失败: %v", err)
	}
	if !fired.Load() {
		t.Fatal("未触发并发更新")
	}
	if len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 40 ||
		items[0].AutoScore != 30 {
		t.Fatalf("GroupSubmissions 单次响应应保持旧快照 40 与自身实时分 30，实际 %+v", items)
	}
	items, err = e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 70 {
		t.Fatalf("新请求应读取最新成绩 70，实际 %v %+v", err, items)
	}
}
