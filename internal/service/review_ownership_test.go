package service

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// ownershipScenario 是「A 组批 v1 → 切未批 v2 → 学生调 B 组并批阅」的四步冲突前置场景。
type ownershipScenario struct {
	env            *reviewEnv
	experimentID   int64
	groupA         int64
	groupB         int64
	studentUser    int64
	studentID      string
	groupAFirstSub int64
	groupBSub      int64
}

// setupOwnershipConflict 构造四步场景的前三步，返回待切回的 A 组已批阅 v1。
func setupOwnershipConflict(t *testing.T) *ownershipScenario {
	t.Helper()
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	scenario := &ownershipScenario{
		env: e, experimentID: exp.ID, groupA: e.groupID, studentUser: e.userID,
	}
	var student model.User
	if err := e.db.Select("id", "student_id").First(&student, e.userID).Error; err != nil {
		t.Fatal(err)
	}
	scenario.studentID = student.StudentID

	// 步骤 1：A 组提交 v1、v2，评测后批阅 v1。
	firstID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	secondID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	scenario.groupAFirstSub = firstID
	if _, err := e.review.Review(e.ctx, e.staffID(), firstID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("A 组批阅 v1 失败: %v", err)
	}
	// 步骤 2：切到未批阅的 v2（A 组当前正式版不再已批阅）。
	if _, err := e.review.SetFinal(e.ctx, secondID, nil); err != nil {
		t.Fatalf("切到未批阅 v2 失败: %v", err)
	}
	// 步骤 3：学生调入 B 组，B 组提交并批阅（此时该学号归属 B 组正式已批快照）。
	scenario.groupB = e.moveMemberToNewGroup(t, e.userID)
	e.setGroupWatermarks(t, scenario.groupB, []string{"wm-a"})
	up := e.upload(t)
	e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
	saved, err := e.store.SaveTemp(strings.NewReader(tenTablesCSV()), 1<<20, ".csv", nil)
	if err != nil {
		t.Fatal(err)
	}
	up.OfflineCSV["tables_summary"] = saved
	subB, err := e.subs.Submit(e.ctx, e.userID, exp.ID, scenario.groupB, up)
	if err != nil {
		t.Fatalf("B 组提交失败: %v", err)
	}
	scenario.groupBSub = subB.ID
	if _, err := e.svc.RunJudge(e.ctx, e.userID, true, subB.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)
	if _, err := e.review.Review(e.ctx, e.staffID(), subB.ID, reviewInput(1, 20, 0)); err != nil {
		t.Fatalf("B 组批阅失败: %v", err)
	}
	return scenario
}

// snapshotStudentIDs 返回指定提交固化快照中的学号集合。
func (e *reviewEnv) snapshotStudentIDs(t *testing.T, submissionID int64) []string {
	t.Helper()
	stored := e.mustSubmission(t, submissionID)
	ids := make([]string, 0, len(stored.MemberSnapshot))
	for _, member := range stored.MemberSnapshot {
		ids = append(ids, member.StudentID)
	}
	return ids
}

// TestSetFinalBackToReviewedRequiresResolution 验证第四步切回已批 v1 必须裁定归属。
func TestSetFinalBackToReviewedRequiresResolution(t *testing.T) {
	s := setupOwnershipConflict(t)
	e := s.env

	// 未裁定：409 + 40911，且冲突明细指向 B 组。
	_, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, nil)
	appErr := asAppError(t, err, response.CodeOwnershipDuplicate)
	conflicts := conflictDetails(t, appErr)
	if len(conflicts) != 1 || conflicts[0].StudentID != s.studentID ||
		conflicts[0].PreviousGroupID != s.groupB || conflicts[0].PreviousSubmissionID != s.groupBSub {
		t.Fatalf("冲突明细应指向 B 组正式已批提交: %+v", conflicts)
	}
	if stored := e.mustSubmission(t, s.groupAFirstSub); stored.IsFinal {
		t.Fatal("未裁定时不得切换正式版")
	}

	// 裁定「保留原组（B）」：A 组 v1 成为正式版但快照排除该学号，B 组归属不变。
	dto, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, []ConflictResolution{
		{StudentID: s.studentID, OwnerGroupID: s.groupB},
	})
	if err != nil {
		t.Fatalf("裁定保留原组后应可切版: %v", err)
	}
	if !dto.IsFinal || !dto.FinalManualSelected {
		t.Fatalf("切版结果不正确: %+v", dto)
	}
	if ids := e.snapshotStudentIDs(t, s.groupAFirstSub); len(ids) != 0 {
		t.Fatalf("A 组快照应排除该学号，实际 %v", ids)
	}
	if ids := e.snapshotStudentIDs(t, s.groupBSub); len(ids) != 1 || ids[0] != s.studentID {
		t.Fatalf("B 组归属应保留，实际 %v", ids)
	}
	// 学生个人成绩仍来自 B 组（批后调组 + 保留原组）。
	items, err := e.subs.GroupSubmissions(e.ctx, s.studentUser, &s.experimentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.MyFinalScore == nil || *item.MyFinalScore != 50 {
			t.Fatalf("个人成绩应沿用 B 组已批阅快照 30+20=50，实际 %+v", item)
		}
	}
}

