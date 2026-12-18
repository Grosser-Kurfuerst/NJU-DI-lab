package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// reviewEnv 在评测夹具之上装配批阅服务，可完整走「提交 → 评测 → 批阅」链路。
type reviewEnv struct {
	*judgeEnv
	review *ReviewService
}

// newReviewEnv 构造批阅夹具。
func newReviewEnv(t *testing.T) *reviewEnv {
	t.Helper()
	base := newJudgeEnv(t)
	return &reviewEnv{judgeEnv: base, review: NewReviewService(base.db)}
}

// staffID 返回批阅操作人（复用提交人 ID 作为 reviewer，不影响业务语义）。
func (e *reviewEnv) staffID() int64 { return e.userID }

// judgedSubmission 完成一次离线提交并评测，返回提交 ID 与实时分。
func (e *reviewEnv) judgedSubmission(t *testing.T, experimentID int64, csv string) (int64, float64) {
	t.Helper()
	sub := e.submitOffline(t, experimentID, csv)
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	e.runAll(t)
	stored := e.mustSubmission(t, sub.ID)
	return sub.ID, stored.AutoScore
}

// setGroupWatermarks 更新小组预期水印（JSONB 列需显式序列化）。
func (e *reviewEnv) setGroupWatermarks(t *testing.T, groupID int64, watermarks []string) {
	t.Helper()
	if watermarks == nil {
		watermarks = []string{}
	}
	raw, err := json.Marshal(watermarks)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec("UPDATE lab_groups SET expected_watermarks = ?::jsonb WHERE id = ?",
		string(raw), groupID).Error; err != nil {
		t.Fatalf("更新小组水印失败: %v", err)
	}
}

// judgeOutcomeSystemError 构造一次系统故障终态（保留既有有效成绩）。
func judgeOutcomeSystemError(claimed judge.Claimed) judge.Outcome {
	return judge.Outcome{Claimed: claimed, SystemError: "ClickHouse 探活失败"}
}

// reviewInput 构造一份合法评分请求。
func reviewInput(runSeq int, manual, bonus float64) ReviewInput {
	return ReviewInput{ExpectedRunSeq: reviewSeq(runSeq), ManualScore: reviewScore(manual),
		BonusScore: reviewScore(bonus), ReviewComment: "完成度良好"}
}

// reviewSeq 构造必填序号指针。
func reviewSeq(v int) *int { return &v }

// reviewScore 构造必填分值指针。
func reviewScore(v float64) *float64 { return &v }

