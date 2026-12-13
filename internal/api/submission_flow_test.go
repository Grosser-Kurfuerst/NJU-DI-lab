package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/service"
)

// submissionFile 是 multipart 中待上传的文件。
type submissionFile struct {
	field   string
	name    string
	content []byte
}

// submitMultipart 发起一次真实 multipart 提交请求。
func (e *testEnv) submitMultipart(t *testing.T, path, token string, fields map[string]string,
	files []submissionFile) (*httptest.ResponseRecorder, apiResp) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatalf("写入表单字段失败: %v", err)
		}
	}
	for _, file := range files {
		part, err := writer.CreateFormFile(file.field, file.name)
		if err != nil {
			t.Fatalf("创建文件字段失败: %v", err)
		}
		if _, err := part.Write(file.content); err != nil {
			t.Fatalf("写入文件内容失败: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 multipart 失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec, parseResp(t, rec)
}

func offlineSubmissionFiles() []submissionFile {
	return []submissionFile{
		{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nreport-body")},
		{field: "code", name: "作业三.zip", content: []byte{'P', 'K', 3, 4, 9, 9}},
		{field: "watermark", name: "watermark.txt", content: []byte("wm-a\nwm-b\n")},
		{field: "csv_tables_summary", name: "tables_summary.csv",
			content: []byte("table_name,row_count\npri_cust_contact_info,5\n")},
	}
}

// seedBoundExperiment 创建规则单元并把实验绑定到该规则，返回实验详情。
func (e *testEnv) seedBoundExperiment(t *testing.T, adminToken string, evalMode string, autoScore float64) service.ExperimentDetailDTO {
	t.Helper()
	unit, _ := e.createTestUnit(t, adminToken, autoScore-10)
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "作业三", "eval_mode": evalMode,
		"auto_max_score": autoScore, "manual_max_score": 40,
	})
	if rec, resp := e.do(t, http.MethodPut,
		fmt.Sprintf("/api/admin/experiments/%d/test-unit", exp.ID), adminToken,
		map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusOK {
		t.Fatalf("绑定规则失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	rec, resp := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", exp.ID), adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取实验详情失败: %d", rec.Code)
	}
	var detail service.ExperimentDetailDTO
	decodeData(t, resp, &detail)
	return detail
}

func TestSubmissionSpecIsDesensitized(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)

	rec, resp := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", exp.ID), token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("学生读取实验失败: %d", rec.Code)
	}
	raw := string(resp.Data)
	var detail struct {
		SubmissionSpec struct {
			PureManual           bool   `json:"pure_manual"`
			EvalMode             string `json:"eval_mode"`
			RequiresWatermark    bool   `json:"requires_watermark"`
			ReportMaxMB          int    `json:"report_max_mb"`
			CodeMaxMB            int    `json:"code_max_mb"`
			WatermarkMaxMB       int    `json:"watermark_max_mb"`
			OfflineCSVTotalMaxMB int    `json:"offline_csv_total_max_mb"`
			OfflineSlots         []struct {
				SlotKey  string `json:"slot_key"`
				Filename string `json:"filename"`
				Required bool   `json:"required"`
				MaxRows  int    `json:"max_rows"`
				Columns  []struct {
					Name     string `json:"name"`
					Type     string `json:"type"`
					Required bool   `json:"required"`
				} `json:"columns"`
			} `json:"offline_slots"`
		} `json:"submission_spec"`
	}
	if err := json.Unmarshal(resp.Data, &detail); err != nil {
		t.Fatalf("解析 submission_spec 失败: %v", err)
	}
	spec := detail.SubmissionSpec
	if spec.EvalMode != model.EvalModeBoth || !spec.RequiresWatermark {
		t.Fatalf("提交规格不正确: %+v", spec)
	}
	if spec.ReportMaxMB != 50 || spec.CodeMaxMB != 100 || spec.WatermarkMaxMB != 2 || spec.OfflineCSVTotalMaxMB != 20 {
		t.Fatalf("规格上限不正确: %+v", spec)
	}
	if len(spec.OfflineSlots) != 1 || spec.OfflineSlots[0].SlotKey != "tables_summary" ||
		len(spec.OfflineSlots[0].Columns) != 1 || spec.OfflineSlots[0].Columns[0].Name != "table_name" {
		t.Fatalf("离线槽位规格不正确: %+v", spec.OfflineSlots)
	}
	// 绝不含评分 SQL、断言或水印原文。
	for _, leaked := range []string{"sql", "assertion", "expected_rows", "watermark_rule", "expected_watermarks", "wm-a"} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("submission_spec 泄露了 %q: %s", leaked, raw)
		}
	}

	// 纯人工实验返回 pure_manual 规格。
	manual := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "纯人工", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 0, "manual_max_score": 100,
	})
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", manual.ID), token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取纯人工实验失败: %d", rec.Code)
	}
	if !strings.Contains(string(resp.Data), `"pure_manual":true`) {
		t.Fatalf("纯人工实验应返回 pure_manual 规格: %s", string(resp.Data))
	}
}

