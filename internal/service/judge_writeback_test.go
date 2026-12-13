package service

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
)

// enqueueAndClaim 完成一次入队并同步领取任务。
func (e *judgeEnv) enqueueAndClaim(t *testing.T, submissionID int64, staff bool) judge.Claimed {
	t.Helper()
	if _, err := e.svc.RunJudge(e.ctx, e.userID, staff, submissionID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if !ok || claimed.SubmissionID != submissionID {
		t.Fatalf("应领取到提交 %d，实际 %+v/%v", submissionID, claimed, ok)
	}
	return claimed
}

// backdateStarted 把 TESTING 任务的开始时间回拨，模拟卡死。
func (e *judgeEnv) backdateStarted(t *testing.T, submissionID int64, seconds int) {
	t.Helper()
	if err := e.db.Exec(
		"UPDATE submissions SET started_at = NOW() - make_interval(secs => ?) WHERE id = ?",
		seconds, submissionID).Error; err != nil {
		t.Fatalf("回拨 started_at 失败: %v", err)
	}
}

// TestJudgeWriteBackTerminalStatuses 验证终态判定表的三类有效终态。
func TestJudgeWriteBackTerminalStatuses(t *testing.T) {
	cases := []struct {
		name   string
		award  float64
		status string
	}{
		{"满分", 30, model.TestStatusPassed},
		{"部分通过", 10, model.TestStatusPartialPassed},
		{"有效零分", 0, model.TestStatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newJudgeEnv(t)
			exp := e.offlineExperiment(t)
			sub := e.submitOffline(t, exp.ID, "")
			claimed := e.enqueueAndClaim(t, sub.ID, false)

			out := judge.Outcome{Claimed: claimed, Awarded: tc.award, Total: 30,
				Results: []judge.CheckResultItem{{CheckID: "r", Title: "规则", Score: 30,
					Awarded: tc.award, Status: judge.StatusPass}}}
			if err := e.queue.WriteOutcome(e.ctx, out); err != nil {
				t.Fatalf("写回失败: %v", err)
			}
			stored := e.mustSubmission(t, sub.ID)
			if stored.TestStatus != tc.status {
				t.Fatalf("终态应为 %s，实际 %s", tc.status, stored.TestStatus)
			}
			if stored.AutoScore != tc.award {
				t.Fatalf("auto_score 应为 %v，实际 %v", tc.award, stored.AutoScore)
			}
			if stored.ValidRunSeq == nil || *stored.ValidRunSeq != claimed.RunSeq {
				t.Fatalf("有效评测必须写回 valid_run_seq，实际 %+v", stored.ValidRunSeq)
			}
			if stored.ValidJudgedAt == nil || stored.JudgedAt == nil {
				t.Fatal("有效终态必须写回 judged_at/valid_judged_at")
			}
			if stored.LastError != "" {
				t.Fatalf("有效终态应清空 last_error，实际 %q", stored.LastError)
			}
			if len(stored.ValidationResults) != 1 {
				t.Fatalf("有效终态应写回逐项明细，实际 %+v", stored.ValidationResults)
			}
		})
	}
}