// TestReviewProgressCoversAllGroups 验证进度总览覆盖未提交/待批阅/已批阅并支持筛选。
func TestReviewProgressCoversAllGroups(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)

	// 第一组：已评测未批阅。
	pendingID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	// 第二组：零提交。
	emptyGroup := model.LabGroup{GroupNo: 2, Name: "空组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&emptyGroup).Error; err != nil {
		t.Fatal(err)
	}
	// 第三组：已批阅。
	reviewedUser := e.newOtherStudent(t)
	reviewedGroup := model.LabGroup{GroupNo: 3, Name: "已批组", ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&reviewedGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: reviewedGroup.ID, UserID: reviewedUser}).Error; err != nil {
		t.Fatal(err)
	}
	up := e.upload(t)
	e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
	saved, err := e.store.SaveTemp(strings.NewReader(tenTablesCSV()), 1<<20, ".csv", nil)
	if err != nil {
		t.Fatal(err)
	}
	up.OfflineCSV["tables_summary"] = saved
	reviewedSub, err := e.subs.Submit(e.ctx, reviewedUser, exp.ID, reviewedGroup.ID, up)
	if err != nil {
		t.Fatalf("第三组提交失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, reviewedUser, true, reviewedSub.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)
	if _, err := e.review.Review(e.ctx, e.staffID(), reviewedSub.ID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}

	all, err := e.review.Progress(e.ctx, exp.ID, "", "")
	if err != nil {
		t.Fatalf("读取进度失败: %v", err)
	}
	if len(all.Groups) != 3 {
		t.Fatalf("应以小组为左表返回 3 组，实际 %d", len(all.Groups))
	}
	byID := make(map[int64]GroupProgressDTO, len(all.Groups))
	for _, group := range all.Groups {
		byID[group.GroupID] = group
	}
	empty := byID[emptyGroup.ID]
	if empty.SubmissionCount != 0 || empty.ReviewStatus != ReviewStatusNotSubmitted ||
		empty.LatestSubmittedAt != nil || empty.FinalSubmission != nil {
		t.Fatalf("零提交小组状态不正确: %+v", empty)
	}
	pending := byID[e.groupID]
	if pending.ReviewStatus != ReviewStatusPendingReview || pending.FinalSubmission == nil ||
		pending.FinalSubmission.ID != pendingID || pending.SubmissionCount != 1 {
		t.Fatalf("待批阅小组状态不正确: %+v", pending)
	}
	if pending.FinalSubmission.AutoScore != 30 || pending.FinalSubmission.ValidRunSeq == nil {
		t.Fatalf("正式版摘要应含实时分与有效版本: %+v", pending.FinalSubmission)
	}
	if len(pending.Members) != 1 || pending.Members[0].Weight != 1 {
		t.Fatalf("应返回当前组员与默认权重: %+v", pending.Members)
	}
	reviewed := byID[reviewedGroup.ID]
	if reviewed.ReviewStatus != ReviewStatusReviewed || reviewed.FinalSubmission.ReviewedAt == nil {
		t.Fatalf("已批阅小组状态不正确: %+v", reviewed)
	}

	for filter, want := range map[string]int{
		ProgressFilterAll: 3, ProgressFilterNotSubmitted: 1,
		ProgressFilterPendingReview: 1, ProgressFilterReviewed: 1,
	} {
		got, err := e.review.Progress(e.ctx, exp.ID, filter, "")
		if err != nil {
			t.Fatalf("筛选 %s 失败: %v", filter, err)
		}
		if len(got.Groups) != want {
			t.Fatalf("筛选 %s 应返回 %d 组，实际 %d", filter, want, len(got.Groups))
		}
	}
	if _, err := e.review.Progress(e.ctx, exp.ID, "bogus", ""); err == nil {
		t.Fatal("非法筛选值应报错")
	}
	keyword, err := e.review.Progress(e.ctx, exp.ID, "", "李四")
	if err != nil || len(keyword.Groups) != 1 || keyword.Groups[0].GroupID != reviewedGroup.ID {
		t.Fatalf("关键词筛选应命中对应小组: %v %+v", err, keyword)
	}
}

// TestReviewFreezesObjectiveAndSurvivesRetest 验证批阅固化客观分/版本/明细/成员快照；
// 同版重测覆盖自身实时分后，总评按「截止前各版最高有效客观分」与「正式版批阅时客观分」较大值计算，
// 正式版自身批阅时客观分保底不降；在实时分上重新保存评分后固化客观分随之下调。
func TestReviewFreezesObjectiveAndSurvivesRetest(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if score != 30 {
		t.Fatalf("首测应为 30 分，实际 %v", score)
	}

	dto, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(5), ReviewComment: "很好",
		MemberAdjustments: map[string]model.MemberAdjustment{
			fmt.Sprintf("%d", e.userID): {Weight: 0.8, Offset: -2},
		},
	})
	if err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	if !dto.IsFinal || !dto.FinalManualSelected || dto.ReviewedAt == nil {
		t.Fatalf("批阅后应为唯一手动指定正式版: %+v", dto)
	}
	if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 30 {
		t.Fatalf("应固化客观分 30，实际 %v", dto.GradedAutoScore)
	}
	if dto.GradedRunSeq == nil || *dto.GradedRunSeq != 1 {
		t.Fatalf("应固化有效评测序号 1，实际 %v", dto.GradedRunSeq)
	}
	if len(dto.GradedResults) != 2 {
		t.Fatalf("应固化逐项明细，实际 %d 条", len(dto.GradedResults))
	}
	if len(dto.MemberSnapshot) != 1 || dto.MemberSnapshot[0].Weight != 0.8 || dto.MemberSnapshot[0].Offset != -2 {
		t.Fatalf("成员快照应含个人系数: %+v", dto.MemberSnapshot)
	}
	// 个人最终成绩：(30+10+5)*0.8-2 = 34
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 34 {
		t.Fatalf("个人最终成绩应为 34: %v %+v", err, items)
	}

	// 批阅后重测（规则收紧使实时分下降），正式版批阅时客观分 30 仍保底，固化成绩与个人成绩不变。
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Rules[0].Assertion.Expected = float64(99)
	payload.OnlineRules[0] = payload.OfflineSlotsAndRules.Rules[0]
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, submissionID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	e.runAll(t)
	stored := e.mustSubmission(t, submissionID)
	if stored.AutoScore != 10 {
		t.Fatalf("重测后实时分应为 10（仅水印），实际 %v", stored.AutoScore)
	}
	if stored.GradedAutoScore == nil || *stored.GradedAutoScore != 30 ||
		stored.GradedRunSeq == nil || *stored.GradedRunSeq != 1 {
		t.Fatalf("重测不得改写固化客观分与版本: %+v", stored)
	}
	if len(stored.GradedResults) != 2 {
		t.Fatalf("重测不得改写固化明细，实际 %d 条", len(stored.GradedResults))
	}
	if !stored.IsFinal {
		t.Fatal("已批阅正式版不得被重测夺走")
	}
	items, err = e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 34 {
		t.Fatalf("重测后个人最终成绩仍应为 34: %v %+v", err, items)
	}

	// 助教在当前版本（实时 10 分）重新保存评分后，graded_auto_score 更新为 10 且总评下降：(10+10+5)*0.8-2=18。
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
		ExpectedRunSeq: reviewSeq(2), ManualScore: reviewScore(10), BonusScore: reviewScore(5),
		MemberAdjustments: map[string]model.MemberAdjustment{
			fmt.Sprintf("%d", e.userID): {Weight: 0.8, Offset: -2},
		},
	}); err != nil {
		t.Fatalf("重新保存评分失败: %v", err)
	}
	stored = e.mustSubmission(t, submissionID)
	if stored.GradedAutoScore == nil || *stored.GradedAutoScore != 10 ||
		stored.GradedRunSeq == nil || *stored.GradedRunSeq != 2 {
		t.Fatalf("重新保存后应固化当前实时分 10 与序号 2: %+v", stored)
	}
	items, err = e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 18 {
		t.Fatalf("重新保存后个人最终成绩应降至 18: %v %+v", err, items)
	}
}

