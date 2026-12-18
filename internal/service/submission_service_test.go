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

// saveUploadFile 直接写入临时上传文件（测试可自定义大小上限）。
func (e *submissionEnv) saveUploadFile(t *testing.T, content, ext string, maxBytes int64) *filestore.Saved {
	t.Helper()
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	saved, err := e.store.SaveTemp(strings.NewReader(content), maxBytes, ext, nil)
	if err != nil {
		t.Fatalf("写入临时文件失败: %v", err)
	}
	return saved
}

// incrementalUpload 构造一份仅含基准 ID 与空离线 CSV 映射的增量上传请求。
func (e *submissionEnv) incrementalUpload(baseID int64) *SubmissionUpload {
	return &SubmissionUpload{
		BaseSubmissionID: &baseID,
		OfflineCSV:       map[string]*filestore.Saved{},
		OfflineCSVName:   map[string]string{},
	}
}

// attachReport 为上传请求附加一份新的实验报告 PDF。
func (e *submissionEnv) attachReport(t *testing.T, up *SubmissionUpload, content, name string) {
	t.Helper()
	up.Report = e.saveUploadFile(t, content, ".pdf", MaxSubmissionReportBytes)
	up.ReportName = name
}

// attachCode 为上传请求附加一份新的源码包。
func (e *submissionEnv) attachCode(t *testing.T, up *SubmissionUpload, content, name, ext string) {
	t.Helper()
	up.Code = e.saveUploadFile(t, content, ext, MaxSubmissionCodeBytes)
	up.CodeName = name
}

// setOfflineCSV 替换上传请求中的指定离线槽位文件。
func (e *submissionEnv) setOfflineCSV(t *testing.T, up *SubmissionUpload, slotKey, content, filename string) {
	t.Helper()
	if up.OfflineCSV == nil {
		up.OfflineCSV = map[string]*filestore.Saved{}
	}
	if up.OfflineCSVName == nil {
		up.OfflineCSVName = map[string]string{}
	}
	if prev := up.OfflineCSV[slotKey]; prev != nil {
		e.store.RemoveTemp(prev.TempPath)
	}
	up.OfflineCSV[slotKey] = e.saveUploadFile(t, content, ".csv", MaxOfflineCSVTotalBytes)
	up.OfflineCSVName[slotKey] = filename
}

// customExperiment 创建自定义规则单元并绑定到新的双模实验。
func (e *submissionEnv) customExperiment(t *testing.T, payload judge.TestUnitPayload,
	autoMaxScore float64) *ExperimentDetailDTO {
	t.Helper()
	unit, err := e.units.Create(e.ctx, TestUnitInput{Payload: payload, Description: "自定义规则"})
	if err != nil {
		t.Fatalf("创建自定义规则失败: %v", err)
	}
	exp, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "自定义实验", EvalMode: model.EvalModeBoth,
		AutoMaxScore: autoMaxScore, ManualMaxScore: 40,
	})
	if err != nil {
		t.Fatalf("创建自定义实验失败: %v", err)
	}
	if err := e.units.BindExperiment(e.ctx, exp.ID, &unit.ID); err != nil {
		t.Fatalf("绑定自定义规则失败: %v", err)
	}
	detail, err := e.exps.Get(e.ctx, exp.ID, true)
	if err != nil {
		t.Fatalf("读取自定义实验失败: %v", err)
	}
	return detail
}

// markSubmissionJudged 直接写入一次有效评测终态（含规则绑定与水印快照），供继承测试构造基准。
func (e *submissionEnv) markSubmissionJudged(t *testing.T, submissionID int64, status string,
	score float64, results []judge.CheckResultItem) {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, submissionID).Error; err != nil {
		t.Fatalf("读取基准提交失败: %v", err)
	}
	var exp model.Experiment
	if err := e.db.First(&exp, sub.ExperimentID).Error; err != nil {
		t.Fatalf("读取实验失败: %v", err)
	}
	if exp.TestUnitID == nil {
		t.Fatal("实验未绑定规则")
	}
	var unit model.TestUnit
	if err := e.db.First(&unit, *exp.TestUnitID).Error; err != nil {
		t.Fatalf("读取规则失败: %v", err)
	}
	var group model.LabGroup
	if err := e.db.First(&group, sub.GroupID).Error; err != nil {
		t.Fatalf("读取小组失败: %v", err)
	}
	marks := group.ExpectedWatermarks
	if marks == nil {
		marks = []string{}
	}
	marksJSON, err := json.Marshal(marks)
	if err != nil {
		t.Fatal(err)
	}
	if results == nil {
		results = []judge.CheckResultItem{{
			CheckID: "synthetic_check", Title: "模拟检查项", Score: 30,
			Awarded: score, Status: judge.StatusPass,
		}}
	}
	resJSON, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := e.db.Exec(`UPDATE submissions
		SET test_status = ?, auto_score = ?, validation_results = ?::jsonb,
		    run_seq = 1, valid_run_seq = 1, judged_at = ?, valid_judged_at = ?,
		    test_unit_id = ?, test_unit_version = ?, watermark_snapshot = ?::jsonb,
		    last_error = ''
		WHERE id = ?`, status, score, string(resJSON), now, now, unit.ID, unit.Version,
		string(marksJSON), submissionID).Error; err != nil {
		t.Fatalf("写入评测终态失败: %v", err)
	}
}

// reloadSubmission 读取最新提交行。
func (e *submissionEnv) reloadSubmission(t *testing.T, id int64) model.Submission {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, id).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	return sub
}

// TestIncrementalSubmitInheritsAcrossStatusesAndFileKinds 验证仅替换报告/源码/两者时，
// 对 PASSED/PARTIAL_PASSED/FAILED（含有效 0 分）基准继承全部有效评测字段与本版独立批阅零值。
func TestIncrementalSubmitInheritsAcrossStatusesAndFileKinds(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		score      float64
		kind       string
		wantChange []string
	}{
		{"仅报告-PASSED", model.TestStatusPassed, 30, "report", []string{"report"}},
		{"仅源码-PARTIAL_PASSED", model.TestStatusPartialPassed, 20, "code", []string{"code"}},
		{"报告与源码-FAILED", model.TestStatusFailed, 10, "both", []string{"report", "code"}},
		{"有效零分-FAILED", model.TestStatusFailed, 0, "report", []string{"report"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newSubmissionEnv(t)
			exp := e.offlineExperiment(t)
			base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
			if err != nil {
				t.Fatalf("基准提交失败: %v", err)
			}
			results := []judge.CheckResultItem{{
				CheckID: "only_check", Title: "唯一检查项", Score: 30,
				Awarded: tc.score, Status: judge.StatusPass, Message: "模拟结果",
			}}
			e.markSubmissionJudged(t, base.ID, tc.status, tc.score, results)
			baseRow := e.reloadSubmission(t, base.ID)

			up := e.incrementalUpload(base.ID)
			switch tc.kind {
			case "report":
				e.attachReport(t, up, "%PDF-1.5\nnew report", "修订报告.pdf")
			case "code":
				e.attachCode(t, up, "PK\x03\x04new-code", "new-code.zip", ".zip")
			case "both":
				e.attachReport(t, up, "%PDF-1.5\nnew report", "修订报告.pdf")
				e.attachCode(t, up, "PK\x03\x04new-code", "new-code.zip", ".zip")
			}
			dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
			if err != nil {
				t.Fatalf("增量提交失败: %v", err)
			}
			if dto.BaseSubmissionID == nil || *dto.BaseSubmissionID != base.ID {
				t.Fatalf("base_submission_id 应为 %d，实际 %v", base.ID, dto.BaseSubmissionID)
			}
			if len(dto.ChangedFields) != len(tc.wantChange) {
				t.Fatalf("changed_fields 期望 %v，实际 %v", tc.wantChange, dto.ChangedFields)
			}
			for i, want := range tc.wantChange {
				if dto.ChangedFields[i] != want {
					t.Fatalf("changed_fields 期望 %v，实际 %v", tc.wantChange, dto.ChangedFields)
				}
			}
			if dto.RunSeq != 1 || dto.ValidRunSeq == nil || *dto.ValidRunSeq != 1 {
				t.Fatalf("继承版本应为 run_seq=1/valid_run_seq=1，实际 %d/%v", dto.RunSeq, dto.ValidRunSeq)
			}
			if dto.TestStatus != tc.status || dto.AutoScore != tc.score {
				t.Fatalf("应继承终态与客观分 %s/%.0f，实际 %s/%.0f", tc.status, tc.score, dto.TestStatus, dto.AutoScore)
			}
			if dto.ScoreInheritedFromID == nil || *dto.ScoreInheritedFromID != base.ID {
				t.Fatalf("score_inherited_from_id 应指向基准 %d，实际 %v", base.ID, dto.ScoreInheritedFromID)
			}
			if len(dto.ValidationResults) != 1 || dto.ValidationResults[0].CheckID != "only_check" ||
				dto.ValidationResults[0].Awarded != tc.score {
				t.Fatalf("应继承完整评测明细，实际 %+v", dto.ValidationResults)
			}
			if !dto.IsFinal {
				t.Fatal("无受保护正式版且基准为原候选时，新版本应凭更大 ID 自动成为正式版")
			}
			if baseAfter := e.reloadSubmission(t, base.ID); baseAfter.IsFinal {
				t.Fatal("原基准提交不应继续为正式版")
			}

			stored := e.reloadSubmission(t, dto.ID)
			if stored.JudgedAt == nil || baseRow.JudgedAt == nil || !stored.JudgedAt.Equal(*baseRow.JudgedAt) {
				t.Fatalf("应继承 judged_at: got=%v want=%v", stored.JudgedAt, baseRow.JudgedAt)
			}
			if stored.ValidJudgedAt == nil || baseRow.ValidJudgedAt == nil ||
				!stored.ValidJudgedAt.Equal(*baseRow.ValidJudgedAt) {
				t.Fatalf("应继承 valid_judged_at: got=%v want=%v", stored.ValidJudgedAt, baseRow.ValidJudgedAt)
			}
			if stored.QueuedAt != nil || stored.StartedAt != nil || stored.LastError != "" {
				t.Fatalf("继承版本不应带入排队/开始时间或错误信息: %+v", stored)
			}
			if stored.TestUnitID == nil || baseRow.TestUnitID == nil || *stored.TestUnitID != *baseRow.TestUnitID ||
				stored.TestUnitVersion == nil || *stored.TestUnitVersion != *baseRow.TestUnitVersion ||
				len(stored.WatermarkSnapshot) != len(baseRow.WatermarkSnapshot) {
				t.Fatal("应继承基准的规则版本与水印快照")
			}
			// 所有批阅字段必须保持零值，绝不继承基准。
			if stored.GradedAutoScore != nil || stored.GradedRunSeq != nil || stored.GradedResults != nil ||
				stored.ManualScore != nil || stored.BonusScore != 0 || stored.ReviewComment != "" ||
				stored.ReviewerID != nil || stored.ReviewedAt != nil || len(stored.MemberSnapshot) != 0 ||
				len(stored.MemberAdjustments) != 0 || stored.FinalManualSelected {
				t.Fatalf("新版本批阅字段必须全部为零值: %+v", stored)
			}
		})
	}
}