// TestSetFinalBackToReviewedTransferOwnership 验证裁定「移交本组（A）」消除双归属。
func TestSetFinalBackToReviewedTransferOwnership(t *testing.T) {
	s := setupOwnershipConflict(t)
	e := s.env

	dto, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, []ConflictResolution{
		{StudentID: s.studentID, OwnerGroupID: s.groupA},
	})
	if err != nil {
		t.Fatalf("裁定移交本组后应可切版: %v", err)
	}
	if !dto.IsFinal {
		t.Fatalf("应切为正式版: %+v", dto)
	}
	if ids := e.snapshotStudentIDs(t, s.groupAFirstSub); len(ids) != 1 || ids[0] != s.studentID {
		t.Fatalf("A 组快照应含该学号，实际 %v", ids)
	}
	if ids := e.snapshotStudentIDs(t, s.groupBSub); len(ids) != 0 {
		t.Fatalf("B 组快照应移除该学号，实际 %v", ids)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, s.studentUser, &s.experimentID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.MyFinalScore == nil || *item.MyFinalScore != 40 {
			t.Fatalf("个人成绩应改为 A 组 30+10=40，实际 %+v", item)
		}
	}
	// 双归属已消除：再次切版不应再报冲突。
	if _, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, nil); err != nil {
		t.Fatalf("裁定后不应再有冲突: %v", err)
	}
}

