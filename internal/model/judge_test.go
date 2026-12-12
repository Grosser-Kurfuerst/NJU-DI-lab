package model

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/testutil"
)

func seedJudgeFixtures(t *testing.T, db *gorm.DB) (*TestUnit, *Submission, *Experiment) {
	t.Helper()
	now := time.Now()
	hash := "hashed-for-test"
	user := User{
		StudentID: "1001", RealName: "张三", Username: "小张", PasswordHash: &hash,
		AuthSource: AuthSourceLocal, Role: RoleStudent, AuthVersion: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	group := LabGroup{GroupNo: 1, Name: "第一组", ExpectedWatermarks: []string{}}
	if err := db.Create(&group).Error; err != nil {
		t.Fatalf("创建小组失败: %v", err)
	}
	exp := Experiment{
		Category: "阶段四", Title: "作业三", EvalMode: EvalModeBoth,
		AutoMaxScore: 30, ManualMaxScore: 40, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&exp).Error; err != nil {
		t.Fatalf("创建实验失败: %v", err)
	}
	unit := TestUnit{
		Version: 1, Description: "典型作业", ExpectedTables: []string{"pri_cust_contact_info"},
		WatermarkRule: judge.WatermarkRule{CheckID: "wm", Title: "水印核验", Score: 10, MinMatchRatio: 1, MatchMode: judge.WatermarkMatchLine},
		OnlineRules:   []judge.CheckRule{},
		OfflineSlotsAndRules: judge.OfflineConfig{
			Slots: []judge.OfflineSlot{}, Rules: []judge.CheckRule{},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.Create(&unit).Error; err != nil {
		t.Fatalf("创建规则单元失败: %v", err)
	}
	if err := db.Create(&TestUnitSnapshot{
		TestUnitID: unit.ID, Version: 1,
		Payload:   judge.TestUnitPayload{Version: 1, ExpectedTables: []string{"t"}},
		CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("创建规则快照失败: %v", err)
	}
	submission := &Submission{
		ExperimentID: exp.ID, GroupID: group.ID, SubmitterID: user.ID, UsedEvalMode: EvalModeOnline,
		TestStatus: TestStatusNotTested, CreatedAt: now, UpdatedAt: now,
	}
	return &unit, submission, &exp
}

func TestSubmissionModelPersistsJSONDefaults(t *testing.T) {
	db := testutil.NewDB(t)
	unit, submission, exp := seedJudgeFixtures(t, db)

	// 零值 JSONB 列必须落为空数组/对象，而不是违反 NOT NULL 的 NULL。
	submission.TestUnitID = &unit.ID
	version := 1
	submission.TestUnitVersion = &version
	submission.WatermarkSnapshot = []string{"wm-a"}
	if err := db.Create(submission).Error; err != nil {
		t.Fatalf("创建提交失败: %v", err)
	}

	var loaded Submission
	if err := db.First(&loaded, submission.ID).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	if loaded.TestUnitID == nil || *loaded.TestUnitID != unit.ID {
		t.Fatalf("规则单元外键未保存: %+v", loaded.TestUnitID)
	}
	if loaded.TestUnitVersion == nil || *loaded.TestUnitVersion != 1 {
		t.Fatalf("规则版本未保存: %+v", loaded.TestUnitVersion)
	}
	if len(loaded.WatermarkSnapshot) != 1 || loaded.WatermarkSnapshot[0] != "wm-a" {
		t.Fatalf("水印快照未保存: %+v", loaded.WatermarkSnapshot)
	}
	if loaded.ValidationResults == nil || len(loaded.ValidationResults) != 0 {
		t.Fatalf("逐项明细应为空数组，实际 %+v", loaded.ValidationResults)
	}
	if loaded.OfflineFiles == nil || len(loaded.OfflineFiles) != 0 {
		t.Fatalf("离线文件应为空对象，实际 %+v", loaded.OfflineFiles)
	}
	if loaded.RunSeq != 0 || loaded.ValidRunSeq != nil {
		t.Fatalf("未评测提交的 run_seq 应为 0 且 valid_run_seq 为 NULL: %+v", loaded)
	}
	if loaded.ExperimentID != exp.ID || loaded.IsFinal {
		t.Fatalf("提交基础字段不正确: %+v", loaded)
	}

	// 复合外键要求引用已存在的不可变快照版本。
	missingVersion := 2
	bad := Submission{
		ExperimentID: exp.ID, GroupID: 1, SubmitterID: 1, UsedEvalMode: EvalModeOffline,
		TestStatus: TestStatusNotTested, TestUnitID: &unit.ID, TestUnitVersion: &missingVersion,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := db.Create(&bad).Error; err == nil {
		t.Fatal("复合外键应拒绝引用不存在的规则快照版本")
	}

	// run_seq 与 valid_run_seq 语义约束。
	invalidValid := Submission{
		ExperimentID: exp.ID, GroupID: 1, SubmitterID: 1, UsedEvalMode: EvalModeOffline,
		TestStatus: TestStatusPassed, ValidRunSeq: intPtr(0),
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := db.Create(&invalidValid).Error; err == nil {
		t.Fatal("valid_run_seq 至少为 1，0 应被 CHECK 约束拒绝")
	}
	valid := Submission{
		ExperimentID: exp.ID, GroupID: 1, SubmitterID: 1, UsedEvalMode: EvalModeOffline,
		TestStatus: TestStatusPassed, RunSeq: 2, ValidRunSeq: intPtr(2), AutoScore: 0,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := db.Create(&valid).Error; err != nil {
		t.Fatalf("有效 0 分提交应可写入: %v", err)
	}
	var reloaded Submission
	if err := db.First(&reloaded, valid.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.ValidRunSeq == nil || *reloaded.ValidRunSeq != 2 || reloaded.AutoScore != 0 {
		t.Fatalf("有效 0 分应保留 valid_run_seq: %+v", reloaded)
	}
}

func intPtr(v int) *int { return &v }