// TestReviewRejectsStaleAndUnjudged 验证 40910：旧序号、在途、未测与无有效分的系统异常。
func TestReviewRejectsStaleAndUnjudged(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)

	t.Run("未评测", func(t *testing.T) {
		sub := e.submitOffline(t, exp.ID, tenTablesCSV())
		_, err := e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(0, 10, 0))
		asAppError(t, err, response.CodeReviewStale)
	})

	t.Run("排队中", func(t *testing.T) {
		sub := e.submitOffline(t, exp.ID, tenTablesCSV())
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatal(err)
		}
		_, err := e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(1, 10, 0))
		asAppError(t, err, response.CodeReviewStale)
	})

	t.Run("旧序号", func(t *testing.T) {
		submissionID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
		// 打开批阅页后同组重测：run_seq 前进，旧 expected_run_seq 必须被拒绝。
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, submissionID); err != nil {
			t.Fatal(err)
		}
		_, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(1, 10, 0))
		asAppError(t, err, response.CodeReviewStale)
		e.runAll(t)
		if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(2, 10, 0)); err != nil {
			t.Fatalf("刷新后按新序号应可批阅: %v", err)
		}
	})

	t.Run("系统异常且无有效分", func(t *testing.T) {
		sub := e.submitOffline(t, exp.ID, tenTablesCSV())
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatal(err)
		}
		claimed, ok, err := e.queue.claimOne(e.ctx)
		if err != nil || !ok {
			t.Fatalf("领取失败: %v/%v", ok, err)
		}
		if err := e.queue.WriteOutcome(e.ctx, judgeOutcomeSystemError(claimed)); err != nil {
			t.Fatal(err)
		}
		_, err = e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(1, 10, 0))
		asAppError(t, err, response.CodeReviewStale)
	})
}

// TestReviewPureManualNotTested 验证纯人工实验可在 NOT_TESTED 直接批阅并固化 0 客观分。
func TestReviewPureManualNotTested(t *testing.T) {
	e := newReviewEnv(t)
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
	sub, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err != nil {
		t.Fatalf("纯人工提交失败: %v", err)
	}

	dto, err := e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(0, 80, 5))
	if err != nil {
		t.Fatalf("纯人工实验应可直接批阅: %v", err)
	}
	if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 0 ||
		dto.GradedRunSeq == nil || *dto.GradedRunSeq != 0 {
		t.Fatalf("纯人工应固化客观分 0 与序号 0: %+v", dto)
	}
	progress, err := e.review.Progress(e.ctx, exp.ID, ProgressFilterReviewed, "")
	if err != nil || len(progress.Groups) != 1 {
		t.Fatalf("纯人工批阅后应归入已批阅: %v %+v", err, progress)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 85 {
		t.Fatalf("个人成绩应为 85: %v %+v", err, items)
	}
}

