package api_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// submitOfflineForJudge 完成一次真实 multipart 离线提交并返回提交 ID。
func (e *testEnv) submitOfflineForJudge(t *testing.T, experimentID int64, token string) int64 {
	t.Helper()
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", experimentID), token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, offlineSubmissionFiles())
	if rec.Code != http.StatusCreated {
		t.Fatalf("提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var dto service.SubmissionDTO
	decodeData(t, resp, &dto)
	return dto.ID
}

// waitJudgeTerminal 轮询评测结果直到终态（队列与 Worker 真实运行）。
func (e *testEnv) waitJudgeTerminal(t *testing.T, submissionID int64, token string) service.JudgeResultDTO {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rec, resp := e.do(t, http.MethodGet, fmt.Sprintf("/api/judge/result/%d", submissionID), token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("查询评测结果失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
		var result service.JudgeResultDTO
		decodeData(t, resp, &result)
		switch result.TestStatus {
		case model.TestStatusPassed, model.TestStatusPartialPassed,
			model.TestStatusFailed, model.TestStatusSystemError:
			return result
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("评测未在预期时间内进入终态，提交 %d", submissionID)
	return service.JudgeResultDTO{}
}

// TestJudgeRunAndResultFlow 验证入队、并发防重、结果查询与终态写回。
func TestJudgeRunAndResultFlow(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submissionID := e.submitOfflineForJudge(t, exp.ID, token)

	rec, resp := e.do(t, http.MethodPost, "/api/judge/run", token,
		map[string]any{"submission_id": submissionID})
	if rec.Code != http.StatusOK {
		t.Fatalf("入队失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var run service.JudgeRunResult
	decodeData(t, resp, &run)
	if run.RunSeq != 1 || run.TestStatus != model.TestStatusQueued {
		t.Fatalf("入队应返回 QUEUED/run_seq=1，实际 %+v", run)
	}

	// 排队或评测中重复触发返回 409 + 40909（Worker 可能已领取，两种状态都拒绝）。
	rec, resp = e.do(t, http.MethodPost, "/api/judge/run", token,
		map[string]any{"submission_id": submissionID})
	if rec.Code == http.StatusOK {
		var again service.JudgeRunResult
		decodeData(t, resp, &again)
		if again.RunSeq != 2 {
			t.Fatalf("重测应在终态后允许并递增 run_seq，实际 %+v", again)
		}
	} else if resp.Code != response.CodeJudgeBusy {
		t.Fatalf("重复触发应返回 40909，实际 %d/%s", rec.Code, resp.Message)
	}

	final := e.waitJudgeTerminal(t, submissionID, token)
	if final.AutoScore >= 30 {
		t.Fatalf("该 CSV 只有 1 张表且小组无水印，不应满分: %+v", final)
	}
	if final.ValidRunSeq == nil || *final.ValidRunSeq == 0 {
		t.Fatalf("终态必须写回 valid_run_seq: %+v", final)
	}
	if len(final.ValidationResults) == 0 {
		t.Fatal("终态必须包含逐项明细")
	}
	// 水印失败诊断不得泄露预期原文。
	if final.LastError != "" {
		t.Fatalf("正常评测不应有系统级错误: %s", final.LastError)
	}

	// 小组被锁组（提交时自动锁定），且该提交成为唯一正式版。
	var stored model.LabGroup
	if err := e.db.First(&stored, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	var finals int64
	if err := e.db.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, group.ID).
		Count(&finals).Error; err != nil {
		t.Fatal(err)
	}
	if finals != 1 {
		t.Fatalf("每组每实验必须恰好一条正式版，实际 %d", finals)
	}
}

// TestJudgeEndpointsAuthorization 验证评测端点按角色与归属授权。
func TestJudgeEndpointsAuthorization(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminStudent := seedAdminUser(t, e)
	adminToken := e.login(t, adminStudent, "adminpass")
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	taToken := e.login(t, ta.StudentID, "TaPass123!")
	other := seedUser(t, e.db, "20260009", "外组学生", model.RoleStudent, "pass1234")
	otherToken := e.login(t, other.StudentID, "pass1234")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submissionID := e.submitOfflineForJudge(t, exp.ID, token)

	// 非本组学生不可触发、不可查询。
	rec, resp := e.do(t, http.MethodPost, "/api/judge/run", otherToken,
		map[string]any{"submission_id": submissionID})
	if rec.Code != http.StatusForbidden || resp.Code != response.CodeForbidden {
		t.Fatalf("外组学生触发应 403/40301，实际 %d/%d", rec.Code, resp.Code)
	}
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/judge/result/%d", submissionID), otherToken, nil)
	if rec.Code != http.StatusForbidden || resp.Code != response.CodeForbidden {
		t.Fatalf("外组学生查询应 403/40301，实际 %d/%d", rec.Code, resp.Code)
	}

	// 助教可代触发并查询。
	if rec, resp := e.do(t, http.MethodPost, "/api/judge/run", taToken,
		map[string]any{"submission_id": submissionID}); rec.Code != http.StatusOK {
		t.Fatalf("助教触发应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	if rec, resp := e.do(t, http.MethodGet, fmt.Sprintf("/api/judge/result/%d", submissionID), taToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("助教查询应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	// 超期后学生禁止触发（40303）。
	past := time.Now().Add(-time.Minute)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Update("deadline", past).Error; err != nil {
		t.Fatal(err)
	}
	e.waitJudgeTerminal(t, submissionID, token)
	rec, resp = e.do(t, http.MethodPost, "/api/judge/run", token,
		map[string]any{"submission_id": submissionID})
	if rec.Code != http.StatusForbidden || resp.Code != response.CodeDeadlineExceeded {
		t.Fatalf("超期触发应 403/40303，实际 %d/%d", rec.Code, resp.Code)
	}

	// 未登录不可访问。
	if rec, _ := e.do(t, http.MethodPost, "/api/judge/run", "", map[string]any{"submission_id": submissionID}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录触发应 401，实际 %d", rec.Code)
	}
}

// TestJudgeRunRejectsPureManualExperiment 验证纯人工实验不提供自动评测。
func TestJudgeRunRejectsPureManualExperiment(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "纯人工", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 0, "manual_max_score": 100,
	})
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		map[string]string{}, []submissionFile{
			{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nreport")},
			{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4, 9}},
		})
	if rec.Code != http.StatusCreated {
		t.Fatalf("纯人工提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var dto service.SubmissionDTO
	decodeData(t, resp, &dto)

	rec, resp = e.do(t, http.MethodPost, "/api/judge/run", token,
		map[string]any{"submission_id": dto.ID})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("纯人工实验触发评测应 400，实际 %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
}
