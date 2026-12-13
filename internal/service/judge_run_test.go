package service

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// TestRunJudgeEnqueuesWithSnapshot 验证入队固化规则版本与水印快照，且不清空既有有效成绩。
func TestRunJudgeEnqueuesWithSnapshot(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")

	result, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
	if err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if result.RunSeq != 1 || result.TestStatus != model.TestStatusQueued {
		t.Fatalf("入队应返回 run_seq=1 与 QUEUED，实际 %+v", result)
	}
	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusQueued || stored.RunSeq != 1 {
		t.Fatalf("提交应进入 QUEUED/run_seq=1，实际 %s/%d", stored.TestStatus, stored.RunSeq)
	}
	if stored.TestUnitID == nil || *stored.TestUnitID != *exp.TestUnitID {
		t.Fatalf("入队必须固化 test_unit_id，实际 %+v", stored.TestUnitID)
	}
	if stored.TestUnitVersion == nil || *stored.TestUnitVersion != 1 {
		t.Fatalf("入队必须固化最新快照版本 1，实际 %+v", stored.TestUnitVersion)
	}
	if len(stored.WatermarkSnapshot) != 1 || stored.WatermarkSnapshot[0] != "wm-a" {
		t.Fatalf("入队必须固化该组水印快照，实际 %+v", stored.WatermarkSnapshot)
	}
	if stored.QueuedAt == nil || stored.StartedAt != nil || stored.JudgedAt != nil {
		t.Fatalf("入队应写 queued_at 并清空 started_at/judged_at: %+v", stored)
	}
	if stored.ValidRunSeq != nil {
		t.Fatalf("首次入队不应产生有效成绩: %+v", stored.ValidRunSeq)
	}
}

// TestRunJudgeRejectsDuplicateWhileQueued 验证排队/评测中重复触发返回 40909。
func TestRunJudgeRejectsDuplicateWhileQueued(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("首次入队失败: %v", err)
	}
	_, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
	asAppError(t, err, response.CodeJudgeBusy)

	// 置为 TESTING 后依然拒绝重复触发。
	if err := e.db.Model(&model.Submission{}).Where("id = ?", sub.ID).
		Update("test_status", model.TestStatusTesting).Error; err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
	asAppError(t, err, response.CodeJudgeBusy)
}

// TestRunJudgeConcurrentTrigger 验证并发触发只入队一次，其余返回 40909。
func TestRunJudgeConcurrentTrigger(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")

	const callers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	busy := 0
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
			mu.Lock()
			defer mu.Unlock()
			var appErr *response.AppError
			switch {
			case err == nil:
				success++
			case errors.As(err, &appErr) && appErr.Code == response.CodeJudgeBusy:
				busy++
			}
		}()
	}
	wg.Wait()
	if success != 1 || busy != callers-1 {
		t.Fatalf("并发触发应只成功 1 次、其余 40909，实际成功 %d 忙碌 %d", success, busy)
	}
	if stored := e.mustSubmission(t, sub.ID); stored.RunSeq != 1 {
		t.Fatalf("并发触发只能推进一次 run_seq，实际 %d", stored.RunSeq)
	}
}

// TestRunJudgeAuthorizationAndDeadline 验证非本组 40301、超期 40303，且助教可代触发。
func TestRunJudgeAuthorizationAndDeadline(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	other := e.newOtherStudent(t)
	staff := e.newStaff(t)

	_, err := e.svc.RunJudge(e.ctx, other, false, sub.ID)
	asAppError(t, err, response.CodeForbidden)

	if _, err := e.svc.RunJudge(e.ctx, staff, true, sub.ID); err != nil {
		t.Fatalf("助教应可代触发评测: %v", err)
	}
	// 重置为终态后测试超期。
	if err := e.db.Model(&model.Submission{}).Where("id = ?", sub.ID).
		Updates(map[string]any{"test_status": model.TestStatusNotTested}).Error; err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Update("deadline", past).Error; err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
	asAppError(t, err, response.CodeDeadlineExceeded)

	// 超期后助教仍可代触发（批阅流程需要）。
	if _, err := e.svc.RunJudge(e.ctx, staff, true, sub.ID); err != nil {
		t.Fatalf("超期后助教仍应可代触发: %v", err)
	}
}

