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

// orderedField 是保持顺序的 multipart 文本字段（用于验证重复字段）。
type orderedField struct {
	field string
	value string
}

// submitMultipartOrdered 按给定顺序写入 multipart 字段，支持重复字段名。
func (e *testEnv) submitMultipartOrdered(t *testing.T, path, token string, fields []orderedField,
	files []submissionFile) (*httptest.ResponseRecorder, apiResp) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := writer.WriteField(f.field, f.value); err != nil {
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

// TestSubmitIncrementalBaseParsingAndCloneDownload 覆盖 base_submission_id 解析与重复/空值拦截、
// 增量提交克隆离线文件与 tar.gz 源码下载、以及新 DTO 字段的向后兼容默认值。
func TestSubmitIncrementalBaseParsingAndCloneDownload(t *testing.T) {
	e := newTestEnv(t)
	token, _ := seedStudentGroup(t, e, 1)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submitPath := fmt.Sprintf("/api/experiments/%d/submit", exp.ID)

	// 全量离线提交：验证新增字段默认值兼容既有客户端。
	files := offlineSubmissionFiles()
	for i := range files {
		if files[i].field == "code" {
			files[i].name = "源码.tar.gz"
			files[i].content = []byte{0x1f, 0x8b, 0x08, 0x00, 't', 'a', 'r', '-', 'g', 'z'}
		}
	}
	rec, resp := e.submitMultipart(t, submitPath, token,
		map[string]string{"used_eval_mode": model.EvalModeOffline}, files)
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("基准离线提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var base service.SubmissionDTO
	decodeData(t, resp, &base)
	if base.BaseSubmissionID != nil || base.ScoreInheritedFromID != nil || base.HasCHAuth ||
		base.ChangedFields == nil || len(base.ChangedFields) != 0 {
		t.Fatalf("全量提交新增字段默认值不正确: %+v", base)
	}
	if strings.Contains(string(resp.Data), `"changed_fields":null`) ||
		!strings.Contains(string(resp.Data), `"changed_fields":[]`) {
		t.Fatalf("changed_fields 必须序列化为空数组: %s", string(resp.Data))
	}

	// 非法/空/重复 base_submission_id 一律 40001。
	badCases := []struct {
		name   string
		fields []orderedField
		want   string
	}{
		{"空串", []orderedField{{"used_eval_mode", model.EvalModeOffline}, {"base_submission_id", ""}}, "正整数"},
		{"非数字", []orderedField{{"used_eval_mode", model.EvalModeOffline}, {"base_submission_id", "abc"}}, "正整数"},
		{"零", []orderedField{{"used_eval_mode", model.EvalModeOffline}, {"base_submission_id", "0"}}, "正整数"},
		{"负数", []orderedField{{"used_eval_mode", model.EvalModeOffline}, {"base_submission_id", "-3"}}, "正整数"},
		{"重复", []orderedField{
			{"used_eval_mode", model.EvalModeOffline},
			{"base_submission_id", fmt.Sprintf("%d", base.ID)},
			{"base_submission_id", fmt.Sprintf("%d", base.ID)},
		}, "重复"},
	}
	for _, tc := range badCases {
		t.Run("拦截-"+tc.name, func(t *testing.T) {
			rec, resp := e.submitMultipartOrdered(t, submitPath, token, tc.fields, nil)
			if rec.Code != http.StatusBadRequest || resp.Code != 40001 ||
				!strings.Contains(resp.Message, tc.want) {
				t.Fatalf("期望 400/40001 含 %q，得到 %d/%d %q", tc.want, rec.Code, resp.Code, resp.Message)
			}
		})
	}

	// 合法增量：仅替换报告，省略 used_eval_mode 时沿用基准离线模式。
	incFiles := []submissionFile{
		{field: "report", name: "新报告.pdf", content: []byte("%PDF-1.5\nincremental report")},
	}
	rec, resp = e.submitMultipart(t, submitPath, token,
		map[string]string{"base_submission_id": fmt.Sprintf("%d", base.ID)}, incFiles)
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("增量提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var created service.SubmissionDTO
	decodeData(t, resp, &created)
	if created.BaseSubmissionID == nil || *created.BaseSubmissionID != base.ID {
		t.Fatalf("base_submission_id 不正确: %+v", created)
	}
	if len(created.ChangedFields) != 1 || created.ChangedFields[0] != "report" {
		t.Fatalf("changed_fields 不正确: %v", created.ChangedFields)
	}
	if created.UsedEvalMode != model.EvalModeOffline || created.TestStatus != model.TestStatusNotTested ||
		created.ScoreInheritedFromID != nil || created.CodeFilename != "源码.tar.gz" ||
		!created.HasWatermark || len(created.OfflineFiles) != 1 {
		t.Fatalf("增量提交沿用字段不正确: %+v", created)
	}
	raw := string(resp.Data)
	for _, leaked := range []string{"ch_auth_params_enc", `"ch_auth":`, "secret"} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("提交响应不应包含凭据信息 %q: %s", leaked, raw)
		}
	}
	if !strings.Contains(raw, `"has_ch_auth":false`) {
		t.Fatalf("响应应包含 has_ch_auth 布尔字段: %s", raw)
	}

	// 克隆的 tar.gz 源码可下载且保留原文件名；新报告内容为新上传内容。
	codeRec := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/code", created.ID), token, nil)
	if codeRec.Code != http.StatusOK || !bytes.Equal(codeRec.Body.Bytes(), files[1].content) {
		t.Fatalf("克隆 tar.gz 源码应可下载且内容一致: %d", codeRec.Code)
	}
	cd := codeRec.Header().Get("Content-Disposition")
	if !strings.Contains(cd, ".tar.gz") || !strings.Contains(cd, "%E6%BA%90%E7%A0%81") {
		t.Fatalf("下载响应应保留原 tar.gz 文件名: %q", cd)
	}
	reportRec := e.binaryRequest(t, fmt.Sprintf("/api/submissions/%d/report", created.ID), token, nil)
	if reportRec.Code != http.StatusOK || reportRec.Body.String() != "%PDF-1.5\nincremental report" {
		t.Fatalf("增量报告下载内容不正确: %d %q", reportRec.Code, reportRec.Body.String())
	}

	// 未替换任何材料的空更新返回 40001。
	rec, resp = e.submitMultipart(t, submitPath, token,
		map[string]string{"base_submission_id": fmt.Sprintf("%d", base.ID)}, nil)
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 ||
		!strings.Contains(resp.Message, "未修改任何材料") {
		t.Fatalf("空更新应返回 400/40001，得到 %d/%d %q", rec.Code, resp.Code, resp.Message)
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("应仅有基准与成功增量两条提交，实际 %d", count)
	}
}

// TestIncrementalHTTPOnlineCredentialsAndLeak 在 HTTP 层验证 CHAuthProvided 语义、
// 复用/替换凭据与切换离线清空，并检查提交响应/历史/评测明细/批阅进度均不泄露凭据。
func TestIncrementalHTTPOnlineCredentialsAndLeak(t *testing.T) {
	e := newTestEnv(t)
	token, group := seedStudentGroup(t, e, 1)
	seedStaticClickHouseEnv(t, e, group.ID, 28123)
	adminToken := e.login(t, seedAdminUser(t, e), "adminpass")
	exp := e.seedBoundExperiment(t, adminToken, model.EvalModeBoth, 30)
	submitPath := fmt.Sprintf("/api/experiments/%d/submit", exp.ID)
	onlineFiles := []submissionFile{
		{field: "report", name: "报告.pdf", content: []byte("%PDF-1.4\nonline report")},
		{field: "code", name: "code.zip", content: []byte{'P', 'K', 3, 4, 9, 9}},
		{field: "watermark", name: "wm.txt", content: []byte("wm-a\n")},
	}

	rec, resp := e.submitMultipart(t, submitPath, token, map[string]string{
		"used_eval_mode": model.EvalModeOnline,
		"ch_database":    "  di_lab  ",
		"ch_username":    "  reader  ",
		"ch_password":    "  Pass w0rd  ",
	}, onlineFiles)
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("在线基准提交失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var base service.SubmissionDTO
	decodeData(t, resp, &base)
	if !base.HasCHAuth {
		t.Fatal("在线基准应标记 has_ch_auth=true")
	}
	if strings.Contains(string(resp.Data), "ch_auth_params_enc") ||
		strings.Contains(string(resp.Data), "Pass w0rd") ||
		strings.Contains(string(resp.Data), "di_lab") ||
		strings.Contains(string(resp.Data), "reader") {
		t.Fatalf("在线提交响应泄露凭据信息: %s", string(resp.Data))
	}
	baseCred := e.decryptCHAuth(t, base.ID)
	if baseCred.Database != "di_lab" || baseCred.Username != "reader" || baseCred.Password != "  Pass w0rd  " {
		t.Fatalf("基准凭据规范化/原值保存不正确: %+v", baseCred)
	}
	var baseRow model.Submission
	if err := e.db.First(&baseRow, base.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 增量在线提交不传 ch_*：复用基准密文且 ch_auth 不计入 changed_fields。
	rec, resp = e.submitMultipart(t, submitPath, token, map[string]string{
		"base_submission_id": fmt.Sprintf("%d", base.ID),
		"used_eval_mode":     model.EvalModeOnline,
	}, []submissionFile{{field: "report", name: "v2.pdf", content: []byte("%PDF-1.5\nv2")}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("在线增量复用凭据失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var reused service.SubmissionDTO
	decodeData(t, resp, &reused)
	if len(reused.ChangedFields) != 1 || reused.ChangedFields[0] != "report" || !reused.HasCHAuth {
		t.Fatalf("复用凭据 changed_fields/has_ch_auth 不正确: %+v", reused)
	}
	var reusedRow model.Submission
	if err := e.db.First(&reusedRow, reused.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reusedRow.CHAuthParamsEnc != baseRow.CHAuthParamsEnc {
		t.Fatal("未传 ch_* 应原样复用基准 ClickHouse 凭据密文")
	}

	// 显式传空凭据字段：CHAuthProvided 置真，必须 40001 且不得误判为复用。
	beforeCount := int64(2)
	emptyCases := []map[string]string{
		{"base_submission_id": fmt.Sprintf("%d", base.ID), "used_eval_mode": model.EvalModeOnline, "ch_password": ""},
		{"base_submission_id": fmt.Sprintf("%d", base.ID), "used_eval_mode": model.EvalModeOnline,
			"ch_database": "", "ch_username": "reader", "ch_password": "x"},
		{"base_submission_id": fmt.Sprintf("%d", base.ID), "used_eval_mode": model.EvalModeOnline,
			"ch_database": "di_lab", "ch_username": "", "ch_password": "x"},
	}
	for i, fields := range emptyCases {
		rec, resp := e.submitMultipart(t, submitPath, token, fields,
			[]submissionFile{{field: "report", name: "empty.pdf", content: []byte("%PDF-1.5\nempty")}})
		if rec.Code != http.StatusBadRequest || resp.Code != 40001 ||
			!strings.Contains(resp.Message, "数据库名与用户名") {
			t.Fatalf("空凭据场景 %d 应返回 400/40001，得到 %d/%d %q", i, rec.Code, resp.Code, resp.Message)
		}
	}
	var count int64
	if err := e.db.Model(&model.Submission{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != beforeCount {
		t.Fatalf("空凭据失败不得新增提交，期望 %d 实际 %d", beforeCount, count)
	}

	// 合法 db/user + 空密码允许替换并按空密码保存。
	rec, resp = e.submitMultipart(t, submitPath, token, map[string]string{
		"base_submission_id": fmt.Sprintf("%d", base.ID),
		"used_eval_mode":     model.EvalModeOnline,
		"ch_database":        "di_lab",
		"ch_username":        "reader",
		"ch_password":        "",
	}, []submissionFile{{field: "report", name: "empty-pass.pdf", content: []byte("%PDF-1.5\nempty-pass")}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("合法 db/user + 空密码应允许提交: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var emptyPassDTO service.SubmissionDTO
	decodeData(t, resp, &emptyPassDTO)
	if len(emptyPassDTO.ChangedFields) != 2 || emptyPassDTO.ChangedFields[0] != "report" ||
		emptyPassDTO.ChangedFields[1] != "ch_auth" {
		t.Fatalf("替换凭据 changed_fields 不正确: %v", emptyPassDTO.ChangedFields)
	}
	if cred := e.decryptCHAuth(t, emptyPassDTO.ID); cred.Password != "" {
		t.Fatalf("空密码应按空字符串保存，实际 %q", cred.Password)
	}

	// 带前后空格的密码原值保存。
	rec, resp = e.submitMultipart(t, submitPath, token, map[string]string{
		"base_submission_id": fmt.Sprintf("%d", base.ID),
		"used_eval_mode":     model.EvalModeOnline,
		"ch_database":        "di_lab",
		"ch_username":        "reader",
		"ch_password":        "  Spaced Pass  ",
	}, []submissionFile{{field: "report", name: "space.pdf", content: []byte("%PDF-1.5\nspace")}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("带空格密码应允许提交: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var spaceDTO service.SubmissionDTO
	decodeData(t, resp, &spaceDTO)
	if cred := e.decryptCHAuth(t, spaceDTO.ID); cred.Password != "  Spaced Pass  " {
		t.Fatalf("密码前后空格必须保留: %q", cred.Password)
	}
	if strings.Contains(string(resp.Data), "Spaced Pass") {
		t.Fatal("提交响应不得包含密码原文")
	}

	// 切换到 OFFLINE：不保留旧凭据。
	rec, resp = e.submitMultipart(t, submitPath, token, map[string]string{
		"base_submission_id": fmt.Sprintf("%d", base.ID),
		"used_eval_mode":     model.EvalModeOffline,
	}, []submissionFile{{
		field: "csv_tables_summary", name: "tables_summary.csv",
		content: []byte("table_name,row_count\npri_cust_contact_info,5\n"),
	}})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("在线增量切换离线失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var offlineDTO service.SubmissionDTO
	decodeData(t, resp, &offlineDTO)
	if offlineDTO.UsedEvalMode != model.EvalModeOffline || offlineDTO.HasCHAuth {
		t.Fatalf("切换离线后不应保留凭据: %+v", offlineDTO)
	}
	var offlineRow model.Submission
	if err := e.db.First(&offlineRow, offlineDTO.ID).Error; err != nil {
		t.Fatal(err)
	}
	if offlineRow.CHAuthParamsEnc != "" {
		t.Fatalf("切换离线后凭据密文应为空，实际 %q", offlineRow.CHAuthParamsEnc)
	}
	if len(offlineRow.OfflineFiles) != 1 || offlineRow.OfflineFiles["tables_summary"].Path == "" {
		t.Fatalf("切换离线应保存新上传 CSV: %+v", offlineRow.OfflineFiles)
	}

	// 不泄漏检查：提交历史、评测明细、批阅进度均不含凭据密文/明文。
	for _, endpoint := range []struct {
		name         string
		path         string
		token        string
		expectCHAuth bool
	}{
		{"提交历史", fmt.Sprintf("/api/submissions/group?experiment_id=%d", exp.ID), token, true},
		{"评测明细", fmt.Sprintf("/api/judge/result/%d", base.ID), token, false},
		{"批阅进度", fmt.Sprintf("/api/admin/experiments/%d/submissions", exp.ID), adminToken, true},
	} {
		rec, resp := e.do(t, http.MethodGet, endpoint.path, endpoint.token, nil)
		if rec.Code != http.StatusOK || resp.Code != 0 {
			t.Fatalf("%s 读取失败: %d/%d %s", endpoint.name, rec.Code, resp.Code, resp.Message)
		}
		raw := string(resp.Data)
		for _, leaked := range []string{"ch_auth_params_enc", "Pass w0rd", "di_lab", "reader", baseRow.CHAuthParamsEnc} {
			if strings.Contains(raw, leaked) {
				t.Fatalf("%s 泄露凭据信息 %q: %s", endpoint.name, leaked, raw)
			}
		}
		if endpoint.expectCHAuth && !strings.Contains(raw, `"has_ch_auth":true`) {
			t.Fatalf("%s 应包含 has_ch_auth 布尔字段: %s", endpoint.name, raw)
		}
		if !strings.Contains(raw, `"score_inherited_from_id"`) {
			t.Fatalf("%s 应包含 score_inherited_from_id 字段: %s", endpoint.name, raw)
		}
	}
}
