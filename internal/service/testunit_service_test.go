package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
	"njudilab/internal/testutil"
)

// testUnitEnv 组装规则单元与实验服务，共用真实 PostgreSQL 16 schema。
type testUnitEnv struct {
	db    *gorm.DB
	units *TestUnitService
	exps  *ExperimentService
	ctx   context.Context
}

func newTestUnitEnv(t *testing.T) *testUnitEnv {
	t.Helper()
	db := testutil.NewDB(t)
	store, err := filestore.New(t.TempDir())
	if err != nil {
		t.Fatalf("初始化文件存储失败: %v", err)
	}
	return &testUnitEnv{
		db:    db,
		units: NewTestUnitService(db),
		exps:  NewExperimentService(db, store, nil, 1<<20, 1<<20),
		ctx:   context.Background(),
	}
}

// rulePayload 构造水印 10 分 + 一条 SQL 检查项（在线离线同构）的规则集合。
func rulePayload(ruleScore float64) judge.TestUnitPayload {
	rule := judge.CheckRule{
		CheckID: "tables_nonempty_count", Title: "离线表存在且非空核验", Score: ruleScore,
		SQL:       "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary",
		Assertion: judge.Assertion{Op: judge.OpEq, Column: "cnt", Expected: float64(10)},
	}
	return judge.TestUnitPayload{
		ExpectedTables: []string{"pri_cust_contact_info"},
		WatermarkRule: judge.WatermarkRule{
			CheckID: "wm_group_verify", Title: "Kafka 专属水印核验", Score: 10,
		},
		OnlineRules: []judge.CheckRule{{
			CheckID: "tables_nonempty_count", Title: "离线表存在且非空核验", Score: ruleScore,
			SQL:       "SELECT count() AS cnt FROM system.tables",
			Assertion: judge.Assertion{Op: judge.OpEq, Column: "cnt", Expected: float64(10)},
		}},
		OfflineSlotsAndRules: judge.OfflineConfig{
			Slots: []judge.OfflineSlot{{
				SlotKey: "tables_summary", Filename: "tables_summary.csv", TableName: "tables_summary",
				Required: true, MaxRows: 500,
				Columns: []judge.OfflineColumn{{Name: "table_name", Type: "TEXT", Required: true}},
			}},
			Rules: []judge.CheckRule{rule},
		},
	}
}

func (e *testUnitEnv) createUnit(t *testing.T, payload judge.TestUnitPayload, description string) *TestUnitDTO {
	t.Helper()
	dto, err := e.units.Create(e.ctx, TestUnitInput{Description: description, Payload: payload})
	if err != nil {
		t.Fatalf("创建规则单元失败: %v", err)
	}
	return dto
}

func (e *testUnitEnv) createExperiment(t *testing.T, evalMode string, autoMaxScore float64) *ExperimentDetailDTO {
	t.Helper()
	dto, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "作业三", EvalMode: evalMode,
		AutoMaxScore: autoMaxScore, ManualMaxScore: 40,
	})
	if err != nil {
		t.Fatalf("创建实验失败: %v", err)
	}
	return dto
}

func (e *testUnitEnv) snapshotCount(t *testing.T, unitID int64) int64 {
	t.Helper()
	var count int64
	if err := e.db.Model(&model.TestUnitSnapshot{}).Where("test_unit_id = ?", unitID).Count(&count).Error; err != nil {
		t.Fatalf("统计快照失败: %v", err)
	}
	return count
}

func (e *testUnitEnv) snapshot(t *testing.T, unitID int64, version int) model.TestUnitSnapshot {
	t.Helper()
	var snap model.TestUnitSnapshot
	err := e.db.Where("test_unit_id = ? AND version = ?", unitID, version).First(&snap).Error
	if err != nil {
		t.Fatalf("读取快照 v%d 失败: %v", version, err)
	}
	return snap
}

func asAppError(t *testing.T, err error, wantCode int) *response.AppError {
	t.Helper()
	var appErr *response.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("应返回业务错误 %d，实际 %v", wantCode, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("业务码应为 %d，实际 %d（%s）", wantCode, appErr.Code, appErr.Message)
	}
	return appErr
}

func conflictExperimentIDs(t *testing.T, appErr *response.AppError) []int64 {
	t.Helper()
	details, ok := appErr.Details.(map[string]any)
	if !ok {
		t.Fatalf("错误明细应包含冲突实验，实际 %#v", appErr.Details)
	}
	ids, ok := details["conflicting_experiment_ids"].([]int64)
	if !ok {
		t.Fatalf("conflicting_experiment_ids 类型不正确: %#v", details["conflicting_experiment_ids"])
	}
	return ids
}