// TestIncrementalChainClonesOfflineFilesAndRetest 验证链式继承均指向根实测提交、
// 离线仅更新报告时克隆全部沿用文件且后续可重测，tar.gz 源码名保留。
func TestIncrementalChainClonesOfflineFilesAndRetest(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	baseUp := e.upload(t)
	e.setOfflineCSV(t, baseUp, "tables_summary", tenTablesCSV(), "tables_summary.csv")
	baseUp.CodeName = "作业源码.tar.gz"
	baseUp.Code = e.saveUploadFile(t, "\x1f\x8b\x08tar-gz-body", ".tar.gz", MaxSubmissionCodeBytes)
	baseDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, baseUp)
	if err != nil {
		t.Fatalf("基准提交失败: %v", err)
	}
	if baseDTO.CodeFilename != "作业源码.tar.gz" {
		t.Fatalf("基准源码文件名不正确: %q", baseDTO.CodeFilename)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, baseDTO.ID); err != nil {
		t.Fatalf("基准入队失败: %v", err)
	}
	e.runAll(t)
	baseRow := e.reloadSubmission(t, baseDTO.ID)
	if baseRow.TestStatus != model.TestStatusPassed || baseRow.AutoScore != 30 {
		t.Fatalf("基准应评测通过 30 分，实际 %s/%.0f", baseRow.TestStatus, baseRow.AutoScore)
	}

	// v2 仅替换报告：不传 used_eval_mode/源码/水印/CSV，全部沿用基准。
	v2Up := e.incrementalUpload(baseDTO.ID)
	e.attachReport(t, v2Up, "%PDF-1.5\nv2 report", "v2报告.pdf")
	v2DTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
	if err != nil {
		t.Fatalf("v2 增量提交失败: %v", err)
	}
	if v2DTO.UsedEvalMode != model.EvalModeOffline || v2DTO.RunSeq != 1 ||
		v2DTO.ValidRunSeq == nil || *v2DTO.ValidRunSeq != 1 ||
		v2DTO.ScoreInheritedFromID == nil || *v2DTO.ScoreInheritedFromID != baseDTO.ID ||
		v2DTO.AutoScore != 30 || v2DTO.TestStatus != model.TestStatusPassed {
		t.Fatalf("v2 继承结果不正确: %+v", v2DTO)
	}
	if len(v2DTO.ChangedFields) != 1 || v2DTO.ChangedFields[0] != "report" {
		t.Fatalf("v2 changed_fields 应仅为 report: %v", v2DTO.ChangedFields)
	}
	v2Row := e.reloadSubmission(t, v2DTO.ID)
	// 新版本文件真实存在于独立目录，内容正确。
	if v2Row.ReportPath == baseRow.ReportPath {
		t.Fatal("新报告应发布到新版本独立目录")
	}
	if raw, err := os.ReadFile(filepath.Join(e.store.Root(), v2Row.ReportPath)); err != nil ||
		string(raw) != "%PDF-1.5\nv2 report" {
		t.Fatalf("v2 新报告内容不正确: %v %q", err, string(raw))
	}
	if v2Row.CodePath == baseRow.CodePath || filepath.Base(v2Row.CodePath) != "code.tar.gz" {
		t.Fatalf("v2 源码克隆应保留 code.tar.gz 且位于新目录: %q", v2Row.CodePath)
	}
	if v2Row.CodeFilename != "作业源码.tar.gz" {
		t.Fatalf("v2 应沿用基准源码文件名: %q", v2Row.CodeFilename)
	}
	for _, pair := range [][2]string{
		{v2Row.CodePath, baseRow.CodePath},
		{v2Row.WatermarkPath, baseRow.WatermarkPath},
		{v2Row.OfflineFiles["tables_summary"].Path, baseRow.OfflineFiles["tables_summary"].Path},
	} {
		if pair[0] == "" || pair[0] == pair[1] {
			t.Fatalf("应克隆到新版本独立路径: %q vs %q", pair[0], pair[1])
		}
		got, err := os.ReadFile(filepath.Join(e.store.Root(), pair[0]))
		if err != nil {
			t.Fatalf("读取克隆文件失败 %s: %v", pair[0], err)
		}
		want, err := os.ReadFile(filepath.Join(e.store.Root(), pair[1]))
		if err != nil {
			t.Fatalf("读取基准文件失败 %s: %v", pair[1], err)
		}
		if string(got) != string(want) {
			t.Fatalf("克隆文件内容与基准不一致: %s", pair[0])
		}
	}
	if v2Row.OfflineFiles["tables_summary"].Filename != baseRow.OfflineFiles["tables_summary"].Filename ||
		v2Row.OfflineFiles["tables_summary"].Size != baseRow.OfflineFiles["tables_summary"].Size {
		t.Fatalf("沿用 CSV 元数据应保持: %+v", v2Row.OfflineFiles["tables_summary"])
	}
	// 源码克隆后可正常读取与下载文件名。
	rel, name, err := e.subs.SubmissionFile(e.ctx, e.userID, false, v2DTO.ID, "code")
	if err != nil || rel != v2Row.CodePath || name != "作业源码.tar.gz" {
		t.Fatalf("克隆源码受控下载路径/文件名不正确: %v %q %q", err, rel, name)
	}

	// v3 基于继承版本 v2 仅替换源码：score_inherited_from_id 仍指向根实测提交 v1。
	v3Up := e.incrementalUpload(v2DTO.ID)
	e.attachCode(t, v3Up, "PK\x03\x04v3-code", "v3.zip", ".zip")
	v3DTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v3Up)
	if err != nil {
		t.Fatalf("v3 增量提交失败: %v", err)
	}
	if v3DTO.ScoreInheritedFromID == nil || *v3DTO.ScoreInheritedFromID != baseDTO.ID {
		t.Fatalf("链式更新应继续指向根实测提交 %d，实际 %v", baseDTO.ID, v3DTO.ScoreInheritedFromID)
	}
	if v2After := e.reloadSubmission(t, v2DTO.ID); v2After.ScoreInheritedFromID == nil ||
		*v2After.ScoreInheritedFromID != baseDTO.ID {
		t.Fatal("v2 的来源不应被 v3 更新改变")
	}
	if len(v3DTO.ChangedFields) != 1 || v3DTO.ChangedFields[0] != "code" ||
		v3DTO.RunSeq != 1 || v3DTO.ValidRunSeq == nil || *v3DTO.ValidRunSeq != 1 {
		t.Fatalf("v3 继承字段不正确: %+v", v3DTO)
	}
	v3Row := e.reloadSubmission(t, v3DTO.ID)
	if raw, err := os.ReadFile(filepath.Join(e.store.Root(), v3Row.ReportPath)); err != nil ||
		string(raw) != "%PDF-1.5\nv2 report" {
		t.Fatalf("v3 应克隆 v2 的报告: %v %q", err, string(raw))
	}

	// 沿用文件齐全，v2 可成功重测；重测有效终态后清空 score_inherited_from_id。
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, v2DTO.ID); err != nil {
		t.Fatalf("继承版本重测入队失败: %v", err)
	}
	e.runAll(t)
	v2Retested := e.reloadSubmission(t, v2DTO.ID)
	if v2Retested.TestStatus != model.TestStatusPassed || v2Retested.AutoScore != 30 ||
		v2Retested.RunSeq != 2 || v2Retested.ValidRunSeq == nil || *v2Retested.ValidRunSeq != 2 {
		t.Fatalf("继承版本重测结果不正确: %+v", v2Retested)
	}
	if v2Retested.ScoreInheritedFromID != nil {
		t.Fatalf("有效重测完成后应清空 score_inherited_from_id，实际 %v", *v2Retested.ScoreInheritedFromID)
	}
	// v3 仍保留原继承分快照。
	if v3After := e.reloadSubmission(t, v3DTO.ID); v3After.ScoreInheritedFromID == nil ||
		*v3After.ScoreInheritedFromID != baseDTO.ID || v3After.AutoScore != 30 {
		t.Fatalf("根提交/其他版本重测不应改变已继承版本快照: %+v", v3After)
	}
}