func TestSubmitAndDownloadFlow(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submitPath := fmt.Sprintf("/api/experiments/%d/submit", exp.ID)

	rec, resp := e.submitMultipart(t, submitPath, token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, offlineSubmissionFiles())
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("离线提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var created service.SubmissionDTO
	decodeData(t, resp, &created)
	if !created.IsFinal || created.TestStatus != model.TestStatusNotTested {
		t.Fatalf("首次提交应为未评测正式版: %+v", created)
	}
	if created.ReportFilename != "报告.pdf" || created.CodeFilename != "作业三.zip" || !created.HasWatermark {
		t.Fatalf("提交文件元数据不正确: %+v", created)
	}

	// 本组学生可下载报告与源码。
	report := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/report", created.ID), token, nil)
	if report.Code != http.StatusOK || !bytes.HasPrefix(report.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("本组学生应可下载报告: %d", report.Code)
	}
	if ct := report.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("报告应为 application/pdf，实际 %q", ct)
	}
	code := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/code", created.ID), token, nil)
	if code.Code != http.StatusOK || !bytes.HasPrefix(code.Body.Bytes(), []byte{'P', 'K', 3, 4}) {
		t.Fatalf("本组学生应可下载源码包: %d", code.Code)
	}
	// Range 分段下载。
	ranged := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/report", created.ID), token,
		map[string]string{"Range": "bytes=0-4"})
	if ranged.Code != http.StatusPartialContent || !bytes.Equal(ranged.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("Range 请求应返回 206 与首段内容: %d %q", ranged.Code, ranged.Body.String())
	}
	// 助教可下载。
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	taToken := e.login(t, ta.StudentID, "TaPass123!")
	if got := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/report", created.ID), taToken, nil); got.Code != http.StatusOK {
		t.Fatalf("助教应可下载报告: %d", got.Code)
	}
	// 其他小组学生 403/40301。
	outsider := seedUser(t, e.db, "20260077", "组外学生", model.RoleStudent, "pass1234")
	otherGroup := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&otherGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: otherGroup.ID, UserID: outsider.ID}).Error; err != nil {
		t.Fatal(err)
	}
	outsiderToken := e.login(t, outsider.StudentID, "pass1234")
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/submissions/%d/report", created.ID), outsiderToken, nil)
	if rec.Code != http.StatusForbidden || resp.Code != 40301 {
		t.Fatalf("非本组学生应 403/40301，得到 %d/%d", rec.Code, resp.Code)
	}

	// 提交历史包含该版本且为正式版。
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/submissions/group?experiment_id=%d", exp.ID), token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取提交历史失败: %d", rec.Code)
	}
	var history []service.SubmissionDTO
	decodeData(t, resp, &history)
	if len(history) != 1 || history[0].ID != created.ID || !history[0].IsFinal {
		t.Fatalf("提交历史不正确: %+v", history)
	}
	if strings.Contains(string(resp.Data), "ch_auth_params_enc") {
		t.Fatal("提交历史不得输出凭据密文")
	}

	// 小组已被自动锁定。
	var groupRow model.LabGroup
	if err := e.db.First(&groupRow, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !groupRow.Locked {
		t.Fatal("提交后应自动锁组")
	}

	// 有提交的实验禁止删除。
	rec, resp = e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/experiments/%d", exp.ID), adminToken, nil)
	if rec.Code != http.StatusConflict || resp.Code != 40903 {
		t.Fatalf("有提交的实验应 409/40903，得到 %d/%d", rec.Code, resp.Code)
	}
}

