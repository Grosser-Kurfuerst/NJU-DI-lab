package service

import (
	"context"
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

// TestOnlineSubmitReusesTransactionConnection 验证在线提交在持锁事务内不再申请额外连接。
// 未复用事务连接时，连接池上限等于并发事务数会让所有提交互相等待同一批连接而死锁。
func TestOnlineSubmitReusesTransactionConnection(t *testing.T) {
	for _, poolSize := range []int{1, 3} {
		t.Run(fmt.Sprintf("连接池上限%d并发%d", poolSize, 3), func(t *testing.T) {
			e := newPoolEnv(t, 3)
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
			errCh := make(chan error, len(e.userIDs))
			for i := range e.userIDs {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start // 同步屏障：尽量让所有事务同时起跑
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					_, err := e.subs.Submit(ctx, e.userIDs[idx], e.expID, e.groupIDs[idx], e.onlineUpload(t))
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