// TestReviewAcceptsZeroScoreAndSystemErrorWithValid 验证有效零分与重测失败保留有效分均可批阅。
func TestReviewAcceptsZeroScoreAndSystemErrorWithValid(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)

	t.Run("有效零分", func(t *testing.T) {
		// 只有 1 张表且小组水印命中 → 水印 10 分；改用无水印小组构造 0 分。
		e.setGroupWatermarks(t, e.groupID, nil)
		submissionID, score := e.judgedSubmission(t, exp.ID, "table_name,row_count\nonly_one,1\n")
		if score != 0 {
			t.Fatalf("应构造有效 0 分，实际 %v", score)
		}
		dto, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(1, 0, 0))
		if err != nil {
			t.Fatalf("有效 0 分应可批阅: %v", err)
		}
		if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 0 {
			t.Fatalf("应固化有效 0 分: %+v", dto)
		}
	})

	t.Run("重测失败保留有效分", func(t *testing.T) {
		e.setGroupWatermarks(t, e.groupID, []string{"wm-a"})
		submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
		if score != 30 {
			t.Fatalf("首测应 30 分，实际 %v", score)
		}
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, submissionID); err != nil {
			t.Fatal(err)
		}
		claimed, ok, err := e.queue.claimOne(e.ctx)
		if err != nil || !ok {
			t.Fatalf("领取失败: %v/%v", ok, err)
		}
		if err := e.queue.WriteOutcome(e.ctx, judgeOutcomeSystemError(claimed)); err != nil {
			t.Fatal(err)
		}
		dto, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(2, 10, 0))
		if err != nil {
			t.Fatalf("重测系统异常但保留有效分应可批阅: %v", err)
		}
		if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 30 ||
			dto.GradedRunSeq == nil || *dto.GradedRunSeq != 1 {
			t.Fatalf("应按上一次有效评测固化: %+v", dto)
		}
	})
}

// TestReviewValidatesScoreRanges 校验主观分/加分/个人系数范围与成员归属。
func TestReviewValidatesScoreRanges(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	outsider := e.newOtherStudent(t)

	// 每个用例基于合法请求只改一处，确保命中目标校验而非必填校验。
	cases := []struct {
		name  string
		patch func(in *ReviewInput)
	}{
		{"主观分超上限", func(in *ReviewInput) { in.ManualScore = reviewScore(41) }},
		{"主观分为负", func(in *ReviewInput) { in.ManualScore = reviewScore(-1) }},
		{"加分超上限", func(in *ReviewInput) { in.BonusScore = reviewScore(10000) }},
		{"加分为负", func(in *ReviewInput) { in.BonusScore = reviewScore(-1) }},
		{"权重超范围", func(in *ReviewInput) {
			in.MemberAdjustments = map[string]model.MemberAdjustment{
				fmt.Sprintf("%d", e.userID): {Weight: 2.5}}
		}},
		{"加减分超范围", func(in *ReviewInput) {
			in.MemberAdjustments = map[string]model.MemberAdjustment{
				fmt.Sprintf("%d", e.userID): {Weight: 1, Offset: 101}}
		}},
		{"非本组成员", func(in *ReviewInput) {
			in.MemberAdjustments = map[string]model.MemberAdjustment{
				fmt.Sprintf("%d", outsider): {Weight: 1}}
		}},
		{"缺少序号", func(in *ReviewInput) { in.ExpectedRunSeq = nil }},
		{"缺少主观分", func(in *ReviewInput) { in.ManualScore = nil }},
		{"缺少加分", func(in *ReviewInput) { in.BonusScore = nil }},
		{"序号为负", func(in *ReviewInput) { in.ExpectedRunSeq = reviewSeq(-1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := reviewInput(1, 10, 0)
			tc.patch(&in)
			_, err := e.review.Review(e.ctx, e.staffID(), submissionID, in)
			asAppError(t, err, response.CodeBadRequest)
		})
	}
	if stored := e.mustSubmission(t, submissionID); stored.ReviewedAt != nil {
		t.Fatal("校验失败不得留下批阅痕迹")
	}
}

// TestSetFinalSwitchesVersionAndProtectsReviewed 验证手动切版与已批阅版保护。
func TestSetFinalSwitchesVersionAndProtectsReviewed(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	firstID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	secondID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())

	dto, err := e.review.SetFinal(e.ctx, firstID, nil)
	if err != nil {
		t.Fatalf("切版失败: %v", err)
	}
	if !dto.IsFinal || !dto.FinalManualSelected {
		t.Fatalf("切版后应为手动指定正式版: %+v", dto)
	}
	var finals int64
	if err := e.db.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
		Count(&finals).Error; err != nil {
		t.Fatal(err)
	}
	if finals != 1 {
		t.Fatalf("必须唯一正式版，实际 %d", finals)
	}
	// 新提交不得夺走手动指定版。
	thirdID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if stored := e.mustSubmission(t, thirdID); stored.IsFinal {
		t.Fatal("手动指定正式版不应被新提交覆盖")
	}
	if stored := e.mustSubmission(t, secondID); stored.IsFinal {
		t.Fatal("旧正式版应已清除")
	}
	if _, err := e.review.SetFinal(e.ctx, 999999, nil); err == nil {
		t.Fatal("不存在的提交应报错")
	}
}