// TestReviewRequiresResolutionForCrossGroupStudent 验证保存评分同样复用冲突校验与两种裁定。
func TestReviewRequiresResolutionForCrossGroupStudent(t *testing.T) {
	for _, owner := range []string{"target", "previous"} {
		t.Run(owner, func(t *testing.T) {
			e := newReviewEnv(t)
			exp := e.offlineExperiment(t)
			// A 组（原组）先批阅，学号留在 A 组正式快照。
			firstID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
			if _, err := e.review.Review(e.ctx, e.staffID(), firstID, reviewInput(1, 10, 0)); err != nil {
				t.Fatal(err)
			}
			var student model.User
			if err := e.db.Select("id", "student_id").First(&student, e.userID).Error; err != nil {
				t.Fatal(err)
			}
			// 学生调入 B 组并提交评测；此时批阅 B 组必然与 A 组已批快照冲突。
			groupB := e.moveMemberToNewGroup(t, e.userID)
			e.setGroupWatermarks(t, groupB, []string{"wm-a"})
			up := e.upload(t)
			e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
			saved, err := e.store.SaveTemp(strings.NewReader(tenTablesCSV()), 1<<20, ".csv", nil)
			if err != nil {
				t.Fatal(err)
			}
			up.OfflineCSV["tables_summary"] = saved
			subB, err := e.subs.Submit(e.ctx, e.userID, exp.ID, groupB, up)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.RunJudge(e.ctx, e.userID, true, subB.ID); err != nil {
				t.Fatal(err)
			}
			e.runAll(t)

			_, err = e.review.Review(e.ctx, e.staffID(), subB.ID, reviewInput(1, 20, 0))
			appErr := asAppError(t, err, response.CodeOwnershipDuplicate)
			conflicts := conflictDetails(t, appErr)
			if len(conflicts) != 1 || conflicts[0].PreviousGroupID != e.groupID ||
				conflicts[0].PreviousSubmissionID != firstID {
				t.Fatalf("冲突应指向 A 组已批提交: %+v", conflicts)
			}

			ownerGroup := groupB
			if owner == "previous" {
				ownerGroup = e.groupID
			}
			dto, err := e.review.Review(e.ctx, e.staffID(), subB.ID, ReviewInput{
				ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(20), BonusScore: reviewScore(0),
				ConflictResolutions: []ConflictResolution{
					{StudentID: student.StudentID, OwnerGroupID: ownerGroup},
				},
			})
			if err != nil {
				t.Fatalf("裁定后应可保存评分: %v", err)
			}
			if !dto.IsFinal || dto.ReviewedAt == nil {
				t.Fatalf("批阅结果不正确: %+v", dto)
			}
			targetIDs := e.snapshotStudentIDs(t, subB.ID)
			previousIDs := e.snapshotStudentIDs(t, firstID)
			if owner == "target" {
				if len(targetIDs) != 1 || len(previousIDs) != 0 {
					t.Fatalf("移交本组后应只在本组快照: 本组 %v 原组 %v", targetIDs, previousIDs)
				}
			} else {
				if len(targetIDs) != 0 || len(previousIDs) != 1 {
					t.Fatalf("保留原组后应只在原组快照: 本组 %v 原组 %v", targetIDs, previousIDs)
				}
			}
			// 原组 A 不再是正式版时其快照不参与归属；此处 A 仍为正式版，故需保证唯一归属。
			if err := e.assertSingleOwnership(exp.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// assertSingleOwnership 校验该实验的正式已批阅快照中每个学号只出现一次。
func (e *reviewEnv) assertSingleOwnership(experimentID int64) error {
	var subs []model.Submission
	if err := e.db.Select("id", "group_id", "member_snapshot").
		Where("experiment_id = ? AND is_final = TRUE AND reviewed_at IS NOT NULL", experimentID).
		Find(&subs).Error; err != nil {
		return err
	}
	seen := make(map[string]int64)
	for i := range subs {
		for _, member := range subs[i].MemberSnapshot {
			if previous, dup := seen[member.StudentID]; dup && previous != subs[i].GroupID {
				return &duplicateOwnershipError{studentID: member.StudentID}
			}
			seen[member.StudentID] = subs[i].GroupID
		}
	}
	return nil
}

// duplicateOwnershipError 表示同一学号在两个小组均有已批阅归属。
type duplicateOwnershipError struct{ studentID string }

// Error 实现 error 接口。
func (e *duplicateOwnershipError) Error() string {
	return "学号 " + e.studentID + " 在多个小组存在已批阅成绩归属"
}

// conflictDetails 从 40911 错误中解析冲突明细。
func conflictDetails(t *testing.T, appErr *response.AppError) []OwnershipConflict {
	t.Helper()
	details, ok := appErr.Details.(map[string]any)
	if !ok {
		t.Fatalf("40911 应带 details.conflicts，实际 %+v", appErr.Details)
	}
	conflicts, ok := details["conflicts"].([]OwnershipConflict)
	if !ok {
		t.Fatalf("details.conflicts 类型不正确: %T", details["conflicts"])
	}
	return conflicts
}

// TestReviewRejectsInvalidResolution 校验裁定参数与归属组合法性。
func TestReviewRejectsInvalidResolution(t *testing.T) {
	s := setupOwnershipConflict(t)
	e := s.env
	cases := []struct {
		name        string
		resolutions []ConflictResolution
	}{
		{"缺少学号", []ConflictResolution{{OwnerGroupID: s.groupA}}},
		{"缺少归属组", []ConflictResolution{{StudentID: s.studentID}}},
		{"归属组无关", []ConflictResolution{{StudentID: s.studentID, OwnerGroupID: 999999}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, tc.resolutions)
			asAppError(t, err, response.CodeBadRequest)
		})
	}
}

// TestConcurrentReviewSetFinalAndWorkerWriteBack 验证并发批阅、切版与评测写回无死锁、
// 不产生重复正式版或双重归属。
func TestConcurrentReviewSetFinalAndWorkerWriteBack(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	firstID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	secondID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	// 让第二版重新入队，制造 Worker 写回与人工操作并发。
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, secondID); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	wg.Add(1)
	go func() {
		defer wg.Done()
		e.runAll(t)
	}()
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.review.Review(e.ctx, e.staffID(), firstID, reviewInput(1, 10, 0)); err != nil {
				errs <- err
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.review.SetFinal(e.ctx, firstID, nil); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// 允许业务冲突（版本前进/已批阅保护），但不允许死锁或数据库错误。
		if appErr := asAppErrorOrNil(err); appErr == nil {
			t.Fatalf("并发操作出现非业务错误: %v", err)
		}
	}

	var finals int64
	if err := e.db.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
		Count(&finals).Error; err != nil {
		t.Fatal(err)
	}
	if finals != 1 {
		t.Fatalf("并发后必须唯一正式版，实际 %d", finals)
	}
	if err := e.assertSingleOwnership(exp.ID); err != nil {
		t.Fatal(err)
	}
	stored := e.mustSubmission(t, firstID)
	if stored.ReviewedAt == nil || !stored.IsFinal {
		t.Fatalf("已批阅版应保持正式版: %+v", stored)
	}
}

// asAppErrorOrNil 返回业务错误，非业务错误返回 nil。
func asAppErrorOrNil(err error) *response.AppError {
	var appErr *response.AppError
	if errors.As(err, &appErr) {
		return appErr
	}
	return nil
}
