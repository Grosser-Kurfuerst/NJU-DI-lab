package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/testutil"
)

// poolEnv 是多小组在线提交场景的夹具，用于连接池饱和回归测试。
type poolEnv struct {
	db       *gorm.DB
	subs     *SubmissionService
	store    *filestore.Store
	userIDs  []int64
	groupIDs []int64
	expID    int64
}

// newPoolEnv 创建 groups 个独立小组（每个小组都有静态 ClickHouse 端点）并绑定同一实验。
func newPoolEnv(t *testing.T, groups int) *poolEnv {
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
	exps := NewExperimentService(db, store, subs, 1<<20, 2<<20)
	units := NewTestUnitService(db)
	ctx := context.Background()

	host := model.LabHost{
		Name: "pool-host", IP: "127.0.0.1", PublicIP: "127.0.0.1", DockerPort: 2376,
		Managed: false, MaxGroups: groups + 1, CPULimitCores: 4, MemoryLimitMB: 4096, Enabled: true,
	}
	if err := db.Create(&host).Error; err != nil {
		t.Fatalf("创建静态宿主机失败: %v", err)
	}

	env := &poolEnv{db: db, subs: subs, store: store}
	now := time.Now()
	for i := 0; i < groups; i++ {
		user := model.User{
			StudentID: fmt.Sprintf("s%03d", i+1), RealName: fmt.Sprintf("学生%d", i+1),
			Username: fmt.Sprintf("s%03d", i+1), PasswordHash: strPtr("hash"),
			AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := db.Create(&user).Error; err != nil {
			t.Fatalf("创建用户失败: %v", err)
		}
		group := model.LabGroup{GroupNo: i + 1, Name: fmt.Sprintf("第%d组", i+1), ExpectedWatermarks: []string{}}
		if err := db.Create(&group).Error; err != nil {
			t.Fatalf("创建小组失败: %v", err)
		}
		if err := db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: user.ID}).Error; err != nil {
			t.Fatalf("加入小组失败: %v", err)
		}
		groupEnv := model.GroupEnvironment{
			GroupID: group.ID, HostID: host.ID, BasePort: 20020 + i*20, PortConfigVersion: 1,
			SSHUser: "student", PortMappings: []model.PortMapping{}, Status: model.EnvStaticOnly,
			StaticOverride: &model.StaticOverride{
				SSHHost: "127.0.0.1", SSHPort: 20022 + i*20, SSHUser: "student",
				CHHTTPHost: "127.0.0.1", CHHTTPPort: 28123 + i, CHTCPPort: 29000 + i,
			},
		}
		if err := db.Create(&groupEnv).Error; err != nil {
			t.Fatalf("创建静态环境失败: %v", err)
		}
		env.userIDs = append(env.userIDs, user.ID)
		env.groupIDs = append(env.groupIDs, group.ID)
	}

	unit, err := units.Create(ctx, TestUnitInput{Payload: rulePayload(20), Description: "池化测试"})
	if err != nil {
		t.Fatalf("创建规则失败: %v", err)
	}
	exp, err := exps.Create(ctx, ExperimentInput{
		Category: "阶段四", Title: "池化实验", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40,
	})
	if err != nil {
		t.Fatalf("创建实验失败: %v", err)
	}
	if err := units.BindExperiment(ctx, exp.ID, &unit.ID); err != nil {
		t.Fatalf("绑定规则失败: %v", err)
	}
	env.expID = exp.ID
	return env
}