func TestTestUnitCreateWritesFirstSnapshot(t *testing.T) {
	e := newTestUnitEnv(t)
	dto := e.createUnit(t, rulePayload(20), "典型作业")

	if dto.Version != 1 {
		t.Fatalf("首版版本号应为 1，实际 %d", dto.Version)
	}
	if dto.TotalScore != 30 {
		t.Fatalf("总分应为 30，实际 %v", dto.TotalScore)
	}
	if len(dto.BoundExperimentIDs) != 0 {
		t.Fatalf("新建规则不应绑定实验: %+v", dto.BoundExperimentIDs)
	}
	if dto.Payload.WatermarkRule.MatchMode != judge.WatermarkMatchLine {
		t.Fatalf("快照应固化归一化后的水印匹配模式，实际 %q", dto.Payload.WatermarkRule.MatchMode)
	}
	if count := e.snapshotCount(t, dto.ID); count != 1 {
		t.Fatalf("首版应写入 1 份快照，实际 %d", count)
	}
	snap := e.snapshot(t, dto.ID, 1)
	if snap.Payload.Version != 1 || snap.Payload.TotalScore() != 30 {
		t.Fatalf("快照内容不正确: %+v", snap.Payload)
	}
}

func TestTestUnitUpdateIncrementsVersionWithoutOverwritingSnapshot(t *testing.T) {
	e := newTestUnitEnv(t)
	created := e.createUnit(t, rulePayload(20), "典型作业")

	updated, err := e.units.Update(e.ctx, created.ID, TestUnitInput{
		Description: "典型作业（提分）", Payload: rulePayload(30),
	})
	if err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	if updated.Version != 2 || updated.TotalScore != 40 {
		t.Fatalf("更新后版本/总分不正确: version=%d total=%v", updated.Version, updated.TotalScore)
	}
	if updated.Description != "典型作业（提分）" {
		t.Fatalf("描述未更新: %q", updated.Description)
	}
	if count := e.snapshotCount(t, created.ID); count != 2 {
		t.Fatalf("两次发布应保留 2 份不可变快照，实际 %d", count)
	}
	if got := e.snapshot(t, created.ID, 1).Payload.OnlineRules[0].Score; got != 20 {
		t.Fatalf("首版快照被后续编辑覆盖: %v", got)
	}
	if got := e.snapshot(t, created.ID, 2).Payload.OnlineRules[0].Score; got != 30 {
		t.Fatalf("新版本快照内容不正确: %v", got)
	}
}