func TestSubmitPureManualExperiment(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "纯人工", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 0, "manual_max_score": 100,
	})
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		nil, []submissionFile{
			{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
			{field: "code", name: "code.tar.gz", content: []byte{0x1f, 0x8b, 8, 0}},
		})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("纯人工实验提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var created service.SubmissionDTO
	decodeData(t, resp, &created)
	if created.UsedEvalMode != model.EvalModeOffline {
		t.Fatalf("纯人工提交应记为 OFFLINE，实际 %s", created.UsedEvalMode)
	}
}

func TestSubmitValidationErrors(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submitPath := fmt.Sprintf("/api/experiments/%d/submit", exp.ID)

	cases := []struct {
		name     string
		fields   map[string]string
		files    []submissionFile
		wantHTTP int
		wantCode int
	}{
		{
			name:   "伪造 PDF 魔数",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "fake.pdf", content: []byte("not a pdf")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40003,
		},
		{
			name:   "非法源码扩展名",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.rar", content: []byte("rar")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40003,
		},
		{
			name:   "缺少水印",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "csv_tables_summary", name: "t.csv", content: []byte("table_name,row_count\npri_cust_contact_info,5\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40001,
		},
		{
			name:   "重复槽位",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
				{field: "csv_tables_summary", name: "t.csv", content: []byte("table_name,row_count\na,1\n")},
				{field: "csv_tables_summary", name: "t2.csv", content: []byte("table_name,row_count\na,1\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40001,
		},
		{
			name:   "报告扩展名非 PDF",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.dat", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
				{field: "csv_tables_summary", name: "t.csv", content: []byte("table_name,row_count\na,1\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40003,
		},
		{
			name:   "CSV 扩展名非 csv",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
				{field: "csv_tables_summary", name: "tables_summary.dat", content: []byte("table_name,row_count\na,1\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40003,
		},
		{
			name:   "水印扩展名非 txt",
			fields: map[string]string{"used_eval_mode": model.EvalModeOffline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.dat", content: []byte("wm-a\n")},
				{field: "csv_tables_summary", name: "t.csv", content: []byte("table_name,row_count\na,1\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40003,
		},
		{
			name:   "在线模式提交离线 CSV",
			fields: map[string]string{"used_eval_mode": model.EvalModeOnline, "ch_database": "di_lab", "ch_username": "default"},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
				{field: "csv_tables_summary", name: "t.csv", content: []byte("table_name,row_count\na,1\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40001,
		},
		{
			name:   "在线模式缺凭据",
			fields: map[string]string{"used_eval_mode": model.EvalModeOnline},
			files: []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
			},
			wantHTTP: http.StatusBadRequest, wantCode: 40001,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, resp := e.submitMultipart(t, submitPath, token, tc.fields, tc.files)
			if rec.Code != tc.wantHTTP || resp.Code != tc.wantCode {
				t.Fatalf("期望 %d/%d，得到 %d/%d（%s）", tc.wantHTTP, tc.wantCode, rec.Code, resp.Code, resp.Message)
			}
		})
	}

	// 上传失败时不得留下提交记录。
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("校验失败不应写入提交记录，实际 %d 条", count)
	}

	// 助教无权提交。
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	taToken := e.login(t, ta.StudentID, "TaPass123!")
	if rec, _ := e.submitMultipart(t, submitPath, taToken,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, offlineSubmissionFiles()); rec.Code != http.StatusForbidden {
		t.Fatalf("助教提交应 403，得到 %d", rec.Code)
	}
}

// TestSubmitRejectsOversizedReport 验证超过 50MB 的报告被拒绝为 413/41301。
func TestSubmitRejectsOversizedReport(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)

	oversized := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("A"), (50<<20)+1024)...)
	files := []submissionFile{
		{field: "report", name: "big.pdf", content: oversized},
		{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
	}
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, files)
	if rec.Code != http.StatusRequestEntityTooLarge || resp.Code != 41301 {
		t.Fatalf("超过 50MB 的报告应 413/41301，得到 %d/%d", rec.Code, resp.Code)
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("超限提交不应写入记录，实际 %d", count)
	}
}

// TestSubmitPureManualRejectsExtraFiles 验证纯人工实验只接受报告与源码。
func TestSubmitPureManualRejectsExtraFiles(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "纯人工", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 0, "manual_max_score": 100,
	})
	submitPath := fmt.Sprintf("/api/experiments/%d/submit", exp.ID)
	base := []submissionFile{
		{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
		{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
	}
	withCSV := append(append([]submissionFile{}, base...),
		submissionFile{field: "csv_tables_summary", name: "t.csv", content: []byte("a\n1\n")})
	if rec, resp := e.submitMultipart(t, submitPath, token, nil, withCSV); rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("纯人工提交携带 CSV 应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}
	withWatermark := append(append([]submissionFile{}, base...),
		submissionFile{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")})
	if rec, resp := e.submitMultipart(t, submitPath, token, nil, withWatermark); rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("纯人工提交携带水印应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("非法组合不应写入记录，实际 %d", count)
	}
}

// gatedReader 在首次读取时阻塞，用于在 multipart 上传过程中制造调组。
type gatedReader struct {
	body    *bytes.Reader
	blocked chan struct{}
	release chan struct{}
	once    *sync.Once
}

func (r *gatedReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		close(r.blocked)
		<-r.release
	})
	return r.body.Read(p)
}

// TestSubmitRejectsGroupChangeDuringUpload 复现「multipart 上传过程中被调组」：
// 目标小组在上传前固定，上传期间调组后请求必须被拒绝且两组都无提交、无残留文件。
func TestSubmitRejectsGroupChangeDuringUpload(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.WriteField("used_eval_mode", model.EvalModeOffline); err != nil {
		t.Fatal(err)
	}
	for _, f := range offlineSubmissionFiles() {
		part, err := writer.CreateFormFile(f.field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(f.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	reader := &gatedReader{
		body: bytes.NewReader(buf.Bytes()), blocked: make(chan struct{}),
		release: make(chan struct{}), once: &sync.Once{},
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), reader)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		e.router.ServeHTTP(rec, req)
		close(done)
	}()

	// 等待请求进入上传阶段（此时目标小组已固定），再把学生调到第二组。
	<-reader.blocked
	secondGroup := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{}}
	if err := e.db.Create(&secondGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", group.ID).
		Update("group_id", secondGroup.ID).Error; err != nil {
		t.Fatal(err)
	}
	close(reader.release)
	<-done

	resp := parseResp(t, rec)
	if rec.Code != http.StatusConflict || resp.Code != 40903 {
		t.Fatalf("上传期间调组应 409/40903，得到 %d/%d（%s）", rec.Code, resp.Code, resp.Message)
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("调组后不得产生提交记录，实际 %d 条", count)
	}
	tmpEntries, err := os.ReadDir(filepath.Join(e.store.Root(), ".tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("失败提交不得残留临时文件，实际 %d 个", len(tmpEntries))
	}
	// 原小组不得被锁定。
	var original model.LabGroup
	if err := e.db.First(&original, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if original.Locked {
		t.Fatal("失败提交不得锁定原小组")
	}
}

func TestSubmitArchivedExperimentReturns404(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).Update("archived", true).Error; err != nil {
		t.Fatal(err)
	}
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, offlineSubmissionFiles())
	if rec.Code != http.StatusNotFound || resp.Code != 40401 {
		t.Fatalf("归档实验提交应 404/40401，得到 %d/%d", rec.Code, resp.Code)
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("归档实验不应写入提交记录，实际 %d 条", count)
	}
}

func TestSubmitRejectsDuplicateReportPart(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	files := append(offlineSubmissionFiles(),
		submissionFile{field: "report", name: "again.pdf", content: []byte("%PDF-1.4" + "\nsecond")})
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, files)
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("重复报告 part 应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}
	if !strings.Contains(resp.Message, "重复") {
		t.Fatalf("应提示重复上传，实际 %q", resp.Message)
	}
}

func TestSubmitAfterDeadlineReturns40303(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Update("deadline", "2020-01-01T00:00:00Z").Error; err != nil {
		t.Fatal(err)
	}
	rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, offlineSubmissionFiles())
	if rec.Code != http.StatusForbidden || resp.Code != 40303 {
		t.Fatalf("超期提交应 403/40303，得到 %d/%d", rec.Code, resp.Code)
	}
}

// storedCHAuth 是测试侧独立声明的凭据持久化格式，用于校验实际写入的 JSON 字段。
type storedCHAuth struct {
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// decryptCHAuth 解密提交中保存的 ClickHouse 凭据，用于回归断言。
func (e *testEnv) decryptCHAuth(t *testing.T, submissionID int64) storedCHAuth {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, submissionID).Error; err != nil {
		t.Fatalf("读取提交记录失败: %v", err)
	}
	if sub.CHAuthParamsEnc == "" {
		t.Fatal("在线提交应保存加密凭据")
	}
	plain, err := e.cipher.Decrypt(sub.CHAuthParamsEnc)
	if err != nil {
		t.Fatalf("解密凭据失败: %v", err)
	}
	var credential storedCHAuth
	if err := json.Unmarshal([]byte(plain), &credential); err != nil {
		t.Fatalf("解析凭据失败: %v", err)
	}
	return credential
}

// TestSubmitPreservesClickHousePassword 验证 multipart 提交后密码按原始值加密保存，
// 数据库名与用户名仍按既有规则裁剪空白。
func TestSubmitPreservesClickHousePassword(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	mockPort := mockClickHouse(t, []string{"pri_cust_contact_info"}, "23.8.1.1")
	seedStaticClickHouseEnv(t, e, group.ID, mockPort)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)

	cases := []struct {
		name         string
		database     string
		username     string
		password     string
		wantDatabase string
		wantUsername string
	}{
		{"普通密码", "di_lab", "reader", "Passw0rd!", "di_lab", "reader"},
		{"首尾半角空格", "di_lab", "reader", "  Passw0rd!  ", "di_lab", "reader"},
		{"首尾全角空格", "di_lab", "reader", "\u3000Passw0rd!\u3000", "di_lab", "reader"},
		{"空密码", "di_lab", "reader", "", "di_lab", "reader"},
		{"库名与用户名的首尾空白被裁剪", "  di_lab  ", "  reader  ", "Passw0rd!", "di_lab", "reader"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := []submissionFile{
				{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nbody")},
				{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4}},
				{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
			}
			rec, resp := e.submitMultipart(t, fmt.Sprintf("/api/experiments/%d/submit", exp.ID), token,
				map[string]string{
					"used_eval_mode": model.EvalModeOnline,
					"ch_database":    tc.database,
					"ch_username":    tc.username,
					"ch_password":    tc.password,
				}, files)
			if rec.Code != http.StatusCreated || resp.Code != 0 {
				t.Fatalf("在线提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
			}
			var created service.SubmissionDTO
			decodeData(t, resp, &created)

			credential := e.decryptCHAuth(t, created.ID)
			if credential.Database != tc.wantDatabase {
				t.Fatalf("数据库名规范化不正确: 期望 %q 实际 %q", tc.wantDatabase, credential.Database)
			}
			if credential.Username != tc.wantUsername {
				t.Fatalf("用户名规范化不正确: 期望 %q 实际 %q", tc.wantUsername, credential.Username)
			}
			if credential.Password != tc.password {
				t.Fatalf("密码原值未被保留（长度 期望 %d 实际 %d）", len(tc.password), len(credential.Password))
			}
			// 响应体不得包含凭据密文或明文密码。
			if strings.Contains(string(resp.Data), "ch_auth_params_enc") {
				t.Fatal("提交响应不得包含凭据密文字段")
			}
			if tc.password != "" && strings.Contains(string(resp.Data), tc.password) {
				t.Fatal("提交响应不得包含密码原文")
			}
		})
	}
}