// judgedSubmissionFor 用指定学生与小组完成一次离线提交并评测，返回提交 ID 与实时分。
func (e *reviewEnv) judgedSubmissionFor(t *testing.T, userID, groupID, experimentID int64, csv string) (int64, float64) {
	t.Helper()
	up := e.upload(t)
	e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
	saved, err := e.store.SaveTemp(strings.NewReader(csv), 1<<20, ".csv", nil)
	if err != nil {
		t.Fatalf("写入 CSV 失败: %v", err)
	}
	up.OfflineCSV["tables_summary"] = saved
	sub, err := e.subs.Submit(e.ctx, userID, experimentID, groupID, up)
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, true, sub.ID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	e.runAll(t)
	stored := e.mustSubmission(t, sub.ID)
	return sub.ID, stored.AutoScore
}

// setAutoScore 直接覆盖提交的当前实时客观分（模拟同版重测或另一版本评测结果）。
func (e *reviewEnv) setAutoScore(t *testing.T, submissionID int64, score float64) {
	t.Helper()
	if err := e.db.Exec("UPDATE submissions SET auto_score = ? WHERE id = ?", score, submissionID).Error; err != nil {
		t.Fatalf("更新提交分数失败: %v", err)
	}
}

// expectGroupProgress 断言单组进度的组最高候选与生效客观分及来源。
func (e *reviewEnv) expectGroupProgress(t *testing.T, experimentID int64,
	bestScore *float64, bestID *int64, effectiveScore *float64, effectiveID *int64) GroupProgressDTO {
	t.Helper()
	progress, err := e.review.Progress(e.ctx, experimentID, "", "")
	if err != nil || len(progress.Groups) != 1 {
		t.Fatalf("读取进度失败: %v %+v", err, progress)
	}
	group := progress.Groups[0]
	sameFloat := func(got *float64, want *float64) bool {
		if got == nil || want == nil {
			return got == nil && want == nil
		}
		return *got == *want
	}
	sameInt := func(got *int64, want *int64) bool {
		if got == nil || want == nil {
			return got == nil && want == nil
		}
		return *got == *want
	}
	if !sameFloat(group.BestAutoScore, bestScore) || !sameInt(group.BestAutoSubmissionID, bestID) ||
		!sameFloat(group.EffectiveAutoScore, effectiveScore) || !sameInt(group.EffectiveAutoSourceID, effectiveID) {
		t.Fatalf("进度客观分不符：best=%v/%v effective=%v/%v，期望 best=%v/%v effective=%v/%v",
			group.BestAutoScore, group.BestAutoSubmissionID,
			group.EffectiveAutoScore, group.EffectiveAutoSourceID,
			bestScore, bestID, effectiveScore, effectiveID)
	}
	return group
}

func scorePtr(v float64) *float64 { return &v }
func idPtr(v int64) *int64        { return &v }