// TestRunJudgeRejectsIncompatibleRules 验证规则不兼容变更后入队返回 40005。
func TestRunJudgeRejectsIncompatibleRules(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")

	// 最新规则新增一个必传离线槽位，旧提交不可能具备。
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Slots = append(payload.OfflineSlotsAndRules.Slots, judge.OfflineSlot{
		SlotKey: "orders", Filename: "orders.csv", TableName: "orders",
		Required: true, MaxRows: 100,
		Columns: []judge.OfflineColumn{{Name: "order_id", Type: "TEXT", Required: true}},
	})
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}
	_, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID)
	appErr := asAppError(t, err, response.CodeTestUnitIncompatible)
	if !strings.Contains(appErr.Message, "orders") || !strings.Contains(appErr.Message, "重新提交") {
		t.Fatalf("不兼容提示应指明槽位并要求重新提交，实际 %q", appErr.Message)
	}
	if stored := e.mustSubmission(t, sub.ID); stored.TestStatus != model.TestStatusNotTested {
		t.Fatalf("不兼容时不得入队，实际 %s", stored.TestStatus)
	}
}

// TestJudgeTaskUsesEnqueuedSnapshot 验证规则更新后旧任务仍按入队时的快照执行。
func TestJudgeTaskUsesEnqueuedSnapshot(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, "")
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}

	// 入队后把规则改成 v2（分值不变，仍兼容），任务必须继续使用 v1 快照。
	payload := rulePayload(20)
	payload.ExportScriptHint = "v2-hint"
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("更新规则失败: %v", err)
	}

	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil || !ok {
		t.Fatalf("领取任务失败: %v/%v", ok, err)
	}
	task, err := e.queue.LoadTask(e.ctx, claimed)
	if err != nil {
		t.Fatalf("装配任务失败: %v", err)
	}
	if task.Payload.Version != 1 {
		t.Fatalf("必须使用入队固化的 v1 快照，实际 v%d", task.Payload.Version)
	}
	if task.Payload.ExportScriptHint == "v2-hint" {
		t.Fatal("任务不得读取最新规则，只能用入队快照")
	}
	if task.Payload.OfflineSlotsAndRules.Rules[0].Score != 20 {
		t.Fatalf("快照分值应为入队时的 20，实际 %v", task.Payload.OfflineSlotsAndRules.Rules[0].Score)
	}
}

// TestJudgeResultAuthorizationAndRedaction 验证结果查询权限与敏感性脱敏。
func TestJudgeResultAuthorizationAndRedaction(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	e.runAll(t)

	result, err := e.svc.JudgeResult(e.ctx, e.userID, false, sub.ID)
	if err != nil {
		t.Fatalf("组成员应可查询结果: %v", err)
	}
	if result.TestStatus != model.TestStatusPassed || result.AutoScore != 30 {
		t.Fatalf("水印 10 + 规则 20 应全部通过，实际 %s/%v", result.TestStatus, result.AutoScore)
	}
	if len(result.ValidationResults) != 2 {
		t.Fatalf("应有 2 条逐项明细，实际 %d", len(result.ValidationResults))
	}

	// 非本组学生 403，助教可读。
	other := e.newOtherStudent(t)
	_, err = e.svc.JudgeResult(e.ctx, other, false, sub.ID)
	asAppError(t, err, response.CodeForbidden)
	if _, err := e.svc.JudgeResult(e.ctx, other, true, sub.ID); err != nil {
		t.Fatalf("助教应可读取结果: %v", err)
	}

	// 结果视图中不得出现预期水印原文与凭据字段。
	text := judgeResultJSON(t, result)
	for _, secret := range []string{"wm-a", "ch_auth_params_enc", "password", "SELECT"} {
		if strings.Contains(text, secret) {
			t.Fatalf("结果视图泄露了敏感内容 %q: %s", secret, text)
		}
	}
}