// TestJudgeWriteBackRejectsStaleRunSeq 验证过期 Worker 不得覆盖新结果。
func TestJudgeWriteBackRejectsStaleRunSeq(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	claimed := e.enqueueAndClaim(t, sub.ID, false)

	// 模拟孤儿重置：run_seq 递增并把状态退回 QUEUED。
	e.backdateStarted(t, sub.ID, 61)
	affected, err := e.queue.ResetOrphans(e.ctx)
	if err != nil || affected != 1 {
		t.Fatalf("孤儿重置失败: %v/%d", err, affected)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusQueued || stored.RunSeq != claimed.RunSeq+1 {
		t.Fatalf("孤儿重置应退回 QUEUED 并递增 run_seq，实际 %s/%d", stored.TestStatus, stored.RunSeq)
	}

	// 旧 Worker 持旧 run_seq 写回必须被拒绝。
	out := judge.Outcome{Claimed: claimed, Awarded: 30, Total: 30}
	if err := e.queue.WriteOutcome(e.ctx, out); err != nil {
		t.Fatalf("过期写回不应返回错误: %v", err)
	}
	stored = e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusQueued || stored.AutoScore != 0 || stored.ValidRunSeq != nil {
		t.Fatalf("过期 Worker 绝不覆盖新结果，实际 %s/%v/%v",
			stored.TestStatus, stored.AutoScore, stored.ValidRunSeq)
	}
}

// TestJudgeSystemErrorPreservesValidScore 验证重测系统故障保留上一次有效成绩。
func TestJudgeSystemErrorPreservesValidScore(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)
	first := e.mustSubmission(t, sub.ID)
	if first.TestStatus != model.TestStatusPassed || first.ValidRunSeq == nil {
		t.Fatalf("首次评测应满分有效，实际 %s/%v", first.TestStatus, first.ValidRunSeq)
	}
	firstValidAt := *first.ValidJudgedAt

	// 重测落 SYSTEM_ERROR：保留 auto_score、valid_run_seq 与逐项明细。
	claimed := e.enqueueAndClaim(t, sub.ID, false)
	if err := e.queue.WriteOutcome(e.ctx, judge.Outcome{Claimed: claimed,
		SystemError: "ClickHouse 探活失败"}); err != nil {
		t.Fatalf("系统故障写回失败: %v", err)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusSystemError {
		t.Fatalf("应记 SYSTEM_ERROR，实际 %s", stored.TestStatus)
	}
	if stored.AutoScore != 30 || stored.ValidRunSeq == nil || *stored.ValidRunSeq != *first.ValidRunSeq {
		t.Fatalf("系统故障必须保留上一次有效成绩，实际 %v/%v", stored.AutoScore, stored.ValidRunSeq)
	}
	if !stored.ValidJudgedAt.Equal(firstValidAt) {
		t.Fatal("系统故障不得改写 valid_judged_at")
	}
	if len(stored.ValidationResults) != 2 {
		t.Fatalf("系统故障应保留逐项明细，实际 %d 条", len(stored.ValidationResults))
	}
	if !strings.Contains(stored.LastError, "探活失败") {
		t.Fatalf("应写入系统级诊断，实际 %q", stored.LastError)
	}

	// 系统故障后仍可按旧有效分选版（该提交保持正式版）。
	if !stored.IsFinal {
		t.Fatal("重测系统故障不应影响正式版归属")
	}
}

// TestJudgeRetestSameSubmissionLowersValidScore 验证同一提交正常完成的重测即使降分也覆盖有效成绩。
func TestJudgeRetestSameSubmissionLowersValidScore(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)
	first := e.mustSubmission(t, sub.ID)
	if first.AutoScore != 30 || first.ValidRunSeq == nil {
		t.Fatalf("首次评测应为 30 分有效，实际 %v/%v", first.AutoScore, first.ValidRunSeq)
	}

	// 管理员收紧规则（分值不变仍兼容）：同一提交重测后不再达标。
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Rules[0].SQL = "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary"
	payload.OfflineSlotsAndRules.Rules[0].Assertion = judge.Assertion{
		Op: judge.OpEq, Column: "cnt", Expected: float64(20)}
	payload.OnlineRules[0] = payload.OfflineSlotsAndRules.Rules[0]
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	e.runAll(t)

	stored := e.mustSubmission(t, sub.ID)
	// 水印仍达标（10 分），规则项因规则收紧为 0 分；总分从 30 降为 10 并覆盖有效成绩。
	if stored.TestStatus != model.TestStatusPartialPassed || stored.AutoScore != 10 {
		t.Fatalf("正常完成的重测应覆盖为新的有效成绩，实际 %s/%v", stored.TestStatus, stored.AutoScore)
	}
	if stored.ValidRunSeq == nil || *stored.ValidRunSeq != stored.RunSeq {
		t.Fatalf("重测必须写回新的 valid_run_seq，实际 %v（run_seq %d）", stored.ValidRunSeq, stored.RunSeq)
	}
}

// TestFinalVersionKeepsHigherScore 验证低分提交不会取代高分正式版。
func TestFinalVersionKeepsHigherScore(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	high := e.submitOffline(t, exp.ID, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, high.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)

	low := e.submitOffline(t, exp.ID, "table_name,row_count\npri_cust_contact_info,1\n")
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, low.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)

	if got := e.mustSubmission(t, low.ID); got.TestStatus != model.TestStatusPartialPassed {
		t.Fatalf("低分提交只有水印得分，实际 %s/%v", got.TestStatus, got.AutoScore)
	}
	var final model.Submission
	if err := e.db.Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
		exp.ID, e.groupID).First(&final).Error; err != nil {
		t.Fatal(err)
	}
	if final.ID != high.ID {
		t.Fatalf("有效 30 分应优于部分得分，实际正式版 %d", final.ID)
	}
}

// TestJudgeRetestKeepsHighScoreWhileQueued 验证重测在途时不清空既有有效成绩。
func TestJudgeRetestKeepsHighScoreWhileQueued(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)

	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusQueued {
		t.Fatalf("重测应进入 QUEUED，实际 %s", stored.TestStatus)
	}
	if stored.AutoScore != 30 || stored.ValidRunSeq == nil {
		t.Fatalf("重测在途必须保留上一次有效成绩，实际 %v/%v", stored.AutoScore, stored.ValidRunSeq)
	}
	if !stored.IsFinal {
		t.Fatal("重测在途不应丢失正式版资格")
	}
}

