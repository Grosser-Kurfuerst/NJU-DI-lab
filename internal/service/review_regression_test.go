package service

import (
	"fmt"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// TestExportOwnershipUsesScoreGroup 验证导出组号/组名/提交 ID 均来自成绩所属提交，
// 而非学生当前所在小组（预期值独立构造，不调用被测折算函数）。
func TestExportOwnershipUsesScoreGroup(t *testing.T) {
	cases := []struct {
		name          string
		ownerIsGroupA bool
		wantGroupNo   int
		wantGroupName string
		wantScore     float64
	}{
		// A 组（第 1 组）：客观 30 + 主观 10 + 加分 0，权重 1、偏移 0 → 40
		{"移交 A 组", true, 1, "第一组", 40},
		// B 组（第 2 组）：客观 30 + 主观 20 + 加分 0 → 50
		{"保留 B 组", false, 2, "第二组", 50},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := setupOwnershipConflict(t)
			e := &gradeEnv{reviewEnv: s.env, grades: NewGradeExportService(s.env.db)}
			e.seedRosterOnly(t, s.studentID, "张三")
			owner := s.groupB
			wantSubmission := s.groupBSub
			if tc.ownerIsGroupA {
				owner = s.groupA
				wantSubmission = s.groupAFirstSub
			}
			if _, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, []ConflictResolution{
				{StudentID: s.studentID, OwnerGroupID: owner},
			}); err != nil {
				t.Fatalf("裁定失败: %v", err)
			}

			data, err := e.grades.Rows(e.ctx, s.experimentID)
			if err != nil {
				t.Fatalf("导出失败: %v", err)
			}
			row := rowByStudentID(t, data)[s.studentID]
			if row.Status != GradeStatusReviewed {
				t.Fatalf("应为已批阅，实际 %s", row.Status)
			}
			if row.GroupNo == nil || *row.GroupNo != tc.wantGroupNo || row.GroupName != tc.wantGroupName {
				t.Fatalf("组号/组名应取成绩所属组（%d/%s），实际 %v/%s",
					tc.wantGroupNo, tc.wantGroupName, row.GroupNo, row.GroupName)
			}
			if row.SubmissionID == nil || *row.SubmissionID != wantSubmission {
				t.Fatalf("提交 ID 应为 %d，实际 %v", wantSubmission, row.SubmissionID)
			}
			if row.FinalScore == nil || *row.FinalScore != tc.wantScore {
				t.Fatalf("个人成绩应为 %v，实际 %v", tc.wantScore, row.FinalScore)
			}
			// 学生端归属与分数必须与导出一致（学生当前仍在 B 组）。
			grades, err := e.subs.MyGrades(e.ctx, s.studentUser, &s.experimentID)
			if err != nil || len(grades) != 1 {
				t.Fatalf("学生端应有 1 条个人成绩: %v %+v", err, grades)
			}
			grade := grades[0]
			if grade.GroupNo != tc.wantGroupNo || grade.GroupName != tc.wantGroupName ||
				grade.SubmissionID != wantSubmission {
				t.Fatalf("学生端归属应与导出一致: %+v", grade)
			}
			if grade.FinalScore == nil || *grade.FinalScore != tc.wantScore {
				t.Fatalf("学生端成绩应为 %v，实际 %v", tc.wantScore, grade.FinalScore)
			}
		})
	}
}

