package service

import (
	"context"
	"os"
	"testing"
	"time"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// seedAnotherGroup 创建第二小组并把指定用户迁移过去（模拟助教调组）。
func (e *submissionEnv) moveMemberToNewGroup(t *testing.T, userID int64) int64 {
	t.Helper()
	group := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&group).Error; err != nil {
		t.Fatalf("创建第二组失败: %v", err)
	}
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", userID).
		Update("group_id", group.ID).Error; err != nil {
		t.Fatalf("调组失败: %v", err)
	}
	return group.ID
}

func (e *submissionEnv) countSubmissions(t *testing.T, groupID int64) int64 {
	t.Helper()
	var count int64
	if err := e.db.Model(&model.Submission{}).Where("group_id = ?", groupID).Count(&count).Error; err != nil {
		t.Fatalf("统计提交失败: %v", err)
	}
	return count
}

func (e *submissionEnv) assertNoTempFiles(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(e.store.Root() + "/.tmp")
	if err != nil {
		t.Fatalf("读取临时目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("失败提交不得残留临时文件，实际 %d 个", len(entries))
	}
}

// TestSubmitRejectsGroupChangeAfterTargetResolved 覆盖「上传前固定目标组 → 上传期间被调组」。
func TestSubmitRejectsGroupChangeAfterTargetResolved(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)

	targetGroupID, err := e.subs.SubmissionGroup(e.ctx, e.userID)
	if err != nil {
		t.Fatalf("读取目标小组失败: %v", err)
	}
	if targetGroupID != e.groupID {
		t.Fatalf("目标小组应为 %d，实际 %d", e.groupID, targetGroupID)
	}
	newGroupID := e.moveMemberToNewGroup(t, e.userID)

	up := e.upload(t)
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, targetGroupID, up)
	appErr := asAppError(t, err, response.CodeOwnershipConflict)
	if appErr.Message != "小组成员关系已变更，请刷新后重新提交" {
		t.Fatalf("错误提示不正确: %q", appErr.Message)
	}
	if got := e.countSubmissions(t, targetGroupID); got != 0 {
		t.Fatalf("原小组不应新增提交，实际 %d", got)
	}
	if got := e.countSubmissions(t, newGroupID); got != 0 {
		t.Fatalf("新小组不应被自动写入提交，实际 %d", got)
	}
	e.assertNoTempFiles(t)

	// 原小组不应因失败提交而被锁定。
	var group model.LabGroup
	if err := e.db.First(&group, targetGroupID).Error; err != nil {
		t.Fatal(err)
	}
	if group.Locked {
		t.Fatal("失败提交不得锁定小组")
	}
}