// TestSeparateScoringSameVersionRetest 验证同版重测 30 → 50 → 0 时总评 34 → 50 → 34：
// 重测会覆盖该版分数，正式版批阅时客观分 30 作为保底不变。
func TestSeparateScoringSameVersionRetest(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if score != 30 {
		t.Fatalf("首测应为 30 分，实际 %v", score)
	}
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(5),
		MemberAdjustments: map[string]model.MemberAdjustment{
			fmt.Sprintf("%d", e.userID): {Weight: 0.8, Offset: -2},
		},
	}); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	expectFinal := func(want float64) {
		t.Helper()
		items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
		if err != nil || len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != want {
			t.Fatalf("提交历史个人成绩应为 %v，实际 %v %+v", want, err, items)
		}
		grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
		if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != want {
			t.Fatalf("个人成绩接口应为 %v，实际 %v %+v", want, err, grades)
		}
	}
	// (30+10+5)*0.8-2 = 34
	expectFinal(34)
	e.expectGroupProgress(t, exp.ID, scorePtr(30), idPtr(submissionID), scorePtr(30), idPtr(submissionID))

	// 同版重测提分到 50：(50+10+5)*0.8-2 = 50
	e.setAutoScore(t, submissionID, 50)
	expectFinal(50)
	e.expectGroupProgress(t, exp.ID, scorePtr(50), idPtr(submissionID), scorePtr(50), idPtr(submissionID))

	// 再次重测回落至 0：批阅时客观分 30 保底 → (30+10+5)*0.8-2 = 34
	e.setAutoScore(t, submissionID, 0)
	expectFinal(34)
	e.expectGroupProgress(t, exp.ID, scorePtr(0), idPtr(submissionID), scorePtr(30), idPtr(submissionID))
	stored := e.mustSubmission(t, submissionID)
	if stored.GradedAutoScore == nil || *stored.GradedAutoScore != 30 {
		t.Fatalf("正式版自身批阅时客观分应保持 30: %+v", stored)
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].AutoScore == nil || *grades[0].AutoScore != 30 ||
		grades[0].AutoSourceSubmissionID == nil || *grades[0].AutoSourceSubmissionID != submissionID {
		t.Fatalf("回落 0 时生效客观分应保底 30 且来源为正式版自身: %v %+v", err, grades)
	}
}

// TestSeparateScoringCrossVersionAndPureManualSwitch 验证跨版本取最高与跨版本降分（95 → 65 → 55），
// 以及切换为纯人工后未重新保存沿用 graded_auto_score、重新保存固化 0/0/[] 的完整口径。
func TestSeparateScoringCrossVersionAndPureManualSwitch(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	v1, first := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	v2, second := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if first != 30 || second != 30 {
		t.Fatalf("两次首测均应为 30，实际 %v / %v", first, second)
	}
	e.setAutoScore(t, v1, 60)
	e.setAutoScore(t, v2, 20)
	// 批阅 v2（主观 35）：v2 自身 graded_auto_score 记 20，总评按跨版最高 60+35=95。
	dto, err := e.review.Review(e.ctx, e.staffID(), v2, reviewInput(1, 35, 0))
	if err != nil {
		t.Fatalf("批阅 v2 失败: %v", err)
	}
	if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 20 ||
		dto.GradedRunSeq == nil || *dto.GradedRunSeq != 1 {
		t.Fatalf("v2 应固化自身客观分 20，不得写入其他版本高分: %+v", dto)
	}
	expectFinal := func(want float64) {
		t.Helper()
		grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
		if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != want {
			t.Fatalf("个人最终成绩应为 %v，实际 %v %+v", want, err, grades)
		}
	}
	expectFinal(95)
	e.expectGroupProgress(t, exp.ID, scorePtr(60), idPtr(v1), scorePtr(60), idPtr(v1))
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || len(items) != 2 {
		t.Fatalf("应有 2 条历史: %v %+v", err, items)
	}
	for _, item := range items {
		if item.MyFinalScore == nil || *item.MyFinalScore != 95 {
			t.Fatalf("历史每行个人成绩均应为 95: %+v", item)
		}
		// 每条提交的 auto_score 保持自身实时分，不改成组最高分。
		if item.ID == v2 && item.AutoScore != 20 {
			t.Fatalf("v2 自身实时分应保持 20: %+v", item)
		}
		if item.ID == v1 && item.AutoScore != 60 {
			t.Fatalf("v1 自身实时分应保持 60: %+v", item)
		}
	}
	// 新版本提交响应同样带跨版生效个人成绩 95。
	if created, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t)); err != nil ||
		created.MyFinalScore == nil || *created.MyFinalScore != 95 {
		t.Fatalf("提交响应个人成绩应为 95: %v %+v", err, created)
	}

	// v1 重测在途（QUEUED）或 SYSTEM_ERROR 时，submissions.auto_score 与 valid_run_seq 保留上一次有效 60。
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, v1); err != nil {
		t.Fatalf("v1 重测入队失败: %v", err)
	}
	expectFinal(95)
	e.expectGroupProgress(t, exp.ID, scorePtr(60), idPtr(v1), scorePtr(60), idPtr(v1))
	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil || !ok {
		t.Fatalf("领取评测任务失败: %v/%v", ok, err)
	}
	if err := e.queue.WriteOutcome(e.ctx, judgeOutcomeSystemError(claimed)); err != nil {
		t.Fatal(err)
	}
	expectFinal(95)
	e.expectGroupProgress(t, exp.ID, scorePtr(60), idPtr(v1), scorePtr(60), idPtr(v1))

	// v1 重测降至 30：总评 30+35=65；再降至 0：回落至 v2 批阅时客观分 20 → 55。
	e.setAutoScore(t, v1, 30)
	expectFinal(65)
	e.expectGroupProgress(t, exp.ID, scorePtr(30), idPtr(v1), scorePtr(30), idPtr(v1))
	e.setAutoScore(t, v1, 0)
	expectFinal(55)
	e.expectGroupProgress(t, exp.ID, scorePtr(20), idPtr(v2), scorePtr(20), idPtr(v2))

	// 切换为纯人工（不重新保存）：忽略组最高候选，沿用原 graded_auto_score 20 → 总评 55。
	if err := e.db.Exec(`UPDATE experiments
		SET auto_max_score = 0, test_unit_id = NULL WHERE id = ?`, exp.ID).Error; err != nil {
		t.Fatalf("切换纯人工失败: %v", err)
	}
	expectFinal(55)
	progress, err := e.review.Progress(e.ctx, exp.ID, "", "")
	if err != nil || len(progress.Groups) != 1 || !progress.PureManual {
		t.Fatalf("纯人工实验进度标记不正确: %v %+v", err, progress)
	}
	e.expectGroupProgress(t, exp.ID, nil, nil, scorePtr(20), idPtr(v2))
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].AutoScore == nil || *grades[0].AutoScore != 20 ||
		grades[0].AutoSourceSubmissionID == nil || *grades[0].AutoSourceSubmissionID != v2 ||
		grades[0].GradedAutoScore == nil || *grades[0].GradedAutoScore != 20 {
		t.Fatalf("纯人工未重新保存应沿用 graded_auto_score 20: %v %+v", err, grades)
	}

	// 切纯人工后重新保存：固化 0 / 0 / []（不拷贝历史自动评测明细），总评 35。
	reSaved, err := e.review.Review(e.ctx, e.staffID(), v2, reviewInput(1, 35, 0))
	if err != nil {
		t.Fatalf("纯人工重新保存失败: %v", err)
	}
	if reSaved.GradedAutoScore == nil || *reSaved.GradedAutoScore != 0 ||
		reSaved.GradedRunSeq == nil || *reSaved.GradedRunSeq != 0 ||
		len(reSaved.GradedResults) != 0 {
		t.Fatalf("切纯人工重新保存应固化 0/0/[]: %+v", reSaved)
	}
	expectFinal(35)
	e.expectGroupProgress(t, exp.ID, nil, nil, scorePtr(0), idPtr(v2))
	grades, err = e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].AutoScore == nil || *grades[0].AutoScore != 0 ||
		grades[0].AutoSourceSubmissionID == nil || *grades[0].AutoSourceSubmissionID != v2 ||
		grades[0].GradedAutoScore == nil || *grades[0].GradedAutoScore != 0 ||
		grades[0].FinalScore == nil || *grades[0].FinalScore != 35 {
		t.Fatalf("纯人工重新保存后客观分应固定 0: %v %+v", err, grades)
	}
}