// TestMyGradesVisibleAfterGroupChange 验证批后调组/移出小组仍可查看有效个人成绩。
func TestMyGradesVisibleAfterGroupChange(t *testing.T) {
	cases := []string{"no_submission", "unreviewed", "removed"}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			e := newGradeEnv(t)
			exp := e.offlineExperiment(t)
			submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
			if score != 30 {
				t.Fatalf("首测应 30 分，实际 %v", score)
			}
			// 批阅：客观 30 + 主观 12 + 加分 3 = 45（权重 1、偏移 0）
			if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
				ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(12), BonusScore: reviewScore(3),
				ReviewComment: "批阅完成",
			}); err != nil {
				t.Fatalf("批阅失败: %v", err)
			}

			switch tc {
			case "no_submission":
				e.moveMemberToNewGroup(t, e.userID)
			case "unreviewed":
				newGroup := e.moveMemberToNewGroup(t, e.userID)
				e.setGroupWatermarks(t, newGroup, []string{"wm-a"})
				student := rosterStudent{userID: e.userID, groupID: newGroup}
				e.judgeFor(t, e.submitFor(t, exp.ID, student, tenTablesCSV()))
			case "removed":
				if err := e.db.Where("user_id = ?", e.userID).
					Delete(&model.LabGroupMember{}).Error; err != nil {
					t.Fatal(err)
				}
			}

			grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
			if err != nil {
				t.Fatalf("读取个人成绩失败: %v", err)
			}
			if len(grades) != 1 {
				t.Fatalf("应仍有 1 条个人成绩，实际 %d", len(grades))
			}
			grade := grades[0]
			if grade.FinalScore == nil || *grade.FinalScore != 45 {
				t.Fatalf("个人成绩应为 45，实际 %v", grade.FinalScore)
			}
			if grade.GroupNo != 1 || grade.GroupID != e.groupID || grade.SubmissionID != submissionID {
				t.Fatalf("归属应指向原批阅小组与提交: %+v", grade)
			}
			if grade.ReviewComment != "批阅完成" || grade.ReviewedAt == nil {
				t.Fatalf("应带评语与批阅时间: %+v", grade)
			}
			if grade.GradedAutoScore == nil || *grade.GradedAutoScore != 30 ||
				grade.ManualScore == nil || *grade.ManualScore != 12 || grade.BonusScore != 3 {
				t.Fatalf("应返回固化分值构成: %+v", grade)
			}
			// 未评分学生不应出现在个人成绩中（区分未评分与有效零分）。
			outsider := e.newOtherStudent(t)
			empty, err := e.subs.MyGrades(e.ctx, outsider, &exp.ID)
			if err != nil || len(empty) != 0 {
				t.Fatalf("未评分学生不应有个人成绩: %v %+v", err, empty)
			}
		})
	}
}

// TestMyGradesDistinguishesZeroScore 验证有效零分返回 0 而非空。
func TestMyGradesDistinguishesZeroScore(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	e.setGroupWatermarks(t, e.groupID, nil)
	submissionID, score := e.judgedSubmission(t, exp.ID, "table_name,row_count\nonly_one,1\n")
	if score != 0 {
		t.Fatalf("应构造有效 0 分，实际 %v", score)
	}
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(1, 0, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 {
		t.Fatalf("应有 1 条个人成绩: %v %+v", err, grades)
	}
	if grades[0].FinalScore == nil || *grades[0].FinalScore != 0 {
		t.Fatalf("有效零分应为 0 而非空: %+v", grades[0])
	}
}

// TestReviewIncompleteRequestKeepsExistingScores 验证缺失/null 必填字段不覆盖既有评分。
func TestReviewIncompleteRequestKeepsExistingScores(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(24), BonusScore: reviewScore(2),
		ReviewComment: "原始评语",
		MemberAdjustments: map[string]model.MemberAdjustment{
			itoaKey(e.userID): {Weight: 0.9, Offset: 1},
		},
	}); err != nil {
		t.Fatalf("首次批阅失败: %v", err)
	}
	before := e.mustSubmission(t, submissionID)

	cases := []struct {
		name string
		in   ReviewInput
	}{
		{"缺序号", ReviewInput{ManualScore: reviewScore(0), BonusScore: reviewScore(0)}},
		{"缺主观分", ReviewInput{ExpectedRunSeq: reviewSeq(1), BonusScore: reviewScore(0)}},
		{"缺加分", ReviewInput{ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(0)}},
		{"全缺", ReviewInput{ReviewComment: "覆盖尝试"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.review.Review(e.ctx, e.staffID(), submissionID, tc.in)
			asAppError(t, err, response.CodeBadRequest)
			after := e.mustSubmission(t, submissionID)
			if after.ManualScore == nil || *after.ManualScore != 24 ||
				after.BonusScore != 2 || after.ReviewComment != "原始评语" {
				t.Fatalf("不完整请求不得覆盖既有评分: %+v", after)
			}
			if len(after.MemberSnapshot) != 1 || after.MemberSnapshot[0].Weight != 0.9 ||
				after.MemberSnapshot[0].Offset != 1 {
				t.Fatalf("不完整请求不得覆盖成员快照: %+v", after.MemberSnapshot)
			}
			if !after.IsFinal || after.ReviewedAt == nil || !after.ReviewedAt.Equal(*before.ReviewedAt) {
				t.Fatalf("不完整请求不得改动正式版与批阅时间: %+v", after)
			}
		})
	}

	// 明确填写 0 分必须合法并覆盖。
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(0), BonusScore: reviewScore(0),
		ReviewComment: "",
	}); err != nil {
		t.Fatalf("显式 0 分应可保存: %v", err)
	}
	after := e.mustSubmission(t, submissionID)
	if after.ManualScore == nil || *after.ManualScore != 0 || after.BonusScore != 0 ||
		after.ReviewComment != "" {
		t.Fatalf("显式 0 分与空评语应生效: %+v", after)
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].FinalScore == nil {
		t.Fatalf("应仍有个人成绩: %v %+v", err, grades)
	}
	// 客观 30 + 主观 0 + 加分 0，权重 1（本次未传系数）→ 30
	if *grades[0].FinalScore != 30 {
		t.Fatalf("个人成绩应为 30，实际 %v", *grades[0].FinalScore)
	}
}