// onlineUpload 构造一份在线提交（无离线 CSV）。
func (e *poolEnv) onlineUpload(t *testing.T) *SubmissionUpload {
	t.Helper()
	save := func(content, ext string) *filestore.Saved {
		saved, err := e.store.SaveTemp(strings.NewReader(content), 1<<20, ext, nil)
		if err != nil {
			t.Fatalf("写入临时文件失败: %v", err)
		}
		return saved
	}
	return &SubmissionUpload{
		UsedEvalMode:   model.EvalModeOnline,
		CHDatabase:     "di_lab",
		CHUsername:     "default",
		CHPassword:     "secret",
		Report:         save("%PDF-1.4\nreport", ".pdf"),
		ReportName:     "报告.pdf",
		Code:           save("PK\x03\x04code", ".zip"),
		CodeName:       "code.zip",
		Watermark:      save("wm-a\n", ".txt"),
		OfflineCSV:     map[string]*filestore.Saved{},
		OfflineCSVName: map[string]string{},
	}
}

// seedReviewedFinalForPool 在第 0 组写入一条已批阅正式版：批阅时客观分 20、主观分 10，
// 另将本提交实时分置为 30，使并发提交时事务内必须执行 bestObjectiveScoresTx 才能算出 30+10=40。
func seedReviewedFinalForPool(t *testing.T, e *poolEnv) (int64, float64) {
	t.Helper()
	dto, err := e.subs.Submit(context.Background(), e.userIDs[0], e.expID, e.groupIDs[0], e.onlineUpload(t))
	if err != nil {
		t.Fatalf("准备已批阅正式版提交失败: %v", err)
	}
	var user model.User
	if err := e.db.First(&user, e.userIDs[0]).Error; err != nil {
		t.Fatalf("读取用户失败: %v", err)
	}
	snapshot, err := json.Marshal([]model.MemberSnapshot{{
		UserID: user.ID, StudentID: user.StudentID, RealName: user.RealName, Weight: 1, Offset: 0,
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := e.db.Exec(`UPDATE submissions
		SET is_final = TRUE, final_manual_selected = TRUE, reviewed_at = ?,
		    graded_auto_score = 20, manual_score = 10, bonus_score = 0,
		    member_snapshot = ?::jsonb,
		    auto_score = 30, test_status = 'PASSED', run_seq = 1, valid_run_seq = 1, valid_judged_at = ?
		WHERE id = ?`, now, string(snapshot), now, dto.ID).Error; err != nil {
		t.Fatalf("写入已批阅正式版失败: %v", err)
	}
	return dto.ID, 10
}

// TestOnlineSubmitReusesTransactionConnection 验证在线提交在持锁事务内不再申请额外连接。
// 未复用事务连接时，连接池上限等于并发事务数（含已批阅正式版触发 bestObjectiveScoresTx）会互相等待同一批连接而死锁。
func TestOnlineSubmitReusesTransactionConnection(t *testing.T) {
	for _, poolSize := range []int{1, 3} {
		t.Run(fmt.Sprintf("连接池上限%d并发%d", poolSize, 3), func(t *testing.T) {
			e := newPoolEnv(t, 3)
			reviewedID, reviewedManual := seedReviewedFinalForPool(t, e)
			sqlDB, err := e.db.DB()
			if err != nil {
				t.Fatalf("获取连接池失败: %v", err)
			}
			sqlDB.SetMaxOpenConns(poolSize)
			sqlDB.SetMaxIdleConns(poolSize)
			t.Cleanup(func() {
				sqlDB.SetMaxOpenConns(40)
				sqlDB.SetMaxIdleConns(20)
			})

			start := make(chan struct{})
			var wg sync.WaitGroup
			results := make([]*SubmissionDTO, len(e.userIDs))
			errCh := make(chan error, len(e.userIDs))
			for i := range e.userIDs {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start // 同步屏障：尽量让所有事务同时起跑
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					dto, err := e.subs.Submit(ctx, e.userIDs[idx], e.expID, e.groupIDs[idx], e.onlineUpload(t))
					if err == nil {
						results[idx] = dto
					}
					errCh <- err
				}(i)
			}
			close(start)
			wg.Wait()
			close(errCh)
			for err := range errCh {
				if err != nil {
					t.Fatalf("并发在线提交失败（连接池上限 %d）: %v", poolSize, err)
				}
			}

			// 第 0 组带已批阅正式版：事务内执行 bestObjectiveScoresTx 取最高有效分 30 + 主观 10 = 40。
			got := results[0]
			if got == nil || got.MyFinalScore == nil || *got.MyFinalScore != 30+reviewedManual {
				t.Fatalf("已批阅小组提交响应应返回 40（最高客观 30 + 主观 10），实际 %+v", got)
			}
			var reviewed model.Submission
			if err := e.db.First(&reviewed, reviewedID).Error; err != nil {
				t.Fatal(err)
			}
			if reviewed.GradedAutoScore == nil || *reviewed.GradedAutoScore != 20 {
				t.Fatalf("批阅时客观分快照应保持 20: %+v", reviewed)
			}

			var finals int64
			if err := e.db.Model(&model.Submission{}).
				Where("experiment_id = ? AND is_final = TRUE", e.expID).Count(&finals).Error; err != nil {
				t.Fatal(err)
			}
			if finals != int64(len(e.userIDs)) {
				t.Fatalf("每个小组各自应有 1 条正式版，实际 %d", finals)
			}
		})
	}
}

// TestIncrementalSubmitReusesTransactionConnection 验证连接池上限为 1 时增量提交
// （预读基准、锁内读取基准/规则/复用凭据、克隆文件、成绩折算）全程复用事务连接不死锁。
func TestIncrementalSubmitReusesTransactionConnection(t *testing.T) {
	e := newPoolEnv(t, 1)
	base, err := e.subs.Submit(context.Background(), e.userIDs[0], e.expID, e.groupIDs[0], e.onlineUpload(t))
	if err != nil {
		t.Fatalf("在线基准提交失败: %v", err)
	}
	var exp model.Experiment
	if err := e.db.First(&exp, e.expID).Error; err != nil {
		t.Fatal(err)
	}
	if exp.TestUnitID == nil {
		t.Fatal("实验未绑定规则")
	}
	var unit model.TestUnit
	if err := e.db.First(&unit, *exp.TestUnitID).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := e.db.Exec(`UPDATE submissions
		SET test_status = 'PASSED', auto_score = 25, validation_results = '[]'::jsonb,
		    run_seq = 1, valid_run_seq = 1, judged_at = ?, valid_judged_at = ?,
		    test_unit_id = ?, test_unit_version = ?, watermark_snapshot = '[]'::jsonb,
		    last_error = ''
		WHERE id = ?`, now, now, unit.ID, unit.Version, base.ID).Error; err != nil {
		t.Fatalf("写入基准有效终态失败: %v", err)
	}

	sqlDB, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	t.Cleanup(func() {
		sqlDB.SetMaxOpenConns(40)
		sqlDB.SetMaxIdleConns(20)
	})

	saved, err := e.store.SaveTemp(strings.NewReader("%PDF-1.5\nincremental"), 1<<20, ".pdf", nil)
	if err != nil {
		t.Fatal(err)
	}
	up := &SubmissionUpload{
		BaseSubmissionID: &base.ID,
		Report:           saved,
		ReportName:       "new.pdf",
		OfflineCSV:       map[string]*filestore.Saved{},
		OfflineCSVName:   map[string]string{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dto, err := e.subs.Submit(ctx, e.userIDs[0], e.expID, e.groupIDs[0], up)
	if err != nil {
		t.Fatalf("连接池上限为 1 时增量提交失败（疑似申请额外连接死锁）: %v", err)
	}
	if dto.BaseSubmissionID == nil || *dto.BaseSubmissionID != base.ID ||
		dto.ScoreInheritedFromID == nil || *dto.ScoreInheritedFromID != base.ID ||
		dto.RunSeq != 1 || dto.ValidRunSeq == nil || *dto.ValidRunSeq != 1 ||
		dto.AutoScore != 25 || dto.TestStatus != model.TestStatusPassed ||
		dto.UsedEvalMode != model.EvalModeOnline || !dto.HasCHAuth {
		t.Fatalf("单连接池增量提交结果不正确: %+v", dto)
	}
}