// TestSameWatermarksMultiset 验证水印比较为无序多重集且不修改入参切片。
func TestSameWatermarksMultiset(t *testing.T) {
	a := []string{"wm-b", "wm-a"}
	b := []string{"wm-a", "wm-b"}
	if !sameWatermarks(a, b) {
		t.Fatal("顺序不同的相同水印应判定一致")
	}
	if a[0] != "wm-b" || a[1] != "wm-a" || b[0] != "wm-a" || b[1] != "wm-b" {
		t.Fatal("sameWatermarks 不得修改入参切片")
	}
	if sameWatermarks([]string{"wm-a", "wm-a"}, []string{"wm-a", "wm-b"}) {
		t.Fatal("多重集数量不同应判定不一致")
	}
	if sameWatermarks([]string{"wm-a"}, []string{"wm-a", "wm-b"}) {
		t.Fatal("长度不同应判定不一致")
	}
}

// TestIncrementalWatermarkOrderDoesNotBreakInheritance 验证预期水印仅调整顺序不触发重测。
func TestIncrementalWatermarkOrderDoesNotBreakInheritance(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	setWatermarks := func(marks []string) {
		t.Helper()
		raw, err := json.Marshal(marks)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.db.Exec("UPDATE lab_groups SET expected_watermarks = ?::jsonb WHERE id = ?",
			string(raw), e.groupID).Error; err != nil {
			t.Fatal(err)
		}
	}
	setWatermarks([]string{"wm-a", "wm-b"})
	up := e.upload(t)
	e.setOfflineCSV(t, up, "tables_summary", tenTablesCSV(), "tables_summary.csv")
	e.store.RemoveTemp(up.Watermark.TempPath)
	up.Watermark = e.saveUploadFile(t, "wm-a\nwm-b\n", ".txt", MaxSubmissionWatermarkBytes)
	baseDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err != nil {
		t.Fatalf("基准提交失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, baseDTO.ID); err != nil {
		t.Fatalf("基准入队失败: %v", err)
	}
	e.runAll(t)
	baseRow := e.reloadSubmission(t, baseDTO.ID)
	if len(baseRow.WatermarkSnapshot) != 2 || baseRow.WatermarkSnapshot[0] != "wm-a" {
		t.Fatalf("基准水印快照不正确: %v", baseRow.WatermarkSnapshot)
	}

	setWatermarks([]string{"wm-b", "wm-a"})
	v2Up := e.incrementalUpload(baseDTO.ID)
	e.attachReport(t, v2Up, "%PDF-1.5\nreport only", "v2.pdf")
	v2DTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
	if err != nil {
		t.Fatalf("水印仅调整顺序不应阻止继承: %v", err)
	}
	if v2DTO.ScoreInheritedFromID == nil || *v2DTO.ScoreInheritedFromID != baseDTO.ID ||
		v2DTO.RunSeq != 1 || v2DTO.AutoScore != 30 {
		t.Fatalf("水印顺序变化后应正常继承: %+v", v2DTO)
	}
}

// TestIncrementalNoInheritOnRuleOrWatermarkChanges 验证规则版本/单元 ID/水印内容变化
// 以及基准为 NOT_TESTED 或 SYSTEM_ERROR 时均不继承客观分，新版本以 NOT_TESTED 起步。
func TestIncrementalNoInheritOnRuleOrWatermarkChanges(t *testing.T) {
	assertNotInherited := func(t *testing.T, dto *SubmissionDTO, baseID int64) {
		t.Helper()
		if dto.BaseSubmissionID == nil || *dto.BaseSubmissionID != baseID {
			t.Fatalf("应保留基准关联 %d，实际 %v", baseID, dto.BaseSubmissionID)
		}
		if dto.ScoreInheritedFromID != nil {
			t.Fatalf("不应继承客观分，实际来自 %d", *dto.ScoreInheritedFromID)
		}
		if dto.RunSeq != 0 || dto.ValidRunSeq != nil || dto.TestStatus != model.TestStatusNotTested ||
			dto.AutoScore != 0 || len(dto.ValidationResults) != 0 {
			t.Fatalf("新版本应为全新未测试状态: %+v", dto)
		}
	}

	t.Run("规则版本递增", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		e.markSubmissionJudged(t, base.ID, model.TestStatusPassed, 30, nil)
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: rulePayload(20), Description: "规则版本递增",
		}); err != nil {
			t.Fatalf("更新规则版本失败: %v", err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("增量提交失败: %v", err)
		}
		assertNotInherited(t, dto, base.ID)
	})

	t.Run("更换规则单元但版本号同为1", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		e.markSubmissionJudged(t, base.ID, model.TestStatusPassed, 30, nil)
		replacement, err := e.units.Create(e.ctx, TestUnitInput{Payload: rulePayload(20), Description: "替换规则"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.units.BindExperiment(e.ctx, exp.ID, &replacement.ID); err != nil {
			t.Fatal(err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("增量提交失败: %v", err)
		}
		assertNotInherited(t, dto, base.ID)
	})

	t.Run("预期水印内容变化", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		e.markSubmissionJudged(t, base.ID, model.TestStatusPassed, 30, nil)
		raw, err := json.Marshal([]string{"wm-a", "wm-b"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.db.Exec("UPDATE lab_groups SET expected_watermarks = ?::jsonb WHERE id = ?",
			string(raw), e.groupID).Error; err != nil {
			t.Fatal(err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("水印内容变化后仍允许增量提交: %v", err)
		}
		assertNotInherited(t, dto, base.ID)
	})

	t.Run("基准未测试", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("增量提交失败: %v", err)
		}
		assertNotInherited(t, dto, base.ID)
	})

	t.Run("基准为系统异常但保留历史有效分", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		e.markSubmissionJudged(t, base.ID, model.TestStatusPassed, 30, nil)
		if err := e.db.Exec(`UPDATE submissions SET test_status = 'SYSTEM_ERROR',
			run_seq = 2, last_error = '模拟系统异常' WHERE id = ?`, base.ID).Error; err != nil {
			t.Fatal(err)
		}
		baseRow := e.reloadSubmission(t, base.ID)
		if baseRow.ValidRunSeq == nil || *baseRow.ValidRunSeq != 1 {
			t.Fatalf("测试前提：系统异常基准应保留历史有效分: %+v", baseRow)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("增量提交失败: %v", err)
		}
		assertNotInherited(t, dto, base.ID)
	})
}

// TestIncrementalRuleUpdatesValidateLatestSpec 验证规则新增必传槽位/列/水印、收紧行数与
// 删除旧可选槽位时均按最新规则校验，材料不足返回 40001，删除旧槽位自动丢弃。
func TestIncrementalRuleUpdatesValidateLatestSpec(t *testing.T) {
	t.Run("新增必传槽位", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		payload := rulePayload(20)
		payload.OfflineSlotsAndRules.Slots = append(payload.OfflineSlotsAndRules.Slots, judge.OfflineSlot{
			SlotKey: "extra_summary", Filename: "extra.csv", TableName: "extra_summary",
			Required: true, MaxRows: 500,
			Columns: []judge.OfflineColumn{{Name: "table_name", Type: "TEXT", Required: true}},
		})
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: payload, Description: "新增必传槽位",
		}); err != nil {
			t.Fatalf("更新规则失败: %v", err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		appErr := asAppError(t, err, response.CodeBadRequest)
		if !strings.Contains(appErr.Message, "缺少必传离线 CSV 槽位") ||
			!strings.Contains(appErr.Message, "extra_summary") {
			t.Fatalf("应明确提示缺少新增必传槽位，实际 %q", appErr.Message)
		}
		if got := e.countSubmissions(t, e.groupID); got != 1 {
			t.Fatalf("校验失败不得写入新提交，实际 %d", got)
		}
	})

	t.Run("新增必选列", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		payload := rulePayload(20)
		payload.OfflineSlotsAndRules.Slots[0].Columns = append(
			payload.OfflineSlotsAndRules.Slots[0].Columns,
			judge.OfflineColumn{Name: "extra_required", Type: "TEXT", Required: true})
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: payload, Description: "新增必选列",
		}); err != nil {
			t.Fatalf("更新规则失败: %v", err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nnew", "new.pdf")
		_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		appErr := asAppError(t, err, response.CodeBadRequest)
		if !strings.Contains(appErr.Message, "缺少必选列") ||
			!strings.Contains(appErr.Message, "extra_required") {
			t.Fatalf("应明确提示缺少新增必选列，实际 %q", appErr.Message)
		}
	})

	t.Run("收紧行数上限", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		up := e.upload(t)
		e.setOfflineCSV(t, up, "tables_summary",
			"table_name,row_count\nt1,1\nt2,2\nt3,3\n", "tables_summary.csv")
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatal(err)
		}
		payload := rulePayload(20)
		payload.OfflineSlotsAndRules.Slots[0].MaxRows = 2
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: payload, Description: "收紧行数",
		}); err != nil {
			t.Fatalf("更新规则失败: %v", err)
		}
		v2Up := e.incrementalUpload(base.ID)
		e.attachReport(t, v2Up, "%PDF-1.5\nnew", "new.pdf")
		_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
		appErr := asAppError(t, err, response.CodeBadRequest)
		if !strings.Contains(appErr.Message, "超过 2 行上限") {
			t.Fatalf("应提示超过最新行数上限，实际 %q", appErr.Message)
		}
	})

	t.Run("新增必传水印", func(t *testing.T) {
		e := newSubmissionEnv(t)
		initial := rulePayload(20)
		initial.WatermarkRule = judge.WatermarkRule{}
		exp := e.customExperiment(t, initial, 20)
		up := e.upload(t)
		e.store.RemoveTemp(up.Watermark.TempPath)
		up.Watermark = nil
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("初始无必传水印应可提交: %v", err)
		}
		updated := rulePayload(20)
		updated.WatermarkRule = judge.WatermarkRule{
			CheckID: "wm_group_verify", Title: "Kafka 专属水印核验", Score: 10,
		}
		updated.OnlineRules[0].Score = 10
		updated.OfflineSlotsAndRules.Rules[0].Score = 10
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: updated, Description: "新增必传水印",
		}); err != nil {
			t.Fatalf("更新规则新增水印失败: %v", err)
		}
		v2Up := e.incrementalUpload(base.ID)
		e.attachReport(t, v2Up, "%PDF-1.5\nnew", "new.pdf")
		_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
		appErr := asAppError(t, err, response.CodeBadRequest)
		if !strings.Contains(appErr.Message, "要求提交水印文件") {
			t.Fatalf("应明确提示补交水印，实际 %q", appErr.Message)
		}
	})

	t.Run("删除旧可选槽位自动丢弃", func(t *testing.T) {
		e := newSubmissionEnv(t)
		initial := rulePayload(20)
		initial.OfflineSlotsAndRules.Slots = append(initial.OfflineSlotsAndRules.Slots, judge.OfflineSlot{
			SlotKey: "extra_optional", Filename: "extra_optional.csv", TableName: "extra_optional",
			Required: false, MaxRows: 500,
			Columns: []judge.OfflineColumn{{Name: "table_name", Type: "TEXT", Required: true}},
		})
		exp := e.customExperiment(t, initial, 30)
		up := e.upload(t)
		e.setOfflineCSV(t, up, "extra_optional", "table_name\nextra\n", "extra_optional.csv")
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("基准提交失败: %v", err)
		}
		baseRow := e.reloadSubmission(t, base.ID)
		baseExtraPath := baseRow.OfflineFiles["extra_optional"].Path
		if len(baseRow.OfflineFiles) != 2 || baseExtraPath == "" {
			t.Fatalf("基准应包含两个槽位: %+v", baseRow.OfflineFiles)
		}
		if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{
			Payload: rulePayload(20), Description: "删除旧可选槽位",
		}); err != nil {
			t.Fatalf("更新规则删除槽位失败: %v", err)
		}
		v2Up := e.incrementalUpload(base.ID)
		e.attachReport(t, v2Up, "%PDF-1.5\nnew", "new.pdf")
		dto, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
		if err != nil {
			t.Fatalf("删除旧可选槽位后应可更新: %v", err)
		}
		v2Row := e.reloadSubmission(t, dto.ID)
		if len(v2Row.OfflineFiles) != 1 || v2Row.OfflineFiles["tables_summary"].Path == "" {
			t.Fatalf("新版本只应包含最新规则声明槽位: %+v", v2Row.OfflineFiles)
		}
		if _, ok := v2Row.OfflineFiles["extra_optional"]; ok {
			t.Fatal("已删除旧可选槽位不应克隆到新版本")
		}
		if _, err := os.Stat(filepath.Join(e.store.Root(), filepath.Dir(v2Row.OfflineFiles["tables_summary"].Path),
			"csv_extra_optional.csv")); !os.IsNotExist(err) {
			t.Fatalf("新提交目录不应存在旧槽位文件: %v", err)
		}
		if _, err := os.Stat(filepath.Join(e.store.Root(), baseExtraPath)); err != nil {
			t.Fatalf("基准目录中的旧槽位文件应保持原样: %v", err)
		}
	})
}

