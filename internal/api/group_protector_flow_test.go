package api_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"njudilab/internal/model"
)

// protectorFixture 是小组资源保护矩阵测试夹具。
type protectorFixture struct {
	e           *testEnv
	adminToken  string
	taToken     string
	autoExpID   int64
	manualExpID int64
}

type protectorGroup struct {
	group   model.LabGroup
	student model.User
	groupID int64
}

// newProtectorFixture 准备管理员、助教与两类实验（自动评测 / 纯人工）。
func newProtectorFixture(t *testing.T) *protectorFixture {
	t.Helper()
	e := newTestEnv(t)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	taToken := e.login(t, ta.StudentID, "TaPass123!")

	unit, _ := e.createTestUnit(t, adminToken, 20)
	autoExp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "自动评测实验", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 30, "manual_max_score": 40,
	})
	if rec, resp := e.do(t, http.MethodPut,
		fmt.Sprintf("/api/admin/experiments/%d/test-unit", autoExp.ID), adminToken,
		map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusOK {
		t.Fatalf("绑定规则失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	manualExp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "纯人工实验", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 0, "manual_max_score": 100,
	})
	return &protectorFixture{
		e: e, adminToken: adminToken, taToken: taToken,
		autoExpID: autoExp.ID, manualExpID: manualExp.ID,
	}
}

// newGroup 创建一个小组并挂一名学生（studentNo 需唯一）。
func (f *protectorFixture) newGroup(t *testing.T, groupNo int, studentNo string) protectorGroup {
	t.Helper()
	student := seedUser(t, f.e.db, studentNo, "学生"+studentNo, model.RoleStudent, "pass1234")
	group := model.LabGroup{GroupNo: groupNo, Name: fmt.Sprintf("第%d组", groupNo), ExpectedWatermarks: []string{}}
	if err := f.e.db.Create(&group).Error; err != nil {
		t.Fatalf("创建小组失败: %v", err)
	}
	if err := f.e.db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: student.ID}).Error; err != nil {
		t.Fatalf("加入小组失败: %v", err)
	}
	return protectorGroup{group: group, student: *student, groupID: group.ID}
}

// addStaticEnv 为小组写入静态环境记录（非托管宿主机）。
func (f *protectorFixture) addStaticEnv(t *testing.T, groupID int64) {
	t.Helper()
	seedStaticClickHouseEnv(t, f.e, groupID, 28123)
}