// TestSeparateScoringPureManualIgnoresHistoricalAuto 验证纯人工实验忽略历史自动评测分与明细：
// 未批阅生效客观分为 0、在途仍拒绝批阅、批阅固化 0/0/[]。
func TestSeparateScoringPureManualIgnoresHistoricalAuto(t *testing.T) {
	e := newReviewEnv(t)
	exp, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "纯人工切换", EvalMode: model.EvalModeBoth,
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
	sub, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, up)
	if err != nil {
		t.Fatalf("纯人工提交失败: %v", err)
	}
	// 模拟切换纯人工前遗留的自动评测结果与历史明细。
	legacy := `[{"check_id":"legacy_auto","title":"历史自动评测","score":30,"awarded":30,"status":"PASS","message":""}]`
	if err := e.db.Exec(`UPDATE submissions
		SET auto_score = 30, run_seq = 1, valid_run_seq = 1, valid_judged_at = NOW(),
		    test_status = 'PASSED', validation_results = ?::jsonb
		WHERE id = ?`, legacy, sub.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 未批阅：纯人工生效客观分固定 0，且不返回组最高候选。
	e.expectGroupProgress(t, exp.ID, nil, nil, scorePtr(0), idPtr(sub.ID))

	// 在途（TESTING）仍拒绝批阅。
	if err := e.db.Exec("UPDATE submissions SET run_seq = 2, test_status = 'TESTING' WHERE id = ?", sub.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(2, 10, 0)); err == nil {
		t.Fatal("纯人工在途提交应拒绝批阅")
	} else {
		asAppError(t, err, response.CodeReviewStale)
	}
	if err := e.db.Exec("UPDATE submissions SET run_seq = 1, test_status = 'PASSED' WHERE id = ?", sub.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 有历史有效评测序号（valid_run_seq=1）仍可按非在途状态批阅，固化 0 / 0 / []。
	dto, err := e.review.Review(e.ctx, e.staffID(), sub.ID, reviewInput(1, 80, 5))
	if err != nil {
		t.Fatalf("纯人工实验应忽略历史有效序号并可直接批阅: %v", err)
	}
	if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 0 ||
		dto.GradedRunSeq == nil || *dto.GradedRunSeq != 0 ||
		len(dto.GradedResults) != 0 {
		t.Fatalf("纯人工应固化客观分 0、序号 0 与空明细: %+v", dto)
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != 85 ||
		grades[0].AutoScore == nil || *grades[0].AutoScore != 0 ||
		grades[0].AutoSourceSubmissionID == nil || *grades[0].AutoSourceSubmissionID != sub.ID ||
		grades[0].GradedAutoScore == nil || *grades[0].GradedAutoScore != 0 {
		t.Fatalf("纯人工批阅后个人成绩应为 85 且客观分固定 0: %v %+v", err, grades)
	}
}

// TestProgressExposesCorruptReviewedRecordAndIsolatesStudents 验证损坏的已批阅记录在进度总览直接报错，
// 而无关学生的查询按 member_snapshot 先匹配再校验，不受其他组损坏记录阻断。
func TestProgressExposesCorruptReviewedRecordAndIsolatesStudents(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	validID, _ := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if _, err := e.review.Review(e.ctx, e.staffID(), validID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	other := e.newOtherStudent(t)
	otherGroup := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&otherGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: otherGroup.ID, UserID: other}).Error; err != nil {
		t.Fatal(err)
	}
	corruptID, _ := e.judgedSubmissionFor(t, other, otherGroup.ID, exp.ID, tenTablesCSV())
	if _, err := e.review.Review(e.ctx, e.staffID(), corruptID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("第二组批阅失败: %v", err)
	}
	if err := e.db.Exec("UPDATE submissions SET graded_auto_score = NULL WHERE id = ?", corruptID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := e.review.Progress(e.ctx, exp.ID, "", ""); err == nil {
		t.Fatal("进度总览应暴露损坏的已批阅记录")
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || grades[0].SubmissionID != validID ||
		grades[0].FinalScore == nil || *grades[0].FinalScore != 40 {
		t.Fatalf("学生 A 的个人成绩不应被无关组损坏记录阻断: %v %+v", err, grades)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil || len(items) != 1 || items[0].MyFinalScore == nil || *items[0].MyFinalScore != 40 {
		t.Fatalf("学生 A 的提交历史不应被无关组损坏记录阻断: %v %+v", err, items)
	}
	created, err := e.subs.Submit(e.ctx, e.userID, exp.ID, e.groupID, e.upload(t))
	if err != nil || created.MyFinalScore == nil || *created.MyFinalScore != 40 {
		t.Fatalf("提交响应不应被无关组损坏记录阻断: %v %+v", err, created)
	}
}

// TestSeparateScoringPureManualSwitchKeepsSingleVersionGraded 验证单版已批阅 30 切换为纯人工后，
// 未重新保存仍沿用 graded_auto_score 30（不回落为 0）。
func TestSeparateScoringPureManualSwitchKeepsSingleVersionGraded(t *testing.T) {
	e := newReviewEnv(t)
	exp := e.offlineExperiment(t)
	submissionID, score := e.judgedSubmission(t, exp.ID, tenTablesCSV())
	if score != 30 {
		t.Fatalf("首测应为 30 分，实际 %v", score)
	}
	if _, err := e.review.Review(e.ctx, e.staffID(), submissionID, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	expectFinal := func(want float64) {
		t.Helper()
		grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
		if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != want ||
			grades[0].AutoScore == nil || *grades[0].AutoScore != 30 {
			t.Fatalf("个人最终成绩应为 %v 且生效客观分 30: %v %+v", want, err, grades)
		}
	}
	expectFinal(40)
	if err := e.db.Exec(`UPDATE experiments SET auto_max_score = 0, test_unit_id = NULL WHERE id = ?`, exp.ID).Error; err != nil {
		t.Fatalf("切换纯人工失败: %v", err)
	}
	expectFinal(40)
	e.expectGroupProgress(t, exp.ID, nil, nil, scorePtr(30), idPtr(submissionID))
}