// TestSubmitRejectsRemovedMember 覆盖「上传期间被移出小组」。
func TestSubmitRejectsRemovedMember(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	targetGroupID, err := e.subs.SubmissionGroup(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Where("user_id = ?", e.userID).Delete(&model.LabGroupMember{}).Error; err != nil {
		t.Fatalf("移除成员失败: %v", err)
	}
	_, err = e.subs.Submit(e.ctx, e.userID, exp.ID, targetGroupID, e.upload(t))
	asAppError(t, err, response.CodeOwnershipConflict)
	if got := e.countSubmissions(t, targetGroupID); got != 0 {
		t.Fatalf("退组后不得写入提交，实际 %d", got)
	}
	e.assertNoTempFiles(t)
}

// TestSubmitRejectsGroupChangeWhileWaitingForLock 覆盖「拿到组行锁后复核归属」：
// 另一个事务先持组行锁，提交在等待锁期间成员被直接迁移，拿锁后必须拒绝。
func TestSubmitRejectsGroupChangeWhileWaitingForLock(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	targetGroupID, err := e.subs.SubmissionGroup(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	newGroup := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&newGroup).Error; err != nil {
		t.Fatal(err)
	}

	// 用独立事务持有组行锁，模拟并发的成员调整事务。
	holder, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	holdTx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = holdTx.Rollback()
	}()
	if _, err := holdTx.Exec("SELECT id FROM lab_groups WHERE id = $1 FOR UPDATE", targetGroupID); err != nil {
		t.Fatalf("持有组行锁失败: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, targetGroupID, e.upload(t))
		result <- err
	}()

	// 等待提交进入组行锁等待，再直接迁移成员关系（不经过组行锁）。
	time.Sleep(200 * time.Millisecond)
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", e.userID).
		Update("group_id", newGroup.ID).Error; err != nil {
		t.Fatalf("迁移成员失败: %v", err)
	}
	if _, err := holdTx.Exec("COMMIT"); err != nil {
		t.Fatalf("释放组行锁失败: %v", err)
	}

	select {
	case err := <-result:
		asAppError(t, err, response.CodeOwnershipConflict)
	case <-time.After(10 * time.Second):
		t.Fatal("提交在组行锁释放后未返回")
	}
	if got := e.countSubmissions(t, targetGroupID); got != 0 {
		t.Fatalf("原小组不得写入提交，实际 %d", got)
	}
	if got := e.countSubmissions(t, newGroup.ID); got != 0 {
		t.Fatalf("新小组不得被写入提交，实际 %d", got)
	}
}

// TestSubmitRejectsCrossDeadlineWhileWaitingForLock 覆盖「等待组锁期间跨过截止时间」。
func TestSubmitRejectsCrossDeadlineWhileWaitingForLock(t *testing.T) {
	e := newSubmissionEnv(t)
	exp := e.offlineExperiment(t)
	targetGroupID, err := e.subs.SubmissionGroup(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	// 先把历史版本设成正式版，确认失败提交不影响既有正式版。
	existing, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil {
		t.Fatalf("准备历史提交失败: %v", err)
	}
	deadline := time.Now().Add(600 * time.Millisecond)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Update("deadline", deadline).Error; err != nil {
		t.Fatal(err)
	}

	holder, err := e.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	holdTx, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = holdTx.Rollback()
	}()
	if _, err := holdTx.Exec("SELECT id FROM lab_groups WHERE id = $1 FOR UPDATE", targetGroupID); err != nil {
		t.Fatalf("持有组行锁失败: %v", err)
	}

	result := make(chan error, 1)
	go func() {
		_, err := e.subs.Submit(context.Background(), e.userID, exp.ID, targetGroupID, e.upload(t))
		result <- err
	}()

	// 等待越过截止时间后才释放组锁，提交必须在锁内复核阶段被拒绝。
	time.Sleep(900 * time.Millisecond)
	if _, err := holdTx.Exec("COMMIT"); err != nil {
		t.Fatalf("释放组行锁失败: %v", err)
	}

	select {
	case err := <-result:
		appErr := asAppError(t, err, response.CodeDeadlineExceeded)
		if appErr.Message == "" {
			t.Fatal("超期拒绝应带诊断信息")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("提交在组行锁释放后未返回")
	}

	if got := e.countSubmissions(t, targetGroupID); got != 1 {
		t.Fatalf("超期提交不得写入记录，期望仅保留 1 条历史提交，实际 %d", got)
	}
	var final model.Submission
	if err := e.db.Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
		exp.ID, targetGroupID).First(&final).Error; err != nil {
		t.Fatalf("既有正式版应保持不变: %v", err)
	}
	if final.ID != existing.ID {
		t.Fatalf("超期失败不得影响原有正式版，期望 %d 实际 %d", existing.ID, final.ID)
	}
	e.assertNoTempFiles(t)
}

// TestSubmissionGroupMissingMembership 覆盖未分组学生在上传前即被拒绝。
func TestSubmissionGroupMissingMembership(t *testing.T) {
	e := newSubmissionEnv(t)
	lonely := model.User{
		StudentID: "1009", RealName: "无组", Username: "无组", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&lonely).Error; err != nil {
		t.Fatal(err)
	}
	_, err := e.subs.SubmissionGroup(e.ctx, lonely.ID)
	if appErr := asAppError(t, err, response.CodeBadRequest); appErr.Message == "" {
		t.Fatal("未分组学生应被拒绝并给出提示")
	}
}