// TestIncrementalOfflineCSVEffectiveSizeBounds 验证离线 CSV 合计按最新规则实际发布文件计算：
// 合并大小恰好 20MB 成功、替换槽位只算一次、超出 1 字节返回 41301。
func TestIncrementalOfflineCSVEffectiveSizeBounds(t *testing.T) {
	e := newSubmissionEnv(t)
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Slots = append(payload.OfflineSlotsAndRules.Slots, judge.OfflineSlot{
		SlotKey: "extra_summary", Filename: "extra.csv", TableName: "extra_summary",
		Required: true, MaxRows: 500,
		Columns: []judge.OfflineColumn{{Name: "table_name", Type: "TEXT", Required: true}},
	})
	exp := e.customExperiment(t, payload, 30)

	const mb = int64(1 << 20)
	hugeCSV := func(size int64, header, prefix string) string {
		t.Helper()
		overhead := int64(len(header) + len(prefix) + 1)
		if size <= overhead {
			t.Fatalf("CSV 大小 %d 过小", size)
		}
		return header + prefix + strings.Repeat("x", int(size-overhead)) + "\n"
	}
	contentA := hugeCSV(12*mb, "table_name,row_count\n", "pri_cust_contact_info,")
	contentB := hugeCSV(8*mb, "table_name\n", "extra_row")

	baseUp := e.upload(t)
	e.setOfflineCSV(t, baseUp, "tables_summary", contentA, "tables_summary.csv")
	e.setOfflineCSV(t, baseUp, "extra_summary", contentB, "extra.csv")
	base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, baseUp)
	if err != nil {
		t.Fatalf("合并恰好 20MB 的离线提交应成功: %v", err)
	}
	baseRow := e.reloadSubmission(t, base.ID)
	if baseRow.OfflineFiles["tables_summary"].Size != 12*mb ||
		baseRow.OfflineFiles["extra_summary"].Size != 8*mb {
		t.Fatalf("基准 CSV 大小不正确: %+v", baseRow.OfflineFiles)
	}

	// 替换槽位 A（新 12MB）时只按新文件计算一次：12 + 8 = 20MB 成功。
	v2Up := e.incrementalUpload(base.ID)
	e.setOfflineCSV(t, v2Up, "tables_summary", contentA, "replaced_summary.csv")
	v2DTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
	if err != nil {
		t.Fatalf("替换槽位只应计算一次且恰好 20MB 应成功: %v", err)
	}
	if len(v2DTO.ChangedFields) != 1 || v2DTO.ChangedFields[0] != "csv:tables_summary" {
		t.Fatalf("changed_fields 应为 csv:tables_summary，实际 %v", v2DTO.ChangedFields)
	}
	v2Row := e.reloadSubmission(t, v2DTO.ID)
	if v2Row.OfflineFiles["tables_summary"].Size != 12*mb ||
		v2Row.OfflineFiles["extra_summary"].Size != 8*mb ||
		v2Row.OfflineFiles["tables_summary"].Filename != "replaced_summary.csv" ||
		v2Row.OfflineFiles["tables_summary"].Path == baseRow.OfflineFiles["tables_summary"].Path ||
		v2Row.OfflineFiles["extra_summary"].Path == baseRow.OfflineFiles["extra_summary"].Path {
		t.Fatalf("替换后文件元数据不正确: %+v", v2Row.OfflineFiles)
	}

	// 替换槽位 B 为 8MB+1：12MB + (8MB+1) = 20MB+1 超出 1 字节返回 41301。
	overUp := e.incrementalUpload(base.ID)
	e.setOfflineCSV(t, overUp, "extra_summary", hugeCSV(8*mb+1, "table_name\n", "extra_row"), "extra.csv")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, overUp)
	appErr := asAppError(t, err, response.CodeFileTooLarge)
	if !strings.Contains(appErr.Message, "20MB") {
		t.Fatalf("超限应提示 20MB 上限，实际 %q", appErr.Message)
	}
	if got := e.countSubmissions(t, e.groupID); got != 2 {
		t.Fatalf("超限提交不得写入记录，实际 %d", got)
	}
	e.assertNoTempFiles(t)
}

// useManagedClickHouseEnv 为本组创建/替换托管宿主机与指定状态的环境（不执行实际容器操作）。
func (e *submissionEnv) useManagedClickHouseEnv(t *testing.T, status string) {
	t.Helper()
	if err := e.db.Where("group_id = ?", e.groupID).Delete(&model.GroupEnvironment{}).Error; err != nil {
		t.Fatalf("清理旧环境失败: %v", err)
	}
	host := model.LabHost{
		Name: "managed-host", IP: "127.0.0.1", PublicIP: "127.0.0.1", DockerPort: 2376,
		Managed: true, MaxGroups: 10, CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
	}
	if err := e.db.Create(&host).Error; err != nil {
		t.Fatalf("创建托管宿主机失败: %v", err)
	}
	env := model.GroupEnvironment{
		GroupID: e.groupID, HostID: host.ID, BasePort: 20020, PortConfigVersion: 1,
		SSHUser: "student", PortMappings: []model.PortMapping{}, Status: status,
	}
	if err := e.db.Create(&env).Error; err != nil {
		t.Fatalf("创建托管环境失败: %v", err)
	}
}

// onlineBaseUpload 构造一份在线全量上传，并可覆写少量字段。
func (e *submissionEnv) onlineBaseUpload(t *testing.T) *SubmissionUpload {
	t.Helper()
	up := e.upload(t)
	if saved := up.OfflineCSV["tables_summary"]; saved != nil {
		e.store.RemoveTemp(saved.TempPath)
	}
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}
	up.UsedEvalMode = model.EvalModeOnline
	up.CHDatabase = "di_lab"
	up.CHUsername = "reader"
	up.CHPassword = "  secret  "
	return up
}

// decryptStoredCHAuth 解密并解析提交中保存的 ClickHouse 凭据。
func (e *submissionEnv) decryptStoredCHAuth(t *testing.T, submissionID int64) chCredentialPayload {
	t.Helper()
	stored := e.reloadSubmission(t, submissionID)
	if stored.CHAuthParamsEnc == "" {
		t.Fatalf("提交 %d 应保存凭据密文", submissionID)
	}
	plain, err := e.cipher.Decrypt(stored.CHAuthParamsEnc)
	if err != nil {
		t.Fatalf("解密凭据失败: %v", err)
	}
	var payload chCredentialPayload
	if err := json.Unmarshal([]byte(plain), &payload); err != nil {
		t.Fatalf("解析凭据失败: %v", err)
	}
	return payload
}