// addSubmission 直接写入一条历史提交（offline 表示离线提交，纯人工实验视为人工提交）。
func (f *protectorFixture) addSubmission(t *testing.T, group groupIDAndUser, experimentID int64) {
	t.Helper()
	now := time.Now()
	sub := model.Submission{
		ExperimentID: experimentID, GroupID: group.GroupID, SubmitterID: group.UserID,
		UsedEvalMode: model.EvalModeOffline, TestStatus: model.TestStatusNotTested,
		OfflineFiles: map[string]model.OfflineFile{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := f.e.db.Create(&sub).Error; err != nil {
		t.Fatalf("写入历史提交失败: %v", err)
	}
}

type groupIDAndUser struct {
	GroupID int64
	UserID  int64
}

// lock 直接置小组为锁定态（模拟提交后自动锁定）。
func (f *protectorFixture) lock(t *testing.T, groupID int64) {
	t.Helper()
	if err := f.e.db.Model(&model.LabGroup{}).Where("id = ?", groupID).
		Update("locked", true).Error; err != nil {
		t.Fatalf("锁定小组失败: %v", err)
	}
}

func (f *protectorFixture) unlockStatus(t *testing.T, groupID int64) int {
	t.Helper()
	rec, _ := f.e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/groups/%d/lock", groupID),
		f.adminToken, map[string]bool{"locked": false})
	return rec.Code
}

// TestGroupProtectionUnionMatrix 覆盖环境与提交历史并集保护矩阵的三条历史路径。
func TestGroupProtectionUnionMatrix(t *testing.T) {
	f := newProtectorFixture(t)
	e := f.e

	plain := f.newGroup(t, 1, "20260001")        // 无环境、无提交
	envOnly := f.newGroup(t, 2, "20260002")      // 有环境、无提交
	offlineSub := f.newGroup(t, 3, "20260003")   // 无环境、有离线提交
	manualSub := f.newGroup(t, 4, "20260004")    // 无环境、有纯人工提交
	envAndSub := f.newGroup(t, 5, "20260005")    // 有环境、有提交
	emptyWithSub := f.newGroup(t, 6, "20260006") // 稍后清空成员，用于删除保护

	f.addStaticEnv(t, envOnly.groupID)
	f.addStaticEnv(t, envAndSub.groupID)
	f.addSubmission(t, groupIDAndUser{GroupID: offlineSub.groupID, UserID: offlineSub.student.ID}, f.autoExpID)
	f.addSubmission(t, groupIDAndUser{GroupID: manualSub.groupID, UserID: manualSub.student.ID}, f.manualExpID)
	f.addSubmission(t, groupIDAndUser{GroupID: envAndSub.groupID, UserID: envAndSub.student.ID}, f.autoExpID)
	f.addSubmission(t, groupIDAndUser{GroupID: emptyWithSub.groupID, UserID: emptyWithSub.student.ID}, f.autoExpID)

	// 后台标记锁定后逐个尝试解锁。
	for _, g := range []protectorGroup{plain, envOnly, offlineSub, manualSub, envAndSub} {
		f.lock(t, g.groupID)
	}

	if code := f.unlockStatus(t, plain.groupID); code != http.StatusOK {
		t.Fatalf("无环境无提交的小组应可解锁，得到 %d", code)
	}
	for name, g := range map[string]protectorGroup{
		"有环境无提交": envOnly, "无环境有离线提交": offlineSub,
		"无环境有纯人工提交": manualSub, "有环境有提交": envAndSub,
	} {
		if code := f.unlockStatus(t, g.groupID); code != http.StatusConflict {
			t.Fatalf("%s 的小组应受保护无法解锁，得到 %d", name, code)
		}
	}

	// 末人退组：无环境但有提交的小组应被冻结，无法退出。
	offlineToken := e.login(t, offlineSub.student.StudentID, "pass1234")
	if rec, resp := e.do(t, http.MethodPost, "/api/groups/leave", offlineToken, nil); rec.Code != http.StatusConflict || resp.Code != 40902 {
		t.Fatalf("有提交的小组末人退组应 409/40902，得到 %d/%d", rec.Code, resp.Code)
	}

	// 后台删除空组：无成员但有提交的小组受保护。
	if err := e.db.Where("user_id = ?", emptyWithSub.student.ID).Delete(&model.LabGroupMember{}).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp := e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/groups/%d", emptyWithSub.groupID), f.adminToken, nil)
	if rec.Code != http.StatusConflict || resp.Code != 40906 {
		t.Fatalf("有提交的空组应禁止删除，得到 %d/%d", rec.Code, resp.Code)
	}

	// 无成员、无环境、无提交的空组仍可删除。
	removable := f.newGroup(t, 7, "20260007")
	if err := e.db.Where("user_id = ?", removable.student.ID).Delete(&model.LabGroupMember{}).Error; err != nil {
		t.Fatal(err)
	}
	if rec, resp := e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/groups/%d", removable.groupID),
		f.adminToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("空组应可删除，得到 %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	// 助教仍可对受保护小组成员的正常调整（跨组调出）。
	if rec, resp := e.do(t, http.MethodPost, "/api/admin/groups/move-member", f.taToken,
		map[string]any{"user_id": envAndSub.student.ID, "target_group_id": nil}); rec.Code != http.StatusOK {
		t.Fatalf("助教调出受保护小组成员应成功，得到 %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
}
