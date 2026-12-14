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

// TestReviewFreezesObjectiveAndSurvivesRetest 验证批阅固化客观分/版本/明细/成员快照，
// 且批阅后重测不改变已批阅成绩。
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

	// 批阅后重测（规则收紧使实时分下降），固化成绩与个人成绩必须不变。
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