// TestIncrementalOnlineCredentialsAndEndpointRules 覆盖在线增量凭据全表行为与托管端点条件校验：
// 未传 ch_* 复用密文且在途容器 STOPPED 仍可继承提交；显式空字段返 40001；
// 合法 db/user + 空密码或带空格密码按原值保存；切离线/纯人工清空旧凭据；
// 非继承且容器 STOPPED 或未开通返 40402。
func TestIncrementalOnlineCredentialsAndEndpointRules(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	e.useManagedClickHouseEnv(t, model.EnvRunning)
	base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.onlineBaseUpload(t))
	if err != nil {
		t.Fatalf("在线基准提交失败: %v", err)
	}
	if !base.HasCHAuth {
		t.Fatal("在线基准响应应标记 has_ch_auth=true")
	}
	baseRow := e.reloadSubmission(t, base.ID)
	baseEnc := baseRow.CHAuthParamsEnc
	original := e.decryptStoredCHAuth(t, base.ID)
	if original.Database != "di_lab" || original.Username != "reader" || original.Password != "  secret  " {
		t.Fatalf("基准凭据保存不正确: %+v", original)
	}
	e.markSubmissionJudged(t, base.ID, model.TestStatusPassed, 30, nil)

	// 1) 未传任何 ch_*：复用密文，且继承分场景下托管容器 STOPPED 仍允许提交。
	if err := e.db.Model(&model.GroupEnvironment{}).Where("group_id = ?", e.groupID).
		Update("status", model.EnvStopped).Error; err != nil {
		t.Fatal(err)
	}
	reuseUp := e.incrementalUpload(base.ID)
	e.attachReport(t, reuseUp, "%PDF-1.5\nreused creds", "new.pdf")
	reused, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, reuseUp)
	if err != nil {
		t.Fatalf("继承分场景容器 STOPPED 仍应允许在线增量提交: %v", err)
	}
	if reused.ScoreInheritedFromID == nil || *reused.ScoreInheritedFromID != base.ID ||
		reused.RunSeq != 1 || reused.AutoScore != 30 || reused.TestStatus != model.TestStatusPassed {
		t.Fatalf("应复用凭据并继承客观分: %+v", reused)
	}
	if len(reused.ChangedFields) != 1 || reused.ChangedFields[0] != "report" {
		t.Fatalf("未传 ch_* 时 changed_fields 不应包含 ch_auth: %v", reused.ChangedFields)
	}
	if !reused.HasCHAuth {
		t.Fatal("复用凭据的新提交应标记 has_ch_auth=true")
	}
	if stored := e.reloadSubmission(t, reused.ID); stored.CHAuthParamsEnc != baseEnc {
		t.Fatal("未传 ch_* 应原样复用基准凭据密文")
	}
	if cred := e.decryptStoredCHAuth(t, reused.ID); cred != original {
		t.Fatalf("复用凭据内容不一致: %+v", cred)
	}
	reusedRaw, err := json.Marshal(reused)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"secret", "di_lab", "reader", "ch_auth_params_enc", baseEnc} {
		if strings.Contains(string(reusedRaw), leaked) {
			t.Fatalf("提交响应泄露凭据信息 %q: %s", leaked, string(reusedRaw))
		}
	}

	// 2) 显式传空 ch_database / ch_username 或仅传空 ch_password：一律 40001。
	beforeCount := e.countSubmissions(t, e.groupID)
	emptyCases := []struct {
		name string
		db   string
		user string
		pass string
	}{
		{"空数据库名", "", "reader", "x"},
		{"空用户名", "di_lab", "", "x"},
		{"仅传空密码", "", "", ""},
	}
	for _, tc := range emptyCases {
		t.Run(tc.name, func(t *testing.T) {
			up := e.incrementalUpload(base.ID)
			e.attachReport(t, up, "%PDF-1.5\n"+tc.name, "new.pdf")
			up.UsedEvalMode = model.EvalModeOnline
			up.CHAuthProvided = true
			up.CHDatabase, up.CHUsername, up.CHPassword = tc.db, tc.user, tc.pass
			_, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
			appErr := asAppError(t, err, response.CodeBadRequest)
			if !strings.Contains(appErr.Message, "数据库名与用户名") {
				t.Fatalf("应提示缺少数据库名与用户名，实际 %q", appErr.Message)
			}
		})
	}
	if got := e.countSubmissions(t, e.groupID); got != beforeCount {
		t.Fatalf("空凭据不得写入新提交，期望 %d 实际 %d", beforeCount, got)
	}

	// 3) 合法 db/user + 显式空密码：允许替换并按空密码加密保存，ch_auth 计入 changed_fields。
	if err := e.db.Model(&model.GroupEnvironment{}).Where("group_id = ?", e.groupID).
		Update("status", model.EnvRunning).Error; err != nil {
		t.Fatal(err)
	}
	emptyPassUp := e.incrementalUpload(base.ID)
	e.attachReport(t, emptyPassUp, "%PDF-1.5\nempty pass", "new.pdf")
	emptyPassUp.UsedEvalMode = model.EvalModeOnline
	emptyPassUp.CHAuthProvided = true
	emptyPassUp.CHDatabase = "new_db"
	emptyPassUp.CHUsername = "new_user"
	emptyPassUp.CHPassword = ""
	emptyPassDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, emptyPassUp)
	if err != nil {
		t.Fatalf("合法 db/user + 空密码应允许提交: %v", err)
	}
	if len(emptyPassDTO.ChangedFields) != 2 || emptyPassDTO.ChangedFields[0] != "report" ||
		emptyPassDTO.ChangedFields[1] != "ch_auth" {
		t.Fatalf("changed_fields 应含 report 与 ch_auth: %v", emptyPassDTO.ChangedFields)
	}
	if emptyPassDTO.ScoreInheritedFromID != nil || emptyPassDTO.TestStatus != model.TestStatusNotTested {
		t.Fatalf("替换凭据属于评测材料变更，不应继承: %+v", emptyPassDTO)
	}
	emptyCred := e.decryptStoredCHAuth(t, emptyPassDTO.ID)
	if emptyCred.Database != "new_db" || emptyCred.Username != "new_user" || emptyCred.Password != "" {
		t.Fatalf("空密码凭据保存不正确: %+v", emptyCred)
	}

	// 4) 密码包含前后空格：按原始值加密保存。
	spaceUp := e.incrementalUpload(base.ID)
	e.attachReport(t, spaceUp, "%PDF-1.5\nspace pass", "new.pdf")
	spaceUp.UsedEvalMode = model.EvalModeOnline
	spaceUp.CHAuthProvided = true
	spaceUp.CHDatabase = "space_db"
	spaceUp.CHUsername = "space_user"
	spaceUp.CHPassword = "  Pass w0rd  "
	spaceDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, spaceUp)
	if err != nil {
		t.Fatalf("带空格密码应允许提交: %v", err)
	}
	spaceCred := e.decryptStoredCHAuth(t, spaceDTO.ID)
	if spaceCred.Password != "  Pass w0rd  " {
		t.Fatalf("密码前后空格必须保留: %q", spaceCred.Password)
	}

	// 5) 切换至 OFFLINE：不保存旧凭据。
	offUp := e.incrementalUpload(base.ID)
	offUp.UsedEvalMode = model.EvalModeOffline
	e.setOfflineCSV(t, offUp, "tables_summary", tenTablesCSV(), "tables_summary.csv")
	offDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, offUp)
	if err != nil {
		t.Fatalf("在线增量切换离线提交失败: %v", err)
	}
	if offDTO.UsedEvalMode != model.EvalModeOffline || offDTO.HasCHAuth {
		t.Fatalf("切换离线后不应保留凭据: %+v", offDTO)
	}
	if stored := e.reloadSubmission(t, offDTO.ID); stored.CHAuthParamsEnc != "" {
		t.Fatalf("切换离线后密文应为空，实际 %q", stored.CHAuthParamsEnc)
	}
	if len(offDTO.ChangedFields) != 2 || offDTO.ChangedFields[0] != "mode" ||
		offDTO.ChangedFields[1] != "csv:tables_summary" {
		t.Fatalf("切换离线 changed_fields 不正确: %v", offDTO.ChangedFields)
	}

	// 6) 切换至纯人工：不保存旧凭据，也不复制旧水印/CSV。
	if err := e.db.Exec("UPDATE experiments SET test_unit_id = NULL, auto_max_score = 0 WHERE id = ?",
		exp.ID).Error; err != nil {
		t.Fatal(err)
	}
	manualUp := e.incrementalUpload(base.ID)
	e.attachReport(t, manualUp, "%PDF-1.5\npure manual", "new.pdf")
	manualDTO, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, manualUp)
	if err != nil {
		t.Fatalf("在线增量切换纯人工提交失败: %v", err)
	}
	if manualDTO.HasCHAuth || manualDTO.UsedEvalMode != model.EvalModeOffline ||
		manualDTO.ScoreInheritedFromID != nil || manualDTO.TestStatus != model.TestStatusNotTested {
		t.Fatalf("纯人工提交不应保留凭据或继承成绩: %+v", manualDTO)
	}
	manualRow := e.reloadSubmission(t, manualDTO.ID)
	if manualRow.CHAuthParamsEnc != "" || manualRow.WatermarkPath != "" || len(manualRow.OfflineFiles) != 0 {
		t.Fatalf("纯人工提交不应保留旧凭据/水印/离线文件: %+v", manualRow)
	}

	// 7) 非继承且托管容器 STOPPED / 未开通：必须 40402。
	t.Run("非继承容器STOPPED或未开通返回40402", func(t *testing.T) {
		env := newSubmissionEnv(t)
		expB := env.offlineExperiment(t)
		env.useManagedClickHouseEnv(t, model.EnvRunning)
		baseB, err := env.subs.Submit(env.ctx, env.userID, expB.ID, env.groupID, env.onlineBaseUpload(t))
		if err != nil {
			t.Fatal(err)
		}
		env.markSubmissionJudged(t, baseB.ID, model.TestStatusPassed, 30, nil)
		if err := env.db.Model(&model.GroupEnvironment{}).Where("group_id = ?", env.groupID).
			Update("status", model.EnvStopped).Error; err != nil {
			t.Fatal(err)
		}
		watermarkChange := func() *SubmissionUpload {
			up := env.incrementalUpload(baseB.ID)
			e2 := env
			up.Watermark = e2.saveUploadFile(t, "wm-new\n", ".txt", MaxSubmissionWatermarkBytes)
			return up
		}
		_, err = env.subs.Submit(env.ctx, env.userID, expB.ID, env.groupID, watermarkChange())
		appErr := asAppError(t, err, response.CodeEnvNotReady)
		if !strings.Contains(appErr.Message, "不可用") {
			t.Fatalf("容器 STOPPED 应返回环境不可用，实际 %q", appErr.Message)
		}
		if got := env.countSubmissions(t, env.groupID); got != 1 {
			t.Fatalf("端点校验失败不得写入新提交，实际 %d", got)
		}
		if err := env.db.Where("group_id = ?", env.groupID).Delete(&model.GroupEnvironment{}).Error; err != nil {
			t.Fatal(err)
		}
		_, err = env.subs.Submit(env.ctx, env.userID, expB.ID, env.groupID, watermarkChange())
		appErr = asAppError(t, err, response.CodeEnvNotReady)
		if !strings.Contains(appErr.Message, "尚未开通") {
			t.Fatalf("未开通环境应提示尚未开通，实际 %q", appErr.Message)
		}
		env.assertNoTempFiles(t)
	})
}