// TestJudgeWriteBackFailureKeepsTestingForOrphanRecovery 验证写回失败后由孤儿重置兜底。
func TestJudgeWriteBackFailureKeepsTestingForOrphanRecovery(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	claimed := e.enqueueAndClaim(t, sub.ID, false)

	// 注入故障：终态 UPDATE 失败。
	if err := e.db.Callback().Update().Before("gorm:update").Register("test:fail_terminal_write",
		func(tx *gorm.DB) {
			if tx.Statement.Table == "submissions" && slices.Contains(tx.Statement.Selects, "test_status") {
				_ = tx.AddError(errors.New("注入的终态写回失败"))
			}
		}); err != nil {
		t.Fatal(err)
	}
	err := e.queue.WriteOutcome(e.ctx, judge.Outcome{Claimed: claimed, Awarded: 30, Total: 30})
	if err == nil {
		t.Fatal("写回失败应返回错误")
	}
	if err := e.db.Callback().Update().Remove("test:fail_terminal_write"); err != nil {
		t.Fatal(err)
	}
	if stored := e.mustSubmission(t, sub.ID); stored.TestStatus != model.TestStatusTesting {
		t.Fatalf("写回失败必须保留 TESTING 等待兜底，实际 %s", stored.TestStatus)
	}

	// 孤儿重置把任务退回 QUEUED 并递增 run_seq，新 Worker 可正常写回。
	e.backdateStarted(t, sub.ID, 61)
	if _, err := e.queue.ResetOrphans(e.ctx); err != nil {
		t.Fatal(err)
	}
	reclaimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil || !ok {
		t.Fatalf("重置后应可重新领取: %v/%v", ok, err)
	}
	if reclaimed.RunSeq != claimed.RunSeq+1 {
		t.Fatalf("重置后 run_seq 应递增为 %d，实际 %d", claimed.RunSeq+1, reclaimed.RunSeq)
	}
	if err := e.queue.WriteOutcome(e.ctx, judge.Outcome{Claimed: reclaimed, Awarded: 30, Total: 30}); err != nil {
		t.Fatalf("重新执行后写回失败: %v", err)
	}
	if stored := e.mustSubmission(t, sub.ID); stored.TestStatus != model.TestStatusPassed {
		t.Fatalf("重新执行后应正常进入终态，实际 %s", stored.TestStatus)
	}
}

// TestJudgeTimeoutOutcomeWrittenBack 验证整体 15s 预算耗尽后仍用独立上下文落库，不卡 TESTING。
func TestJudgeTimeoutOutcomeWrittenBack(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	claimed := e.enqueueAndClaim(t, sub.ID, false)

	out := judge.Outcome{Claimed: claimed, Total: 30, TimedOut: true, Awarded: 10,
		Results: []judge.CheckResultItem{
			{CheckID: "wm", Title: "水印", Score: 10, Awarded: 10, Status: judge.StatusPass},
			{CheckID: "r", Title: "规则", Score: 20, Status: judge.StatusTimeout, Message: "整体 15s 预算耗尽"},
		}}
	if err := e.queue.WriteOutcome(e.ctx, out); err != nil {
		t.Fatalf("超时终态写回失败: %v", err)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusPartialPassed {
		t.Fatalf("超时后应按已完成项计分为 PARTIAL_PASSED，实际 %s", stored.TestStatus)
	}
	if stored.AutoScore != 10 || stored.ValidRunSeq == nil {
		t.Fatalf("超时后仍须写回有效成绩，实际 %v/%v", stored.AutoScore, stored.ValidRunSeq)
	}
}

// TestJudgeResetOrphansOnlyStale 验证孤儿重置只处理超过 60s 的 TESTING。
func TestJudgeResetOrphansOnlyStale(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	claimed := e.enqueueAndClaim(t, sub.ID, false)

	affected, err := e.queue.ResetOrphans(e.ctx)
	if err != nil || affected != 0 {
		t.Fatalf("刚领取的任务不应被判为孤儿: %v/%d", err, affected)
	}
	e.backdateStarted(t, sub.ID, 61)
	affected, err = e.queue.ResetOrphans(e.ctx)
	if err != nil || affected != 1 {
		t.Fatalf("超 60s 的 TESTING 应被重置: %v/%d", err, affected)
	}
	_ = claimed
}

// TestJudgeRecoverTestingOnStartup 验证启动恢复把 TESTING 退回 QUEUED 以便重启续跑。
func TestJudgeRecoverTestingOnStartup(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	claimed := e.enqueueAndClaim(t, sub.ID, false)

	if err := e.queue.RecoverTesting(e.ctx); err != nil {
		t.Fatalf("启动恢复失败: %v", err)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusQueued {
		t.Fatalf("启动恢复应退回 QUEUED，实际 %s", stored.TestStatus)
	}
	if stored.RunSeq != claimed.RunSeq {
		t.Fatalf("启动恢复不得递增 run_seq（保留原任务），实际 %d", stored.RunSeq)
	}
	if stored.QueuedAt == nil {
		t.Fatal("启动恢复应保证 queued_at 非空以保证领取顺序")
	}
}