// itoaKey 生成 member_adjustments 的键。
func itoaKey(userID int64) string {
	return fmt.Sprintf("%d", userID)
}

// TestGradedAndLatestDetailsDivergeAfterRetest 验证批阅后重测得分变化时，
// 固化明细与实时明细可分别读取且互不影响。
func TestGradedAndLatestDetailsDivergeAfterRetest(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if score != 30 {
		t.Fatalf("首测应 30 分，实际 %v", score)
	}
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}

	// 收紧规则使重测只得水印 10 分（规则项 0 分）。
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Rules[0].Assertion.Expected = float64(99)
	payload.OnlineRules[0] = payload.OfflineSlotsAndRules.Rules[0]
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, submissionID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)

	progress, err := e.review.Progress(e.ctx, exp.ID, "", "")
	if err != nil || len(progress.Groups) != 1 {
		t.Fatalf("读取进度失败: %v %+v", err, progress)
	}
	final := progress.Groups[0].FinalSubmission
	if final == nil {
		t.Fatal("应有正式版")
	}
	// 实时：run_seq 2、有效版本 2、总分 10；固化：run_seq 1、总分 30。
	if final.RunSeq != 2 || final.ValidRunSeq == nil || *final.ValidRunSeq != 2 || final.AutoScore != 10 {
		t.Fatalf("实时评测应为 run_seq 2 / 10 分: %+v", final)
	}
	if final.GradedRunSeq == nil || *final.GradedRunSeq != 1 ||
		final.GradedAutoScore == nil || *final.GradedAutoScore != 30 {
		t.Fatalf("固化应保留 run_seq 1 / 30 分: %+v", final)
	}
	if len(final.GradedResults) != 2 || len(final.ValidationResults) != 2 {
		t.Fatalf("两份明细都应完整: 固化 %d 实时 %d", len(final.GradedResults), len(final.ValidationResults))
	}
	gradedRule := final.GradedResults[1]
	latestRule := final.ValidationResults[1]
	if gradedRule.Awarded != 20 || gradedRule.Status != "PASS" {
		t.Fatalf("固化明细应保留原通过项 20 分: %+v", gradedRule)
	}
	if latestRule.Awarded != 0 || latestRule.Status != "FAIL" {
		t.Fatalf("实时明细应反映重测失败: %+v", latestRule)
	}
	// 个人成绩仍按固化分：30 + 10 = 40
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != 40 {
		t.Fatalf("个人成绩应仍为 40: %v %+v", err, grades)
	}
}