func TestTestUnitUpdateRejectedWhenBoundExperimentIncompatible(t *testing.T) {
	e := newTestUnitEnv(t)
	unit := e.createUnit(t, rulePayload(20), "典型作业")
	exp := e.createExperiment(t, model.EvalModeBoth, 30)
	offlineExp := e.createExperiment(t, model.EvalModeOffline, 30)
	for _, id := range []int64{exp.ID, offlineExp.ID} {
		if err := e.units.BindExperiment(e.ctx, id, &unit.ID); err != nil {
			t.Fatalf("绑定规则失败: %v", err)
		}
	}
	// 满分不一致时两个实验都冲突，冲突明细应逐一列出。
	_, err := e.units.Update(e.ctx, unit.ID, TestUnitInput{Payload: rulePayload(30)})
	appErr := asAppError(t, err, response.CodeBadRequest)
	ids := conflictExperimentIDs(t, appErr)
	if len(ids) != 2 || ids[0] != exp.ID || ids[1] != offlineExp.ID {
		t.Fatalf("冲突明细应列出两个实验 [%d %d]，实际 %+v", exp.ID, offlineExp.ID, ids)
	}

	// 仅双模实验冲突时，兼容的离线实验不得出现在冲突明细中。
	offlineOnlyRules := rulePayload(20)
	offlineOnlyRules.OnlineRules = nil
	_, err = e.units.Update(e.ctx, unit.ID, TestUnitInput{Payload: offlineOnlyRules})
	appErr = asAppError(t, err, response.CodeBadRequest)
	ids = conflictExperimentIDs(t, appErr)
	if len(ids) != 1 || ids[0] != exp.ID {
		t.Fatalf("应只指明冲突的双模实验 %d，实际 %+v", exp.ID, ids)
	}
	if !strings.Contains(appErr.Message, "双模") {
		t.Fatalf("应提示双模规则缺少离线检查项，实际 %q", appErr.Message)
	}

	var unitRow model.TestUnit
	if err := e.db.First(&unitRow, unit.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unitRow.Version != 1 {
		t.Fatalf("校验失败不得递增版本，实际 %d", unitRow.Version)
	}
	if count := e.snapshotCount(t, unit.ID); count != 1 {
		t.Fatalf("校验失败不得写入快照，实际 %d 份", count)
	}
}

func TestBindExperimentValidatesModeAndScore(t *testing.T) {
	e := newTestUnitEnv(t)
	bothUnit := e.createUnit(t, rulePayload(20), "双模规则")
	bothExp := e.createExperiment(t, model.EvalModeBoth, 30)

	if err := e.units.BindExperiment(e.ctx, bothExp.ID, &bothUnit.ID); err != nil {
		t.Fatalf("满分与模式一致时应绑定成功: %v", err)
	}
	var bound model.Experiment
	if err := e.db.First(&bound, bothExp.ID).Error; err != nil {
		t.Fatal(err)
	}
	if bound.TestUnitID == nil || *bound.TestUnitID != bothUnit.ID {
		t.Fatalf("实验未绑定到规则单元: %+v", bound.TestUnitID)
	}

	// 满分不一致拒绝绑定。
	mismatchExp := e.createExperiment(t, model.EvalModeBoth, 40)
	err := e.units.BindExperiment(e.ctx, mismatchExp.ID, &bothUnit.ID)
	if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "满分") {
		t.Fatalf("应提示满分不一致，实际 %q", appErr.Message)
	}

	// 单模式实验与缺该模式检查项的规则不兼容。
	offlineOnly := rulePayload(20)
	offlineOnly.OnlineRules = nil
	offlineUnit := e.createUnit(t, offlineOnly, "仅离线规则")
	onlineExp := e.createExperiment(t, model.EvalModeOnline, 30)
	err = e.units.BindExperiment(e.ctx, onlineExp.ID, &offlineUnit.ID)
	if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "在线检查项") {
		t.Fatalf("应提示缺少在线检查项，实际 %q", appErr.Message)
	}
	offlineExp := e.createExperiment(t, model.EvalModeOffline, 30)
	if err := e.units.BindExperiment(e.ctx, offlineExp.ID, &offlineUnit.ID); err != nil {
		t.Fatalf("仅离线实验绑定仅离线规则应成功: %v", err)
	}
	onlineOnly := rulePayload(20)
	onlineOnly.OfflineSlotsAndRules.Rules = nil
	onlineOnly.OfflineSlotsAndRules.Slots = nil
	onlineUnit := e.createUnit(t, onlineOnly, "仅在线规则")
	if err := e.units.BindExperiment(e.ctx, offlineExp.ID, &onlineUnit.ID); err == nil {
		t.Fatal("仅离线实验不得绑定仅在线规则")
	}

	// 绑定不存在的规则返回 404。
	missing := int64(999999)
	asAppError(t, e.units.BindExperiment(e.ctx, bothExp.ID, &missing), response.CodeNotFound)
	// 实验不存在同样 404。
	asAppError(t, e.units.BindExperiment(e.ctx, 888888, &bothUnit.ID), response.CodeNotFound)

	// 解绑。
	if err := e.units.BindExperiment(e.ctx, bothExp.ID, nil); err != nil {
		t.Fatalf("解绑失败: %v", err)
	}
	if err := e.db.First(&bound, bothExp.ID).Error; err != nil {
		t.Fatal(err)
	}
	if bound.TestUnitID != nil {
		t.Fatalf("解绑后 test_unit_id 应为 NULL，实际 %+v", bound.TestUnitID)
	}
}

func TestExperimentUpdateRechecksBoundRules(t *testing.T) {
	e := newTestUnitEnv(t)
	unit := e.createUnit(t, rulePayload(20), "典型作业")
	exp := e.createExperiment(t, model.EvalModeBoth, 30)
	if err := e.units.BindExperiment(e.ctx, exp.ID, &unit.ID); err != nil {
		t.Fatalf("绑定规则失败: %v", err)
	}

	update := func(autoMaxScore float64, evalMode string) error {
		_, err := e.exps.Update(e.ctx, exp.ID, ExperimentInput{
			Category: "阶段四", Title: "作业三", EvalMode: evalMode,
			AutoMaxScore: autoMaxScore, ManualMaxScore: 40,
		})
		return err
	}

	if err := update(40, model.EvalModeBoth); err == nil {
		t.Fatal("满分与规则总分不一致时应拒绝保存")
	} else if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "不一致") {
		t.Fatalf("应提示满分不一致，实际 %q", appErr.Message)
	}
	if err := update(30, model.EvalModeOnline); err != nil {
		t.Fatalf("双模规则应覆盖在线模式: %v", err)
	}
	if err := update(30, model.EvalModeBoth); err != nil {
		t.Fatalf("兼容更新应成功: %v", err)
	}

	// 未绑定规则的实验允许保存草稿。
	draft := e.createExperiment(t, model.EvalModeBoth, 30)
	if _, err := e.exps.Update(e.ctx, draft.ID, ExperimentInput{
		Category: "阶段四", Title: "草稿", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 50, ManualMaxScore: 40,
	}); err != nil {
		t.Fatalf("未绑定规则时应允许保存草稿: %v", err)
	}
}