// TestIncrementalBaseSubmissionValidationErrors 验证空提交、跨组、跨实验、不存在、
// 截止时间、在途基准与调组后的拒绝语义。
func TestIncrementalBaseSubmissionValidationErrors(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}

	// 不存在基准 40401。
	missingUp := e.incrementalUpload(999999)
	e.attachReport(t, missingUp, "%PDF-1.5\nx", "x.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, missingUp)
	asAppError(t, err, response.CodeNotFound)

	// 跨实验基准 40001。
	unitID := *exp.TestUnitID
	expB, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "另一实验", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.units.BindExperiment(e.ctx, expB.ID, &unitID); err != nil {
		t.Fatal(err)
	}
	crossExpUp := e.incrementalUpload(base.ID)
	e.attachReport(t, crossExpUp, "%PDF-1.5\nx", "x.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, expB.ID, e.groupID, crossExpUp)
	appErr := asAppError(t, err, response.CodeBadRequest)
	if !strings.Contains(appErr.Message, "不属于当前实验") {
		t.Fatalf("跨实验应提示不属于当前实验，实际 %q", appErr.Message)
	}

	// 跨组基准 40301。
	now := time.Now()
	otherUser := model.User{
		StudentID: "1009", RealName: "王五", Username: "小王", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := e.db.Create(&otherUser).Error; err != nil {
		t.Fatal(err)
	}
	otherGroup := model.LabGroup{GroupNo: 9, Name: "其他组", ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&otherGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: otherGroup.ID, UserID: otherUser.ID}).Error; err != nil {
		t.Fatal(err)
	}
	otherBase, err := e.subs.Submit(e.ctx, otherUser.ID, exp.ID, otherGroup.ID, e.upload(t))
	if err != nil {
		t.Fatalf("其他小组基准提交失败: %v", err)
	}
	crossGroupUp := e.incrementalUpload(otherBase.ID)
	e.attachReport(t, crossGroupUp, "%PDF-1.5\nx", "x.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, crossGroupUp)
	appErr = asAppError(t, err, response.CodeForbidden)
	if !strings.Contains(appErr.Message, "其他小组") {
		t.Fatalf("跨组应提示无权基于其他小组提交，实际 %q", appErr.Message)
	}

	// 空改动（未替换任何材料）40001。
	emptyChangeUp := e.incrementalUpload(base.ID)
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, emptyChangeUp)
	appErr = asAppError(t, err, response.CodeBadRequest)
	if !strings.Contains(appErr.Message, "未修改任何材料") {
		t.Fatalf("空更新应被拦截，实际 %q", appErr.Message)
	}

	// 基准在途 QUEUED / TESTING 一律 40909。
	for _, status := range []string{model.TestStatusQueued, model.TestStatusTesting} {
		if err := e.db.Model(&model.Submission{}).Where("id = ?", base.ID).
			Updates(map[string]any{"test_status": status, "run_seq": 1}).Error; err != nil {
			t.Fatal(err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\n"+status, "x.pdf")
		_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		appErr = asAppError(t, err, response.CodeJudgeBusy)
		if !strings.Contains(appErr.Message, "等待本次评测完成后再更新") {
			t.Fatalf("%s 基准应返回 40909，实际 %q", status, appErr.Message)
		}
	}
	if err := e.db.Model(&model.Submission{}).Where("id = ?", base.ID).
		Updates(map[string]any{"test_status": model.TestStatusNotTested, "run_seq": 0}).Error; err != nil {
		t.Fatal(err)
	}

	// 调组后：仍向原组提交 40903；向新组提交并引用旧组基准 40301。
	newGroupID := e.moveMemberToNewGroup(t, e.userID)
	oldGroupUp := e.incrementalUpload(base.ID)
	e.attachReport(t, oldGroupUp, "%PDF-1.5\nx", "x.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, oldGroupUp)
	asAppError(t, err, response.CodeOwnershipConflict)
	newGroupUp := e.incrementalUpload(base.ID)
	e.attachReport(t, newGroupUp, "%PDF-1.5\nx", "x.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, newGroupID, newGroupUp)
	asAppError(t, err, response.CodeForbidden)

	// 超期提交返回 40303。
	t.Run("超期提交", func(t *testing.T) {
		env := newSubmissionEnv(t)
		expiredExp := env.offlineExperiment(t)
		expiredBase, err := env.subs.Submit(env.ctx, env.userID, expiredExp.ID, env.groupID, env.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := env.db.Model(&model.Experiment{}).Where("id = ?", expiredExp.ID).
			Update("deadline", time.Now().Add(-time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
		expiredUp := env.incrementalUpload(expiredBase.ID)
		env.attachReport(t, expiredUp, "%PDF-1.5\nx", "x.pdf")
		_, err = env.subs.Submit(env.ctx, env.userID, expiredExp.ID, env.groupID, expiredUp)
		asAppError(t, err, response.CodeDeadlineExceeded)
	})
}

// TestIncrementalSubmitRollbackWhenCloneFails 模拟 CloneSubmissionFile 失败：
// 事务回滚、新提交目录与临时文件无残留、基准目录文件无损。
func TestIncrementalSubmitRollbackWhenCloneFails(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatal(err)
	}
	baseRow := e.reloadSubmission(t, base.ID)
	baseDir := filepath.Join(e.store.Root(), "submissions", strconv.FormatInt(exp.ID, 10),
		strconv.FormatInt(e.groupID, 10), strconv.FormatInt(base.ID, 10))
	beforeEntries, err := os.ReadDir(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	baseReport, err := os.ReadFile(filepath.Join(e.store.Root(), baseRow.ReportPath))
	if err != nil {
		t.Fatal(err)
	}
	// 仅破坏数据库中的源码路径（不触碰基准目录文件），使克隆源码阶段失败。
	if err := e.db.Model(&model.Submission{}).Where("id = ?", base.ID).
		Update("code_path", "submissions/1/1/999999/missing.zip").Error; err != nil {
		t.Fatal(err)
	}
	up := e.incrementalUpload(base.ID)
	e.attachReport(t, up, "%PDF-1.5\nnew report", "new.pdf")
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err == nil {
		t.Fatal("克隆基准源码失败时提交应整体失败")
	}
	if got := e.countSubmissions(t, e.groupID); got != 1 {
		t.Fatalf("克隆失败应回滚提交记录，实际 %d 条", got)
	}
	groupDir := filepath.Join(e.store.Root(), "submissions", strconv.FormatInt(exp.ID, 10),
		strconv.FormatInt(e.groupID, 10))
	entries, err := os.ReadDir(groupDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != strconv.FormatInt(base.ID, 10) {
		t.Fatalf("失败的新提交目录应被清理，实际 %v", entries)
	}
	e.assertNoTempFiles(t)
	afterEntries, err := os.ReadDir(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterEntries) != len(beforeEntries) {
		t.Fatalf("基准目录不应被改动: before=%d after=%d", len(beforeEntries), len(afterEntries))
	}
	afterReport, err := os.ReadFile(filepath.Join(e.store.Root(), baseRow.ReportPath))
	if err != nil || string(afterReport) != string(baseReport) {
		t.Fatalf("基准报告内容应保持无损: %v", err)
	}
}

// TestIncrementalInheritedScoreReviewAndRetestLifecycle 验证继承分版本与批阅/重测交互：
// expected_run_seq=1 批阅成功；重测进行中旧序号返 40910；重测 SYSTEM_ERROR 保留继承来源且
// expected_run_seq=2 批阅固化 graded_run_seq=1；重测有效完成清空 score_inherited_from_id。
func TestIncrementalInheritedScoreReviewAndRetestLifecycle(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	baseID, baseScore := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if baseScore != 30 {
		t.Fatalf("基准应评测 30 分，实际 %.0f", baseScore)
	}

	v2Up := e.incrementalUpload(baseID)
	e.attachReport(t, v2Up, "%PDF-1.5\nv2 report", "v2.pdf")
	v2, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, v2Up)
	if err != nil {
		t.Fatalf("增量提交失败: %v", err)
	}
	if v2.ScoreInheritedFromID == nil || *v2.ScoreInheritedFromID != baseID || v2.RunSeq != 1 {
		t.Fatalf("v2 应继承 run_seq=1 并指向基准 %d: %+v", baseID, v2)
	}

	// expected_run_seq=1 批阅成功，固化 graded_run_seq=1 与继承客观分。
	reviewed, err := e.review.Review(e.ctx, e.staffID(), v2.ID, reviewInput(1, 10, 0))
	if err != nil {
		t.Fatalf("继承版本按 expected_run_seq=1 批阅应成功: %v", err)
	}
	if reviewed.GradedRunSeq == nil || *reviewed.GradedRunSeq != 1 ||
		reviewed.GradedAutoScore == nil || *reviewed.GradedAutoScore != 30 {
		t.Fatalf("批阅应固化 run_seq=1 与客观分 30: %+v", reviewed.SubmissionDTO)
	}

	// 重测开始后：run_seq=2，旧序号 1 保存返回 40910；在途期间保留继承来源。
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, v2.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	queued := e.reloadSubmission(t, v2.ID)
	if queued.TestStatus != model.TestStatusQueued || queued.RunSeq != 2 ||
		queued.ScoreInheritedFromID == nil || *queued.ScoreInheritedFromID != baseID {
		t.Fatalf("重测在途状态不正确: %+v", queued)
	}
	_, err = e.review.Review(e.ctx, e.staffID(), v2.ID, reviewInput(1, 11, 0))
	asAppError(t, err, response.CodeReviewStale)

	// 重测落入 SYSTEM_ERROR：保留 score_inherited_from_id 与历史有效分。
	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil || !ok {
		t.Fatalf("领取重测任务失败: ok=%v err=%v", ok, err)
	}
	if err := e.queue.WriteOutcome(e.ctx, judgeOutcomeSystemError(claimed)); err != nil {
		t.Fatalf("写回系统异常失败: %v", err)
	}
	failed := e.reloadSubmission(t, v2.ID)
	if failed.TestStatus != model.TestStatusSystemError || failed.RunSeq != 2 ||
		failed.ValidRunSeq == nil || *failed.ValidRunSeq != 1 ||
		failed.ScoreInheritedFromID == nil || *failed.ScoreInheritedFromID != baseID {
		t.Fatalf("系统异常后应保留继承来源与有效分: %+v", failed)
	}
	// expected_run_seq=2 批阅成功，graded_run_seq 仍固化有效评测序号 1。
	reviewedAgain, err := e.review.Review(e.ctx, e.staffID(), v2.ID, reviewInput(2, 12, 0))
	if err != nil {
		t.Fatalf("系统异常后按 expected_run_seq=2 批阅应成功: %v", err)
	}
	if reviewedAgain.GradedRunSeq == nil || *reviewedAgain.GradedRunSeq != 1 ||
		reviewedAgain.GradedAutoScore == nil || *reviewedAgain.GradedAutoScore != 30 {
		t.Fatalf("应固化有效评测序号 1 与客观分 30: %+v", reviewedAgain.SubmissionDTO)
	}
	if after := e.reloadSubmission(t, v2.ID); after.ScoreInheritedFromID == nil ||
		*after.ScoreInheritedFromID != baseID {
		t.Fatal("系统异常重测后不应清空 score_inherited_from_id")
	}

	// 重测有效完成：score_inherited_from_id 清空为 NULL。
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, v2.ID); err != nil {
		t.Fatalf("再次重测入队失败: %v", err)
	}
	e.runAll(t)
	completed := e.reloadSubmission(t, v2.ID)
	if completed.TestStatus != model.TestStatusPassed || completed.AutoScore != 30 ||
		completed.RunSeq != 3 || completed.ValidRunSeq == nil || *completed.ValidRunSeq != 3 {
		t.Fatalf("重测有效终态结果不正确: %+v", completed)
	}
	if completed.ScoreInheritedFromID != nil {
		t.Fatalf("有效重测完成后应清空 score_inherited_from_id，实际 %d", *completed.ScoreInheritedFromID)
	}
}

// TestIncrementalConcurrentSubmitAndRunJudge 验证暂停 Worker 时 Submit(base=v1) 与 RunJudge(v1)
// 严格串行无死锁：先入队则 Submit 返 40909；先继承则 RunJudge 正常后入队。
func TestIncrementalConcurrentSubmitAndRunJudge(t *testing.T) {
	t.Run("RunJudge先入队则Submit返40909", func(t *testing.T) {
		e := newJudgeEnv(t)
		exp := e.offlineExperiment(t)
		base := e.submitOffline(t, exp.ID, tenTablesCSV())
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
			t.Fatal(err)
		}
		e.runAll(t)

		sqlDB, err := e.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		holdTx, err := sqlDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holdTx.Rollback() }()
		if _, err := holdTx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
			t.Fatalf("持有实验行锁失败: %v", err)
		}

		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nconcurrent report", "new.pdf")
		wait, cleanup := e.signalOnExperimentLock(t)
		defer cleanup()
		result := make(chan error, 1)
		go func() {
			_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
			result <- err
		}()
		wait()

		// 在 Submit 等待实验行锁时先由 RunJudge 把基准入队。
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
			t.Fatalf("RunJudge 应先成功入队: %v", err)
		}
		if queued := e.reloadSubmission(t, base.ID); queued.TestStatus != model.TestStatusQueued ||
			queued.RunSeq != 2 {
			t.Fatalf("基准应已排队: %+v", queued)
		}
		if _, err := holdTx.Exec("COMMIT"); err != nil {
			t.Fatalf("释放实验行锁失败: %v", err)
		}
		select {
		case err := <-result:
			appErr := asAppError(t, err, response.CodeJudgeBusy)
			if !strings.Contains(appErr.Message, "排队或评测中") {
				t.Fatalf("在途基准应提示等待评测完成: %q", appErr.Message)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("并发场景发生死锁：Submit 未在锁释放后返回")
		}
		if got := e.countSubmissions(t, e.groupID); got != 1 {
			t.Fatalf("40909 时不得写入新提交，实际 %d", got)
		}
		e.assertNoTempFiles(t)
	})

	t.Run("Submit先继承RunJudge后入队", func(t *testing.T) {
		e := newJudgeEnv(t)
		exp := e.offlineExperiment(t)
		base := e.submitOffline(t, exp.ID, tenTablesCSV())
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
			t.Fatal(err)
		}
		e.runAll(t)

		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\ninherit first", "new.pdf")
		v2, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
		if err != nil {
			t.Fatalf("Submit 先执行应成功继承: %v", err)
		}
		if v2.ScoreInheritedFromID == nil || *v2.ScoreInheritedFromID != base.ID || v2.RunSeq != 1 {
			t.Fatalf("v2 应继承 base: %+v", v2)
		}
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
			t.Fatalf("随后 RunJudge 应可入队: %v", err)
		}
		baseAfter := e.reloadSubmission(t, base.ID)
		if baseAfter.TestStatus != model.TestStatusQueued || baseAfter.RunSeq != 2 {
			t.Fatalf("基准应进入排队: %+v", baseAfter)
		}
		v2After := e.reloadSubmission(t, v2.ID)
		if v2After.ScoreInheritedFromID == nil || *v2After.ScoreInheritedFromID != base.ID ||
			v2After.TestStatus != model.TestStatusPassed || v2After.RunSeq != 1 {
			t.Fatalf("v2 继承快照不应受基准后续入队影响: %+v", v2After)
		}
	})
}

// TestIncrementalSubmitInheritsLatestScoreAfterRetest 验证重测在 Submit 取得实验行锁前完成时，
// Submit 继承锁内最新成绩而非事务外预读的过期 basePre。
func TestIncrementalSubmitInheritsLatestScoreAfterRetest(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.seedStaticClickHouseEnv(t)
	fake := newFakeClickHouse(t)
	e.useFakeClickHouse(t, fake)
	var cnt atomic.Value
	cnt.Store("0")
	fake.setHandler(func(sql string) (int, string) {
		if strings.Contains(sql, "SELECT 1 AS ok") {
			return 200, `{"ok":1}`
		}
		return 200, `{"cnt":"` + cnt.Load().(string) + `"}`
	})

	base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.onlineBaseUpload(t))
	if err != nil {
		t.Fatalf("在线基准提交失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
		t.Fatalf("基准入队失败: %v", err)
	}
	e.runAll(t)
	baseRow := e.reloadSubmission(t, base.ID)
	if baseRow.TestStatus == model.TestStatusPassed || baseRow.AutoScore != 10 {
		t.Fatalf("基准初始应仅得水印分 10，实际 %s/%.0f", baseRow.TestStatus, baseRow.AutoScore)
	}

	sqlDB, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	holdTx, err := sqlDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holdTx.Rollback() }()
	if _, err := holdTx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
		t.Fatalf("持有实验行锁失败: %v", err)
	}

	up := e.incrementalUpload(base.ID)
	e.attachReport(t, up, "%PDF-1.5\nlatest score", "new.pdf")
	wait, cleanup := e.signalOnExperimentLock(t)
	defer cleanup()
	result := make(chan error, 1)
	var v2 *SubmissionDTO
	go func() {
		dto, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
		v2 = dto
		result <- err
	}()
	wait()

	// 事务外预读 basePre 已完成（旧分 10）；此刻把基准重测为 30 分再释放实验行锁。
	cnt.Store("10")
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, base.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	e.runAll(t)
	retested := e.reloadSubmission(t, base.ID)
	if retested.TestStatus != model.TestStatusPassed || retested.AutoScore != 30 ||
		retested.RunSeq != 2 || retested.ValidRunSeq == nil || *retested.ValidRunSeq != 2 {
		t.Fatalf("锁外重测应更新为 30 分: %+v", retested)
	}
	if _, err := holdTx.Exec("COMMIT"); err != nil {
		t.Fatalf("释放实验行锁失败: %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("锁内应继承最新成绩并成功: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Submit 在锁释放后未返回")
	}
	if v2 == nil {
		t.Fatal("缺少增量提交响应")
	}
	if v2.AutoScore != 30 || v2.ScoreInheritedFromID == nil || *v2.ScoreInheritedFromID != base.ID ||
		v2.TestStatus != model.TestStatusPassed || v2.RunSeq != 1 ||
		v2.ValidRunSeq == nil || *v2.ValidRunSeq != 1 {
		t.Fatalf("应继承锁内最新成绩 30 而非过期 basePre 10: %+v", v2)
	}
	total := 0.0
	for _, item := range v2.ValidationResults {
		total += item.Awarded
	}
	if total != 30 {
		t.Fatalf("应继承最新完整评测明细（合计 30），实际 %.0f %+v", total, v2.ValidationResults)
	}
	if stored := e.reloadSubmission(t, v2.ID); stored.ScoreInheritedFromID == nil ||
		*stored.ScoreInheritedFromID != base.ID || stored.AutoScore != 30 {
		t.Fatalf("落库继承字段不正确: %+v", stored)
	}
}

// TestDiffSubmissionChangesOrdering 验证增量改动字段固定顺序、离线 CSV 槽位按字典序排序，
// 纯人工不统计模式/水印/凭据/CSV 维度。
func TestDiffSubmissionChangesOrdering(t *testing.T) {
	changed, eval := diffSubmissionChanges(nil, &SubmissionSpecDTO{}, model.EvalModeOffline, &SubmissionUpload{})
	if len(changed) != 0 || !eval {
		t.Fatalf("全新提交应返回空改动与 evalChanged=true: %v/%v", changed, eval)
	}

	base := &model.Submission{UsedEvalMode: model.EvalModeOffline}
	up := &SubmissionUpload{
		Report: &filestore.Saved{Size: 1}, Code: &filestore.Saved{Size: 1},
		Watermark: &filestore.Saved{Size: 1},
		OfflineCSV: map[string]*filestore.Saved{
			"zeta":  {Size: 1},
			"alpha": {Size: 1},
		},
	}
	changed, eval = diffSubmissionChanges(base, &SubmissionSpecDTO{}, model.EvalModeOffline, up)
	want := []string{"report", "code", "watermark", "csv:alpha", "csv:zeta"}
	if !eval || len(changed) != len(want) {
		t.Fatalf("离线混合改动不正确: %v (eval=%v)", changed, eval)
	}
	for i := range want {
		if changed[i] != want[i] {
			t.Fatalf("改动字段顺序不正确: got=%v want=%v", changed, want)
		}
	}

	onlineUp := &SubmissionUpload{
		Report: &filestore.Saved{Size: 1}, Watermark: &filestore.Saved{Size: 1},
		CHAuthProvided: true, CHDatabase: "db", CHUsername: "user",
	}
	changed, eval = diffSubmissionChanges(base, &SubmissionSpecDTO{}, model.EvalModeOnline, onlineUp)
	wantOnline := []string{"report", "mode", "watermark", "ch_auth"}
	if !eval || len(changed) != len(wantOnline) {
		t.Fatalf("在线切换改动不正确: %v (eval=%v)", changed, eval)
	}
	for i := range wantOnline {
		if changed[i] != wantOnline[i] {
			t.Fatalf("在线改动顺序不正确: got=%v want=%v", changed, wantOnline)
		}
	}

	pureUp := &SubmissionUpload{Report: &filestore.Saved{Size: 1}, Watermark: &filestore.Saved{Size: 1},
		OfflineCSV: map[string]*filestore.Saved{"alpha": {Size: 1}}}
	changed, eval = diffSubmissionChanges(base, &SubmissionSpecDTO{PureManual: true}, model.EvalModeOffline, pureUp)
	if eval || len(changed) != 1 || changed[0] != "report" {
		t.Fatalf("纯人工只应统计报告/源码改动: %v (eval=%v)", changed, eval)
	}
}

// TestIncrementalSubmitConcurrentRuleChanges 验证事务外预解析后并发切换纯人工、改为不支持模式、
// 新增已存在旧文件的槽位时，锁内复核返回 40903 且不持锁读取文件。
func TestIncrementalSubmitConcurrentRuleChanges(t *testing.T) {
	t.Run("并发切换纯人工", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		sqlDB, err := e.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		holdTx, err := sqlDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holdTx.Rollback() }()
		if _, err := holdTx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
			t.Fatal(err)
		}
		up := e.upload(t)
		wait, cleanup := e.signalOnExperimentLock(t)
		defer cleanup()
		result := make(chan error, 1)
		go func() {
			_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
			result <- err
		}()
		wait()
		if _, err := holdTx.Exec("UPDATE experiments SET test_unit_id = NULL, auto_max_score = 0 WHERE id = $1",
			exp.ID); err != nil {
			t.Fatalf("并发切换纯人工失败: %v", err)
		}
		if _, err := holdTx.Exec("COMMIT"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			appErr := asAppError(t, err, response.CodeOwnershipConflict)
			if !strings.Contains(appErr.Message, "实验评测模式已变更") {
				t.Fatalf("应返回 40903 模式变更提示，实际 %q", appErr.Message)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("并发纯人工切换后 Submit 未返回")
		}
		if got := e.countSubmissions(t, e.groupID); got != 0 {
			t.Fatalf("模式变更失败不得写入提交，实际 %d", got)
		}
		e.assertNoTempFiles(t)
	})

	t.Run("并发改为不支持模式", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		sqlDB, err := e.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		holdTx, err := sqlDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holdTx.Rollback() }()
		if _, err := holdTx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
			t.Fatal(err)
		}
		up := e.upload(t)
		wait, cleanup := e.signalOnExperimentLock(t)
		defer cleanup()
		result := make(chan error, 1)
		go func() {
			_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
			result <- err
		}()
		wait()
		if _, err := holdTx.Exec("UPDATE experiments SET eval_mode = 'ONLINE' WHERE id = $1", exp.ID); err != nil {
			t.Fatalf("并发切换评测模式失败: %v", err)
		}
		if _, err := holdTx.Exec("COMMIT"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			appErr := asAppError(t, err, response.CodeOwnershipConflict)
			if !strings.Contains(appErr.Message, "实验评测模式已变更") {
				t.Fatalf("应返回 40903 模式变更提示，实际 %q", appErr.Message)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("并发模式切换后 Submit 未返回")
		}
		if got := e.countSubmissions(t, e.groupID); got != 0 {
			t.Fatalf("模式不支持失败不得写入提交，实际 %d", got)
		}
		e.assertNoTempFiles(t)
	})

	t.Run("并发新增已存在旧文件槽位", func(t *testing.T) {
		e := newSubmissionEnv(t)
		exp := e.offlineExperiment(t)
		base, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
		if err != nil {
			t.Fatal(err)
		}
		// 基准离线文件里预先存在同名槽位文件，但当前规则未声明该槽位。
		baseRow := e.reloadSubmission(t, base.ID)
		baseRow.OfflineFiles["extra_summary"] = model.OfflineFile{
			Path: filepath.Join("submissions", strconv.FormatInt(exp.ID, 10),
				strconv.FormatInt(e.groupID, 10), strconv.FormatInt(base.ID, 10), "csv_extra_summary.csv"),
			Filename: "extra.csv", Size: 321,
		}
		rawFiles, err := json.Marshal(baseRow.OfflineFiles)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.db.Exec("UPDATE submissions SET offline_files = ?::jsonb WHERE id = ?",
			string(rawFiles), base.ID).Error; err != nil {
			t.Fatal(err)
		}

		sqlDB, err := e.db.DB()
		if err != nil {
			t.Fatal(err)
		}
		holdTx, err := sqlDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holdTx.Rollback() }()
		if _, err := holdTx.Exec("SELECT id FROM experiments WHERE id = $1 FOR UPDATE", exp.ID); err != nil {
			t.Fatal(err)
		}
		up := e.incrementalUpload(base.ID)
		e.attachReport(t, up, "%PDF-1.5\nconcurrent slot", "new.pdf")
		wait, cleanup := e.signalOnExperimentLock(t)
		defer cleanup()
		result := make(chan error, 1)
		go func() {
			_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, e.groupID, up)
			result <- err
		}()
		wait()
		// 预解析完成后规则新增 required 槽位 extra_summary（基准存在同名旧文件但未被预解析）。
		updated := rulePayload(20)
		updated.OfflineSlotsAndRules.Slots = append(updated.OfflineSlotsAndRules.Slots, judge.OfflineSlot{
			SlotKey: "extra_summary", Filename: "extra.csv", TableName: "extra_summary",
			Required: true, MaxRows: 500,
			Columns: []judge.OfflineColumn{{Name: "table_name", Type: "TEXT", Required: true}},
		})
		offlineRaw, err := json.Marshal(updated.OfflineSlotsAndRules)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.db.Exec("UPDATE test_units SET offline_slots_and_rules = ?::jsonb, version = version + 1 WHERE id = ?",
			string(offlineRaw), *exp.TestUnitID).Error; err != nil {
			t.Fatalf("并发新增规则槽位失败: %v", err)
		}
		if _, err := holdTx.Exec("COMMIT"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			appErr := asAppError(t, err, response.CodeOwnershipConflict)
			if !strings.Contains(appErr.Message, "评测规则已更新") {
				t.Fatalf("应返回 40903 规则更新提示，实际 %q", appErr.Message)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("并发新增槽位后 Submit 未返回")
		}
		if got := e.countSubmissions(t, e.groupID); got != 1 {
			t.Fatalf("规则并发变化失败不得写入新提交，实际 %d", got)
		}
		e.assertNoTempFiles(t)
	})
}
