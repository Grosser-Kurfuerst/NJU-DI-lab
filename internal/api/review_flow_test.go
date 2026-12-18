package api_test

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// reviewFixture 是批阅接口的 HTTP 夹具：管理员、助教、本组学生与外组学生。
type reviewFixture struct {
	env          *testEnv
	experiment   service.ExperimentDetailDTO
	adminToken   string
	taToken      string
	studentToken string
	otherToken   string
	group        model.LabGroup
	submissionID int64
}

// newReviewFixture 创建规则绑定实验并完成一次离线提交与评测。
func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	e := newTestEnv(t)
	studentToken, group := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	taToken := e.login(t, ta.StudentID, "TaPass123!")
	other := seedUser(t, e.db, "20260009", "外组学生", model.RoleStudent, "pass1234")
	otherToken := e.login(t, other.StudentID, "pass1234")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	if err := e.db.Exec("UPDATE lab_groups SET expected_watermarks = ?::jsonb WHERE id = ?",
		`["wm-a"]`, group.ID).Error; err != nil {
		t.Fatalf("设置小组水印失败: %v", err)
	}
	submissionID := e.submitOfflineForJudge(t, exp.ID, studentToken)
	if rec, resp := e.do(t, http.MethodPost, "/api/judge/run", studentToken,
		map[string]any{"submission_id": submissionID}); rec.Code != http.StatusOK {
		t.Fatalf("触发评测失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	e.waitJudgeTerminal(t, submissionID, studentToken)
	return &reviewFixture{
		env: e, experiment: exp, adminToken: adminToken, taToken: taToken,
		studentToken: studentToken, otherToken: otherToken, group: group, submissionID: submissionID,
	}
}

// TestReviewEndpointsAuthorization 验证 TA/ADMIN 可访问批阅接口，学生一律 403。
func TestReviewEndpointsAuthorization(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	progressPath := fmt.Sprintf("/api/admin/experiments/%d/submissions", f.experiment.ID)
	reviewPath := fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID)
	setFinalPath := fmt.Sprintf("/api/admin/submissions/%d/set-final", f.submissionID)

	for _, token := range []string{f.adminToken, f.taToken} {
		if rec, resp := e.do(t, http.MethodGet, progressPath, token, nil); rec.Code != http.StatusOK {
			t.Fatalf("TA/ADMIN 读取进度应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
	}
	for _, token := range []string{f.studentToken, f.otherToken} {
		if rec, _ := e.do(t, http.MethodGet, progressPath, token, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("学生读取进度应 403，实际 %d", rec.Code)
		}
		if rec, _ := e.do(t, http.MethodPost, setFinalPath, token, map[string]any{}); rec.Code != http.StatusForbidden {
			t.Fatalf("学生切版应 403，实际 %d", rec.Code)
		}
		if rec, _ := e.do(t, http.MethodPost, reviewPath, token,
			map[string]any{"expected_run_seq": 1, "manual_score": 10, "bonus_score": 0}); rec.Code != http.StatusForbidden {
			t.Fatalf("学生批阅应 403，实际 %d", rec.Code)
		}
	}
	if rec, _ := e.do(t, http.MethodGet, progressPath, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录读取进度应 401，实际 %d", rec.Code)
	}
}

// TestReviewAndSetFinalHTTPFlow 验证 HTTP 批阅、切版、40910 与空请求体兼容。
func TestReviewAndSetFinalHTTPFlow(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	reviewPath := fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID)
	setFinalPath := fmt.Sprintf("/api/admin/submissions/%d/set-final", f.submissionID)

	// 空请求体切版（{} 与完全无 body 均兼容）。
	for _, body := range []any{nil, map[string]any{}} {
		if rec, resp := e.do(t, http.MethodPost, setFinalPath, f.taToken, body); rec.Code != http.StatusOK {
			t.Fatalf("空请求体切版应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
	}

	// 旧 expected_run_seq → 409 + 40910。
	rec, resp := e.do(t, http.MethodPost, reviewPath, f.taToken,
		map[string]any{"expected_run_seq": 0, "manual_score": 10, "bonus_score": 0})
	if rec.Code != http.StatusConflict || resp.Code != response.CodeReviewStale {
		t.Fatalf("旧序号应 409/40910，实际 %d/%d", rec.Code, resp.Code)
	}

	// 正常批阅。
	rec, resp = e.do(t, http.MethodPost, reviewPath, f.taToken, map[string]any{
		"expected_run_seq": 1, "manual_score": 10, "bonus_score": 5, "review_comment": "完成度良好",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var dto service.ReviewSubmissionDTO
	decodeData(t, resp, &dto)
	if dto.GradedAutoScore == nil || *dto.GradedAutoScore == 0 || dto.ReviewedAt == nil {
		t.Fatalf("批阅应固化客观分与时间: %+v", dto)
	}
	if len(dto.MemberSnapshot) != 1 || dto.MemberSnapshot[0].StudentID != "20260001" {
		t.Fatalf("应固化成员快照: %+v", dto.MemberSnapshot)
	}

	// 学生端可见个人最终成绩与评语。
	rec, resp = e.do(t, http.MethodGet,
		fmt.Sprintf("/api/submissions/group?experiment_id=%d", f.experiment.ID), f.studentToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("学生读取提交历史失败: %d", rec.Code)
	}
	var items []service.SubmissionDTO
	decodeData(t, resp, &items)
	if len(items) != 1 || items[0].MyFinalScore == nil {
		t.Fatalf("学生应看到个人最终成绩: %+v", items)
	}
	if items[0].ReviewComment != "完成度良好" || items[0].GradedAutoScore == nil {
		t.Fatalf("学生应看到评语与固化客观分: %+v", items[0])
	}
	// 学生视图不得包含 ClickHouse 凭据密文。
	if strings.Contains(string(resp.Data), "ch_auth_params_enc") ||
		strings.Contains(string(resp.Data), "member_snapshot") {
		t.Fatalf("学生提交历史泄露了内部字段: %s", resp.Data)
	}
}

// TestReviewProgressHTTPShape 验证进度响应结构与筛选参数。
func TestReviewProgressHTTPShape(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	path := fmt.Sprintf("/api/admin/experiments/%d/submissions", f.experiment.ID)
	rec, resp := e.do(t, http.MethodGet, path+"?status=pending_review", f.taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取进度失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var progress service.ExperimentProgressDTO
	decodeData(t, resp, &progress)
	if len(progress.Groups) != 1 || progress.Groups[0].FinalSubmission == nil {
		t.Fatalf("应返回待批阅小组与正式版摘要: %+v", progress)
	}
	group := progress.Groups[0]
	if group.LatestSubmittedAt == nil || group.SubmissionCount != 1 ||
		group.ReviewStatus != service.ReviewStatusPendingReview {
		t.Fatalf("进度字段不正确: %+v", group)
	}
	if group.FinalSubmission.ValidRunSeq == nil || group.FinalSubmission.LastError != "" {
		t.Fatalf("正式版摘要应含有效版本与 last_error 字段: %+v", group.FinalSubmission)
	}
	if len(group.Members) != 1 || group.Members[0].Weight != 1 {
		t.Fatalf("应返回组员与默认权重: %+v", group.Members)
	}
	if group.BestAutoScore == nil || group.BestAutoSubmissionID == nil ||
		*group.BestAutoSubmissionID != f.submissionID ||
		group.EffectiveAutoScore == nil || group.EffectiveAutoSourceID == nil ||
		*group.EffectiveAutoSourceID != f.submissionID ||
		*group.BestAutoScore != group.FinalSubmission.AutoScore ||
		*group.EffectiveAutoScore != *group.BestAutoScore {
		t.Fatalf("进度应返回组最高与生效客观分及来源: %+v", group)
	}
	if rec, _ := e.do(t, http.MethodGet, path+"?status=bogus", f.taToken, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法筛选应 400，实际 %d", rec.Code)
	}
}

// TestSetFinalConflictHTTPDetails 验证切回已批阅历史版返回 40911 与 details.conflicts。
func TestSetFinalConflictHTTPDetails(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	// A 组批阅当前提交。
	reviewPath := fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID)
	if rec, resp := e.do(t, http.MethodPost, reviewPath, f.adminToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 10, "bonus_score": 0}); rec.Code != http.StatusOK {
		t.Fatalf("A 组批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	// A 组再交一版并切为正式版（未批阅）。
	secondID := e.submitOfflineForJudge(t, f.experiment.ID, f.studentToken)
	if rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/set-final", secondID), f.adminToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("切到未批阅版失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	// 学生调入 B 组，B 组提交、评测并批阅。
	var student model.User
	if err := e.db.Where("student_id = ?", "20260001").First(&student).Error; err != nil {
		t.Fatal(err)
	}
	groupB := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&groupB).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", student.ID).
		Update("group_id", groupB.ID).Error; err != nil {
		t.Fatal(err)
	}
	subB := e.submitOfflineForJudge(t, f.experiment.ID, f.studentToken)
	if rec, resp := e.do(t, http.MethodPost, "/api/judge/run", f.adminToken,
		map[string]any{"submission_id": subB}); rec.Code != http.StatusOK {
		t.Fatalf("B 组触发评测失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	e.waitJudgeTerminal(t, subB, f.adminToken)
	var storedB model.Submission
	if err := e.db.First(&storedB, subB).Error; err != nil {
		t.Fatal(err)
	}
	if rec, resp := e.do(t, http.MethodPost, fmt.Sprintf("/api/admin/submissions/%d/review", subB),
		f.adminToken, map[string]any{"expected_run_seq": storedB.RunSeq, "manual_score": 20, "bonus_score": 0}); rec.Code != http.StatusOK {
		t.Fatalf("B 组批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	// A 组切回已批阅 v1 → 409 + 40911 + details.conflicts。
	rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/set-final", f.submissionID), f.adminToken, nil)
	if rec.Code != http.StatusConflict || resp.Code != response.CodeOwnershipDuplicate {
		t.Fatalf("切回已批阅版应 409/40911，实际 %d/%d", rec.Code, resp.Code)
	}
	var details struct {
		Conflicts []service.OwnershipConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(resp.Details, &details); err != nil {
		t.Fatalf("解析冲突明细失败: %v (%s)", err, resp.Details)
	}
	if len(details.Conflicts) != 1 || details.Conflicts[0].StudentID != "20260001" ||
		details.Conflicts[0].PreviousGroupID != groupB.ID || details.Conflicts[0].PreviousGroupNo != 2 {
		t.Fatalf("冲突明细不正确: %+v", details.Conflicts)
	}

	// 附裁定后重试成功（移交 A 组）。
	rec, resp = e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/set-final", f.submissionID), f.adminToken,
		map[string]any{"conflict_resolutions": []map[string]any{
			{"student_id": "20260001", "owner_group_id": f.group.ID},
		}})
	if rec.Code != http.StatusOK {
		t.Fatalf("裁定后切版应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var storedA model.Submission
	if err := e.db.First(&storedA, f.submissionID).Error; err != nil {
		t.Fatal(err)
	}
	if !storedA.IsFinal || len(storedA.MemberSnapshot) != 1 {
		t.Fatalf("A 组应成为正式版且保留该学号: %+v", storedA)
	}
	if err := e.db.First(&storedB, subB).Error; err != nil {
		t.Fatal(err)
	}
	if len(storedB.MemberSnapshot) != 0 {
		t.Fatalf("B 组快照应移除该学号: %+v", storedB.MemberSnapshot)
	}
}

// TestSetFinalAcceptsChunkedBody 验证 chunked（ContentLength=-1）请求体的裁定不被忽略。
func TestSetFinalAcceptsChunkedBody(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	if rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID), f.adminToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 10, "bonus_score": 0}); rec.Code != http.StatusOK {
		t.Fatalf("批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	path := fmt.Sprintf("/api/admin/submissions/%d/set-final", f.submissionID)
	// chunked 发送非法 JSON：旧实现会静默忽略请求体并返回 200，修复后必须 400。
	req := chunkedJSONRequest(t, path, f.adminToken, `{"conflict_resolutions":`)
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("chunked 非法 JSON 应 400（旧实现会静默忽略），实际 %d %s", rec.Code, rec.Body.String())
	}
	// chunked 发送合法空裁定：应正常切版。
	req = chunkedJSONRequest(t, path, f.adminToken, `{"conflict_resolutions":[]}`)
	rec = httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunked 合法请求体切版应成功: %d %s", rec.Code, rec.Body.String())
	}
}

// chunkedJSONRequest 构造 ContentLength=-1 的 chunked JSON 请求。
func chunkedJSONRequest(t *testing.T, path, token, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	return req
}

// TestExportGradesHTTP 验证导出权限、CSV BOM、Content-Disposition 与 XLSX 可解析。
func TestExportGradesHTTP(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	// 名册是导出的权威基准，需先导入该学生与一名未注册同学。
	seedRoster(t, e.db, "20260001", "学生一")
	seedRoster(t, e.db, "20260099", "未注册同学")
	path := fmt.Sprintf("/api/admin/experiments/%d/export-grades", f.experiment.ID)

	for _, token := range []string{f.studentToken, f.otherToken} {
		if rec, _ := e.do(t, http.MethodGet, path, token, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("学生导出应 403，实际 %d", rec.Code)
		}
	}
	if rec, _ := e.do(t, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录导出应 401，实际 %d", rec.Code)
	}

	rec := e.doRaw(http.MethodGet, path+"?format=csv", f.taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("助教导出 CSV 失败: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("CSV Content-Type 不正确: %s", got)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), "filename*=UTF-8''") {
		t.Fatalf("缺少中文文件名头: %s", rec.Header().Get("Content-Disposition"))
	}
	body := rec.Body.Bytes()
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("CSV 必须带 UTF-8 BOM")
	}
	if !strings.Contains(string(body), "20260001") || !strings.Contains(string(body), "未批阅") ||
		!strings.Contains(string(body), "未注册") {
		t.Fatalf("CSV 应含名册学生与状态: %s", body)
	}
	wantHeader := []string{
		"学号", "姓名", "状态", "小组号", "小组名", "提交ID",
		"客观分", "客观分来源提交ID", "批阅时客观分",
		"主观分", "加分", "个人权重", "个人加减分", "个人最终成绩", "评语",
	}
	records, err := csv.NewReader(bytes.NewReader(body[3:])).ReadAll()
	if err != nil {
		t.Fatalf("解析 CSV 失败: %v", err)
	}
	if len(records) == 0 || len(records[0]) != 15 ||
		strings.Join(records[0], "|") != strings.Join(wantHeader, "|") {
		t.Fatalf("CSV 应输出 15 列新表头: %v", records)
	}

	rec = e.doRaw(http.MethodGet, path+"?format=xlsx", f.adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("管理员导出 XLSX 失败: %d", rec.Code)
	}
	file, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("XLSX 无法解析: %v", err)
	}
	defer func() { _ = file.Close() }()
	rows, err := file.GetRows(file.GetSheetName(0))
	if err != nil || len(rows) < 2 {
		t.Fatalf("XLSX 应含表头与数据行: %v %d", err, len(rows))
	}
	if rows[0][0] != "学号" || rows[1][0] != "20260001" {
		t.Fatalf("XLSX 内容不正确: %+v", rows[:2])
	}
	if len(rows[0]) != 15 || strings.Join(rows[0], "|") != strings.Join(wantHeader, "|") {
		t.Fatalf("XLSX 应输出 15 列新表头: %v", rows[0])
	}

	rec, resp := e.do(t, http.MethodGet, path+"?format=pdf", f.taToken, nil)
	if rec.Code != http.StatusBadRequest || resp.Code != response.CodeBadRequest {
		t.Fatalf("非法格式应 400 业务错误，实际 %d/%d", rec.Code, resp.Code)
	}
}

// TestReviewRejectsNullAndMissingScores 验证 null 与缺失必填字段返回 400 且不覆盖既有评分。
func TestReviewRejectsNullAndMissingScores(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	path := fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID)
	if rec, resp := e.do(t, http.MethodPost, path, f.adminToken, map[string]any{
		"expected_run_seq": 1, "manual_score": 24, "bonus_score": 2, "review_comment": "原始评语",
	}); rec.Code != http.StatusOK {
		t.Fatalf("首次批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	bodies := []map[string]any{
		{"expected_run_seq": 1, "manual_score": nil, "bonus_score": 0},
		{"expected_run_seq": 1, "manual_score": 0, "bonus_score": nil},
		{"expected_run_seq": nil, "manual_score": 0, "bonus_score": 0},
		{"expected_run_seq": 1, "bonus_score": 0},
		{"expected_run_seq": 1, "manual_score": 0},
		{"manual_score": 0, "bonus_score": 0},
		{"review_comment": "覆盖尝试"},
	}
	for i, body := range bodies {
		rec, resp := e.do(t, http.MethodPost, path, f.adminToken, body)
		if rec.Code != http.StatusBadRequest || resp.Code != response.CodeBadRequest {
			t.Fatalf("用例 %d 应 400/40001，实际 %d/%d %s", i, rec.Code, resp.Code, resp.Message)
		}
		var stored model.Submission
		if err := e.db.First(&stored, f.submissionID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.ManualScore == nil || *stored.ManualScore != 24 || stored.BonusScore != 2 ||
			stored.ReviewComment != "原始评语" || !stored.IsFinal || stored.ReviewedAt == nil {
			t.Fatalf("用例 %d 不得覆盖既有评分与正式版: %+v", i, stored)
		}
	}

	// 显式 0 分合法。
	if rec, resp := e.do(t, http.MethodPost, path, f.adminToken, map[string]any{
		"expected_run_seq": 1, "manual_score": 0, "bonus_score": 0, "review_comment": "",
	}); rec.Code != http.StatusOK {
		t.Fatalf("显式 0 分应可保存: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var stored model.Submission
	if err := e.db.First(&stored, f.submissionID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.ManualScore == nil || *stored.ManualScore != 0 || stored.BonusScore != 0 {
		t.Fatalf("显式 0 分应生效: %+v", stored)
	}
}

// TestMyGradesEndpoint 验证学生个人成绩接口独立于本组提交历史，且不泄露其他小组提交。
func TestMyGradesEndpoint(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	if rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID), f.adminToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 12, "bonus_score": 3,
			"review_comment": "批阅完成"}); rec.Code != http.StatusOK {
		t.Fatalf("批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	// 学生调入一个没有任何提交的新小组。
	var student model.User
	if err := e.db.Where("student_id = ?", "20260001").First(&student).Error; err != nil {
		t.Fatal(err)
	}
	newGroup := model.LabGroup{GroupNo: 7, Name: "第七组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&newGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", student.ID).
		Update("group_id", newGroup.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 本组提交历史为空，但个人成绩仍可见。
	rec, resp := e.do(t, http.MethodGet,
		fmt.Sprintf("/api/submissions/group?experiment_id=%d", f.experiment.ID), f.studentToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取提交历史失败: %d", rec.Code)
	}
	var items []service.SubmissionDTO
	decodeData(t, resp, &items)
	if len(items) != 0 {
		t.Fatalf("新组无提交，历史应为空: %+v", items)
	}

	rec, resp = e.do(t, http.MethodGet,
		fmt.Sprintf("/api/submissions/my-grades?experiment_id=%d", f.experiment.ID), f.studentToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取个人成绩失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var grades []service.MyGradeDTO
	decodeData(t, resp, &grades)
	if len(grades) != 1 {
		t.Fatalf("应有 1 条个人成绩: %+v", grades)
	}
	grade := grades[0]
	// 客观 10（该夹具规则下实时分）+ 主观 12 + 加分 3 = 25
	if grade.FinalScore == nil || *grade.FinalScore != 25 {
		t.Fatalf("个人成绩应为 25，实际 %v", grade.FinalScore)
	}
	if grade.GroupNo != 1 || grade.GroupID != f.group.ID || grade.SubmissionID != f.submissionID {
		t.Fatalf("归属应指向原批阅小组: %+v", grade)
	}
	if grade.ReviewComment != "批阅完成" {
		t.Fatalf("应带评语: %+v", grade)
	}
	if grade.AutoScore == nil || grade.AutoSourceSubmissionID == nil ||
		*grade.AutoSourceSubmissionID != f.submissionID ||
		grade.GradedAutoScore == nil || *grade.AutoScore != *grade.GradedAutoScore {
		t.Fatalf("应返回生效客观分、来源与批阅时客观分: %+v", grade)
	}
	var rawGrades []map[string]any
	if err := json.Unmarshal(resp.Data, &rawGrades); err != nil || len(rawGrades) != 1 {
		t.Fatalf("解析个人成绩原始 JSON 失败: %v %s", err, resp.Data)
	}
	if _, ok := rawGrades[0]["auto_score"]; !ok {
		t.Fatalf("个人成绩缺少 auto_score 字段: %s", resp.Data)
	}
	if _, ok := rawGrades[0]["auto_source_submission_id"]; !ok {
		t.Fatalf("个人成绩缺少 auto_source_submission_id 字段: %s", resp.Data)
	}
	// 只暴露自己的成绩，不含其他小组提交明细或文件路径。
	if strings.Contains(string(resp.Data), "report_filename") ||
		strings.Contains(string(resp.Data), "offline_files") ||
		strings.Contains(string(resp.Data), "validation_results") {
		t.Fatalf("个人成绩接口泄露了提交明细: %s", resp.Data)
	}
	// 助教与学生以外角色不可访问该学生接口。
	if rec, _ := e.do(t, http.MethodGet, "/api/submissions/my-grades", f.taToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("助教访问学生个人成绩接口应 403，实际 %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/submissions/my-grades", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，实际 %d", rec.Code)
	}
}

// TestSeparateScoringAndPureManualHTTPFlow 验证 HTTP 接口的轻量主客观分离计分：
// 跨版本最高客观分自动更新学生个人成绩，切换纯人工后沿用批阅时客观分，重新保存固化 0/0/[]。
func TestSeparateScoringAndPureManualHTTPFlow(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	if rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID), f.adminToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 12, "bonus_score": 3,
			"review_comment": "批阅完成"}); rec.Code != http.StatusOK {
		t.Fatalf("批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var original model.Submission
	if err := e.db.First(&original, f.submissionID).Error; err != nil {
		t.Fatal(err)
	}
	if original.GradedAutoScore == nil || *original.GradedAutoScore >= 60 {
		t.Fatalf("批阅固化客观分应小于 60 以便构造跨版提分: %+v", original)
	}
	graded := *original.GradedAutoScore

	// 同组再交一版并评测，把该版实时分提高到 60（高于批阅时客观分）。
	secondID := e.submitOfflineForJudge(t, f.experiment.ID, f.studentToken)
	if rec, resp := e.do(t, http.MethodPost, "/api/judge/run", f.studentToken,
		map[string]any{"submission_id": secondID}); rec.Code != http.StatusOK {
		t.Fatalf("触发评测失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	e.waitJudgeTerminal(t, secondID, f.studentToken)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", secondID).Error; err != nil {
		t.Fatal(err)
	}

	readGrade := func() service.MyGradeDTO {
		t.Helper()
		rec, resp := e.do(t, http.MethodGet,
			fmt.Sprintf("/api/submissions/my-grades?experiment_id=%d", f.experiment.ID), f.studentToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("读取个人成绩失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
		var grades []service.MyGradeDTO
		decodeData(t, resp, &grades)
		if len(grades) != 1 {
			t.Fatalf("应有 1 条个人成绩: %+v", grades)
		}
		return grades[0]
	}
	expectGrade := func(wantFinal, wantAuto, wantGraded float64, wantSource int64) {
		t.Helper()
		grade := readGrade()
		if grade.FinalScore == nil || *grade.FinalScore != wantFinal ||
			grade.AutoScore == nil || *grade.AutoScore != wantAuto ||
			grade.GradedAutoScore == nil || *grade.GradedAutoScore != wantGraded ||
			grade.AutoSourceSubmissionID == nil || *grade.AutoSourceSubmissionID != wantSource {
			t.Fatalf("个人成绩应为 final=%v auto=%v graded=%v source=%d，实际 %+v",
				wantFinal, wantAuto, wantGraded, wantSource, grade)
		}
	}
	// 跨版最高 60 + 主观 12 + 加分 3 = 75。
	expectGrade(60+12+3, 60, graded, secondID)

	progressPath := fmt.Sprintf("/api/admin/experiments/%d/submissions", f.experiment.ID)
	readProgress := func() service.ExperimentProgressDTO {
		t.Helper()
		rec, resp := e.do(t, http.MethodGet, progressPath, f.taToken, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("读取进度失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
		var progress service.ExperimentProgressDTO
		decodeData(t, resp, &progress)
		if len(progress.Groups) != 1 {
			t.Fatalf("应有 1 个小组: %+v", progress)
		}
		return progress
	}
	group := readProgress().Groups[0]
	if group.BestAutoScore == nil || *group.BestAutoScore != 60 ||
		group.BestAutoSubmissionID == nil || *group.BestAutoSubmissionID != secondID ||
		group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != 60 ||
		group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != secondID {
		t.Fatalf("进度应取跨版最高 60 与来源 %d: %+v", secondID, group)
	}

	// 切换为纯人工（不重新保存）：忽略组最高，沿用批阅时客观分。
	if err := e.db.Exec(`UPDATE experiments
		SET auto_max_score = 0, test_unit_id = NULL WHERE id = ?`, f.experiment.ID).Error; err != nil {
		t.Fatal(err)
	}
	expectGrade(graded+12+3, graded, graded, f.submissionID)
	progress := readProgress()
	group = progress.Groups[0]
	if !progress.PureManual || group.BestAutoScore != nil || group.BestAutoSubmissionID != nil ||
		group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != graded ||
		group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != f.submissionID {
		t.Fatalf("纯人工未重新保存应沿用批阅时客观分 %v: %+v", graded, progress)
	}

	// 切纯人工后重新保存：固化 0 / 0 / []，最终 0+12+3=15。
	rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID), f.adminToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 12, "bonus_score": 3, "review_comment": "纯人工复核"})
	if rec.Code != http.StatusOK {
		t.Fatalf("纯人工重新保存失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var saved service.ReviewSubmissionDTO
	decodeData(t, resp, &saved)
	if saved.GradedAutoScore == nil || *saved.GradedAutoScore != 0 ||
		saved.GradedRunSeq == nil || *saved.GradedRunSeq != 0 || len(saved.GradedResults) != 0 {
		t.Fatalf("切纯人工重新保存应固化 0/0/[]: %+v", saved)
	}
	expectGrade(12+3, 0, 0, f.submissionID)
	group = readProgress().Groups[0]
	if group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != 0 ||
		group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != f.submissionID {
		t.Fatalf("纯人工重新保存后进度生效客观分应固定 0: %+v", group)
	}
}

// TestReviewProgressPostUpdateHTTPFlow 验证批阅进度接口暴露 post_review_update 与
// latest_report_submission_id：未批阅/批阅后无更新为 NONE，增量更新报告后为 REPORT，
// 仅更新 CSV 不改写最新报告 ID。
func TestReviewProgressPostUpdateHTTPFlow(t *testing.T) {
	f := newReviewFixture(t)
	e := f.env
	progressPath := fmt.Sprintf("/api/admin/experiments/%d/submissions", f.experiment.ID)
	readGroup := func() (service.GroupProgressDTO, string) {
		t.Helper()
		rec, resp := e.do(t, http.MethodGet, progressPath, f.taToken, nil)
		if rec.Code != http.StatusOK || resp.Code != 0 {
			t.Fatalf("读取进度失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
		}
		var progress service.ExperimentProgressDTO
		decodeData(t, resp, &progress)
		for _, group := range progress.Groups {
			if group.GroupID == f.group.ID {
				return group, string(resp.Data)
			}
		}
		t.Fatalf("进度中缺少小组 %d: %s", f.group.ID, resp.Data)
		return service.GroupProgressDTO{}, ""
	}

	// 未批阅：NONE，最新报告 ID 为空且 JSON 显式输出字段。
	group, raw := readGroup()
	if group.PostReviewUpdate != service.PostReviewUpdateNone || group.LatestReportSubmissionID != nil {
		t.Fatalf("未批阅应为 NONE/null: %+v", group)
	}
	if !strings.Contains(raw, `"post_review_update":"NONE"`) ||
		!strings.Contains(raw, `"latest_report_submission_id":null`) {
		t.Fatalf("进度 JSON 缺少新增字段或空值形态不正确: %s", raw)
	}

	// 批阅 v1 后无后续提交：保持 NONE。
	if rec, resp := e.do(t, http.MethodPost,
		fmt.Sprintf("/api/admin/submissions/%d/review", f.submissionID), f.taToken,
		map[string]any{"expected_run_seq": 1, "manual_score": 10, "bonus_score": 0}); rec.Code != http.StatusOK {
		t.Fatalf("批阅失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	group, _ = readGroup()
	if group.ReviewStatus != service.ReviewStatusReviewed ||
		group.PostReviewUpdate != service.PostReviewUpdateNone || group.LatestReportSubmissionID != nil {
		t.Fatalf("批阅后无后续提交应为 NONE: %+v", group)
	}

	submitPath := fmt.Sprintf("/api/experiments/%d/submit", f.experiment.ID)
	// 增量仅更新报告：成绩沿用 v1，进度提示有新报告并指向新提交。
	rec, resp := e.submitMultipart(t, submitPath, f.studentToken,
		map[string]string{"base_submission_id": fmt.Sprintf("%d", f.submissionID)},
		[]submissionFile{{field: "report", name: "v2.pdf", content: []byte("%PDF-1.5\nv2 report")}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("增量更新报告失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var reportUpdate service.SubmissionDTO
	decodeData(t, resp, &reportUpdate)
	if reportUpdate.BaseSubmissionID == nil || *reportUpdate.BaseSubmissionID != f.submissionID ||
		len(reportUpdate.ChangedFields) != 1 || reportUpdate.ChangedFields[0] != "report" ||
		reportUpdate.ScoreInheritedFromID == nil || *reportUpdate.ScoreInheritedFromID != f.submissionID {
		t.Fatalf("增量报告提交摘要不正确: %+v", reportUpdate)
	}
	group, raw = readGroup()
	if group.PostReviewUpdate != service.PostReviewUpdateReport ||
		group.LatestReportSubmissionID == nil ||
		*group.LatestReportSubmissionID != reportUpdate.ID ||
		group.FinalSubmission == nil || group.FinalSubmission.ID != f.submissionID {
		t.Fatalf("进度应提示新报告并保持 v1 正式版: %+v", group)
	}
	if !strings.Contains(raw, `"post_review_update":"REPORT"`) {
		t.Fatalf("进度 JSON 应输出 REPORT: %s", raw)
	}

	// 再基于 v2 仅替换 CSV：不影响最新报告 ID，仍指向 v2。
	rec, resp = e.submitMultipart(t, submitPath, f.studentToken,
		map[string]string{
			"base_submission_id": fmt.Sprintf("%d", reportUpdate.ID),
			"used_eval_mode":     model.EvalModeOffline,
		},
		[]submissionFile{{field: "csv_tables_summary", name: "tables_summary.csv",
			content: []byte("table_name,row_count\npri_cust_contact_info,6\n")}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("增量更新 CSV 失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var evalUpdate service.SubmissionDTO
	decodeData(t, resp, &evalUpdate)
	if evalUpdate.TestStatus != model.TestStatusNotTested {
		t.Fatalf("仅更新 CSV 应为未测试版本: %+v", evalUpdate)
	}
	group, _ = readGroup()
	if group.PostReviewUpdate != service.PostReviewUpdateReport ||
		group.LatestReportSubmissionID == nil ||
		*group.LatestReportSubmissionID != reportUpdate.ID {
		t.Fatalf("仅更新 CSV 后最新报告 ID 应保持 v2: %+v", group)
	}
}