// TestTestUnitUpdateRejectsDuplicateWatermarkCheckID 验证水印核验与 SQL 检查项共用 check_id 时拒绝保存。
func TestTestUnitUpdateRejectsDuplicateWatermarkCheckID(t *testing.T) {
	e := newTestUnitEnv(t)
	unit := e.createUnit(t, rulePayload(20), "典型作业")

	dupOnline := rulePayload(20)
	dupOnline.WatermarkRule.CheckID = dupOnline.OnlineRules[0].CheckID
	_, err := e.units.Update(e.ctx, unit.ID, TestUnitInput{Payload: dupOnline})
	appErr := asAppError(t, err, response.CodeBadRequest)
	if !strings.Contains(appErr.Message, "与在线检查项重复") {
		t.Fatalf("应提示与在线检查项重复，实际 %q", appErr.Message)
	}

	dupOffline := rulePayload(20)
	dupOffline.OfflineSlotsAndRules.Rules[0].CheckID = "offline_only_check"
	dupOffline.WatermarkRule.CheckID = "offline_only_check"
	_, err = e.units.Update(e.ctx, unit.ID, TestUnitInput{Payload: dupOffline})
	if appErr := asAppError(t, err, response.CodeBadRequest); !strings.Contains(appErr.Message, "与离线检查项重复") {
		t.Fatalf("应提示与离线检查项重复，实际 %q", appErr.Message)
	}

	var unitRow model.TestUnit
	if err := e.db.First(&unitRow, unit.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unitRow.Version != 1 {
		t.Fatalf("校验失败不得递增版本，实际 %d", unitRow.Version)
	}
	if count := e.snapshotCount(t, unit.ID); count != 1 {
		t.Fatalf("校验失败不得写入快照，实际 %d 份", count)
	}
}

// TestConcurrentRuleAndExperimentUpdates 并发执行规则更新、实验更新与绑定切换，
// 验证全局锁序（test_units → experiments）下无死锁且状态始终兼容。
func TestConcurrentRuleAndExperimentUpdates(t *testing.T) {
	e := newTestUnitEnv(t)
	unit := e.createUnit(t, rulePayload(20), "典型作业")
	exp := e.createExperiment(t, model.EvalModeBoth, 30)
	if err := e.units.BindExperiment(e.ctx, exp.ID, &unit.ID); err != nil {
		t.Fatalf("绑定规则失败: %v", err)
	}

	const rounds = 12
	base := ExperimentInput{
		Category: "阶段四", Title: "作业三", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40,
	}
	var wg sync.WaitGroup
	errCh := make(chan error, rounds*3)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if _, err := e.units.Update(e.ctx, unit.ID, TestUnitInput{
				Description: fmt.Sprintf("规则第 %d 次更新", i), Payload: rulePayload(20),
			}); err != nil {
				errCh <- fmt.Errorf("规则更新失败: %w", err)
				return
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			in := base
			in.Title = fmt.Sprintf("作业三-%d", i)
			if _, err := e.exps.Update(e.ctx, exp.ID, in); err != nil {
				errCh <- fmt.Errorf("实验更新失败: %w", err)
				return
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if err := e.units.BindExperiment(e.ctx, exp.ID, nil); err != nil {
				errCh <- fmt.Errorf("解绑失败: %w", err)
				return
			}
			if err := e.units.BindExperiment(e.ctx, exp.ID, &unit.ID); err != nil {
				errCh <- fmt.Errorf("绑定失败: %w", err)
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		if strings.Contains(err.Error(), "deadlock") {
			t.Fatalf("出现死锁: %v", err)
		}
		t.Fatalf("并发操作失败（应全部兼容成功）: %v", err)
	}

	var finalExp model.Experiment
	if err := e.db.First(&finalExp, exp.ID).Error; err != nil {
		t.Fatal(err)
	}
	var finalUnit model.TestUnit
	if err := e.db.First(&finalUnit, unit.ID).Error; err != nil {
		t.Fatal(err)
	}
	if finalExp.TestUnitID == nil || *finalExp.TestUnitID != unit.ID {
		t.Fatalf("最终应保持绑定，实际 %+v", finalExp.TestUnitID)
	}
	if payload := payloadFromTestUnit(&finalUnit); payload.TotalScore() != finalExp.AutoMaxScore {
		t.Fatalf("规则总分 %v 与实验满分 %v 不一致", payload.TotalScore(), finalExp.AutoMaxScore)
	}
	if finalUnit.Version != 1+rounds {
		t.Fatalf("并发规则更新应逐次递增版本，实际 %d", finalUnit.Version)
	}
}
