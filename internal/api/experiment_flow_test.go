package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/probe"
	"njudilab/internal/service"
)

func (e *testEnv) createExperiment(t *testing.T, token string, body map[string]any) service.ExperimentDetailDTO {
	t.Helper()
	rec, resp := e.do(t, http.MethodPost, "/api/admin/experiments", token, body)
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("创建实验失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var detail service.ExperimentDetailDTO
	decodeData(t, resp, &detail)
	return detail
}

func (e *testEnv) binaryRequest(t *testing.T, path, token string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func pdfContent(pad int) []byte {
	body := []byte("%PDF-1.4\n")
	return append(body, bytes.Repeat([]byte("A"), pad)...)
}

func TestExperimentCRUDAndArchiveVisibility(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	student := seedUser(t, e.db, "1001", "张三", model.RoleStudent, "StudentPass1!")
	seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	adminToken := e.login(t, "admin001", "AdminPass123!")
	studentToken := e.login(t, "1001", "StudentPass1!")
	taToken := e.login(t, "ta001", "TaPass123!")

	detail := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段二", "title": "数据集成作业三", "description": "desc",
		"markdown_content": "# 标题\n\n<script>alert(1)</script>",
		"eval_mode":        model.EvalModeBoth, "auto_max_score": 60, "manual_max_score": 40,
		"score_cap": 95.5, "deadline": "2026-06-01T23:59:59+08:00",
	})
	if detail.Deadline == nil || detail.ScoreCap == nil || *detail.ScoreCap != 95.5 {
		t.Fatalf("创建结果字段不正确: %+v", detail.ExperimentSummaryDTO)
	}
	if detail.SubmissionSpec != nil {
		t.Fatal("M1 的 submission_spec 应为 null")
	}

	pdfBytes := pdfContent(2991)
	zipBytes := []byte{'P', 'K', 3, 4, 1, 2, 3}
	rec, resp := e.upload(t, fmt.Sprintf("/api/admin/experiments/%d/pdf", detail.ID), adminToken,
		"doc.pdf", pdfBytes)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("上传 PDF 失败: %d/%d", rec.Code, resp.Code)
	}
	rec, resp = e.upload(t, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), adminToken,
		"作业三.zip", zipBytes)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("上传附件失败: %d/%d", rec.Code, resp.Code)
	}

	// 归档前学生可见。
	if rec, _ := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", detail.ID), studentToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("归档前学生应可读实验，得到 %d", rec.Code)
	}

	// 全量更新：显式 null 清除 deadline/score_cap，并归档。
	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/experiments/%d", detail.ID), adminToken, map[string]any{
		"category": "阶段二", "title": "数据集成作业三", "description": "desc2",
		"markdown_content": "updated", "eval_mode": model.EvalModeOnline,
		"auto_max_score": 50, "manual_max_score": 50,
		"score_cap": nil, "deadline": nil, "archived": true,
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("全量更新失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var updated service.ExperimentDetailDTO
	decodeData(t, resp, &updated)
	if updated.Deadline != nil || updated.ScoreCap != nil || !updated.Archived {
		t.Fatalf("显式 null/归档未生效: %+v", updated.ExperimentSummaryDTO)
	}

	// 归档实验对学生四条读路径均 404。
	paths := []string{
		"/api/experiments",
		fmt.Sprintf("/api/experiments/%d", detail.ID),
		fmt.Sprintf("/api/experiments/%d/pdf", detail.ID),
		fmt.Sprintf("/api/experiments/%d/attachment", detail.ID),
	}
	for _, path := range paths {
		rec, resp := e.do(t, http.MethodGet, path, studentToken, nil)
		if path == "/api/experiments" {
			if rec.Code != http.StatusOK || resp.Code != 0 {
				t.Fatalf("实验列表应 200，得到 %d/%d", rec.Code, resp.Code)
			}
			var items []service.ExperimentSummaryDTO
			decodeData(t, resp, &items)
			if len(items) != 0 {
				t.Fatalf("学生列表不应包含归档实验: %+v", items)
			}
			continue
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("归档实验 %s 应 404，得到 %d", path, rec.Code)
		}
	}
	// TA 可读归档实验。
	if rec, _ := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", detail.ID), taToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("TA 应可读归档实验，得到 %d", rec.Code)
	}
	// TA/ADMIN 带 include_archived 的列表可见。
	rec, resp = e.do(t, http.MethodGet, "/api/experiments?include_archived=true", taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("TA 列表请求失败: %d", rec.Code)
	}
	var staffList []service.ExperimentSummaryDTO
	decodeData(t, resp, &staffList)
	if len(staffList) != 1 || !staffList[0].Archived {
		t.Fatalf("staff 列表应包含归档实验: %+v", staffList)
	}

	// 归档后 TA 仍可读取 PDF 与附件（历史批阅依赖二进制文件）。
	for _, tc := range []struct {
		path string
		want []byte
	}{
		{fmt.Sprintf("/api/experiments/%d/pdf", detail.ID), pdfBytes},
		{fmt.Sprintf("/api/experiments/%d/attachment", detail.ID), zipBytes},
	} {
		got := e.binaryRequest(t, tc.path, taToken, nil)
		if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), tc.want) {
			t.Fatalf("TA 读取归档实验文件失败 %s: %d", tc.path, got.Code)
		}
	}

	// 解除归档后学生重新可见。
	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/experiments/%d", detail.ID), adminToken, map[string]any{
		"category": "阶段二", "title": "数据集成作业三", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 60, "manual_max_score": 40, "archived": false,
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("解除归档失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", detail.ID), studentToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("解除归档后学生应可读，得到 %d", rec.Code)
	}

	// 删除实验后记录与文件目录均被清理。
	rec, resp = e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/experiments/%d", detail.ID), adminToken, nil)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("删除实验失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", detail.ID), adminToken, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("删除后应 404，得到 %d", rec.Code)
	}
	expDir := filepath.Join(e.store.Root(), "experiments", fmt.Sprint(detail.ID))
	if _, err := os.Stat(expDir); !os.IsNotExist(err) {
		t.Fatalf("删除实验后文件目录应被清理，stat err=%v", err)
	}
	_ = student
}

func TestUploadValidationRangeAndReplace(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	seedUser(t, e.db, "1001", "张三", model.RoleStudent, "StudentPass1!")
	adminToken := e.login(t, "admin001", "AdminPass123!")
	studentToken := e.login(t, "1001", "StudentPass1!")

	detail := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段二", "title": "上传测试", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 60, "manual_max_score": 40,
	})
	pdfURL := fmt.Sprintf("/api/admin/experiments/%d/pdf", detail.ID)

	rec, resp := e.upload(t, pdfURL, adminToken, "fake.pdf", []byte("not a pdf at all"))
	if rec.Code != http.StatusBadRequest || resp.Code != 40003 {
		t.Fatalf("伪造 PDF 魔数应 400/40003，得到 %d/%d", rec.Code, resp.Code)
	}

	content := pdfContent(2991) // 共 3000 字节
	rec, resp = e.upload(t, pdfURL, adminToken, "doc.pdf", content)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("合法 PDF 上传失败: %d/%d", rec.Code, resp.Code)
	}
	var first model.Experiment
	if err := e.db.First(&first, detail.ID).Error; err != nil {
		t.Fatal(err)
	}
	if first.PDFPath == "" || first.PDFFilename != "doc.pdf" {
		t.Fatalf("PDF 元数据不正确: %+v", first)
	}

	// 无令牌不可读。
	if rec := e.binaryRequest(t, fmt.Sprintf("/api/experiments/%d/pdf", detail.ID), "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无令牌 PDF 应 401，得到 %d", rec.Code)
	}

	// Range 分段请求。
	readURL := fmt.Sprintf("/api/experiments/%d/pdf", detail.ID)
	rec = e.binaryRequest(t, readURL, studentToken, map[string]string{"Range": "bytes=0-1023"})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range 请求应 206，得到 %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 0-1023/3000" {
		t.Fatalf("Content-Range 不正确: %q", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), content[:1024]) {
		t.Fatal("206 返回的分段字节内容不一致")
	}
	full := e.binaryRequest(t, readURL, studentToken, nil)
	if full.Code != http.StatusOK || !bytes.Equal(full.Body.Bytes(), content) {
		t.Fatalf("完整读取失败: %d len=%d", full.Code, full.Body.Len())
	}
	if ct := full.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("Content-Type 应为 application/pdf，得到 %q", ct)
	}

	// 重复上传相同内容：路径不变、文件仍可读，仅更新展示名。
	rec, resp = e.upload(t, pdfURL, adminToken, "renamed.pdf", content)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("重复上传失败: %d/%d", rec.Code, resp.Code)
	}
	var second model.Experiment
	if err := e.db.First(&second, detail.ID).Error; err != nil {
		t.Fatal(err)
	}
	if second.PDFPath != first.PDFPath {
		t.Fatalf("相同内容应复用同一存储路径: %q -> %q", first.PDFPath, second.PDFPath)
	}
	if second.PDFFilename != "renamed.pdf" {
		t.Fatalf("展示文件名应更新，得到 %q", second.PDFFilename)
	}
	if rec := e.binaryRequest(t, readURL, studentToken, nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
		t.Fatal("重复上传后原文件应仍完整可读")
	}

	// 超过上限（测试环境 PDF 上限 1MB）。
	oversize := pdfContent(1 << 20)
	rec, resp = e.upload(t, pdfURL, adminToken, "big.pdf", oversize)
	if rec.Code != http.StatusRequestEntityTooLarge || resp.Code != 41301 {
		t.Fatalf("超限 PDF 应 413/41301，得到 %d/%d", rec.Code, resp.Code)
	}

	// 附件扩展名白名单。
	rec, resp = e.upload(t, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), adminToken,
		"note.txt", []byte("hello"))
	if rec.Code != http.StatusBadRequest || resp.Code != 40003 {
		t.Fatalf("非法附件扩展名应 400/40003，得到 %d/%d", rec.Code, resp.Code)
	}

	zipBody := []byte{'P', 'K', 3, 4, 9, 8, 7, 6}
	rec, resp = e.upload(t, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), adminToken,
		"作业三.zip", zipBody)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("ZIP 附件上传失败: %d/%d", rec.Code, resp.Code)
	}
	attach := e.binaryRequest(t, fmt.Sprintf("/api/experiments/%d/attachment", detail.ID), studentToken, nil)
	if attach.Code != http.StatusOK || !bytes.Equal(attach.Body.Bytes(), zipBody) {
		t.Fatalf("附件下载内容不一致: %d", attach.Code)
	}
	disposition := attach.Header().Get("Content-Disposition")
	if want := "%E4%BD%9C%E4%B8%9A%E4%B8%89.zip"; !bytes.Contains([]byte(disposition), []byte(want)) {
		t.Fatalf("Content-Disposition 未携带中文文件名: %q", disposition)
	}
	sum := sha256.Sum256(zipBody)
	sum2 := sha256.Sum256(attach.Body.Bytes())
	if sum != sum2 {
		t.Fatal("附件 SHA-256 不一致")
	}

	// 超过 MaxBytesReader 上限（max+4MiB）的请求同样返回 413。
	huge := pdfContent(1<<20 + 4<<20 + 10)
	rec, resp = e.upload(t, pdfURL, adminToken, "huge.pdf", huge)
	if rec.Code != http.StatusRequestEntityTooLarge || resp.Code != 41301 {
		t.Fatalf("超大请求应 413/41301，得到 %d/%d", rec.Code, resp.Code)
	}

	// Range 越界返回 416。
	if rec := e.binaryRequest(t, readURL, studentToken, map[string]string{"Range": "bytes=999999-"}); rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应 416，得到 %d", rec.Code)
	}

	// tar.gz 魔数（0x1f 0x8b）。
	gzBody := []byte{0x1f, 0x8b, 8, 0, 1, 2, 3}
	rec, resp = e.upload(t, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), adminToken,
		"pkg.tar.gz", gzBody)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("tar.gz 附件上传失败: %d/%d", rec.Code, resp.Code)
	}

	// 非管理员删除 PDF/附件返回 403。
	if rec, _ := e.do(t, http.MethodDelete, pdfURL, studentToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("学生删除 PDF 应 403，得到 %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), studentToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("学生删除附件应 403，得到 %d", rec.Code)
	}

	// 管理员移除 PDF 与附件后，详情标记置 false 且下载返回 404。
	if rec, resp := e.do(t, http.MethodDelete, pdfURL, adminToken, nil); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("删除 PDF 失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, resp := e.do(t, http.MethodDelete, fmt.Sprintf("/api/admin/experiments/%d/attachment", detail.ID), adminToken, nil); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("删除附件失败: %d/%d", rec.Code, resp.Code)
	}
	var cleared service.ExperimentDetailDTO
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", detail.ID), adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取实验详情失败: %d", rec.Code)
	}
	decodeData(t, resp, &cleared)
	if cleared.HasPDF || cleared.PDFFilename != "" || cleared.HasAttachment || cleared.AttachmentFilename != "" {
		t.Fatalf("删除后文件元数据应清空: %+v", cleared)
	}
	if rec := e.binaryRequest(t, readURL, studentToken, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("删除后读 PDF 应 404，得到 %d", rec.Code)
	}
	if rec := e.binaryRequest(t, fmt.Sprintf("/api/experiments/%d/attachment", detail.ID), studentToken, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("删除后读附件应 404，得到 %d", rec.Code)
	}
}

func TestDataSourceStatusIncludesKafkaGroup(t *testing.T) {
	e := newTestEnv(t)
	users := seedStudents(t, e.db, 2)
	group, err := e.groupSvc.AdminCreateGroup(context.Background(), "状态组", []int64{users[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	token := e.login(t, users[0].StudentID, "StudentPass1!")
	rec, resp := e.do(t, http.MethodGet, "/api/datasource/status", token, nil)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("数据源状态失败: %d/%d", rec.Code, resp.Code)
	}
	var status struct {
		Hive         probe.Item `json:"hive"`
		Kafka        probe.Item `json:"kafka"`
		GroupNo      *int       `json:"group_no"`
		KafkaGroupID *string    `json:"kafka_group_id"`
	}
	decodeData(t, resp, &status)
	if status.Hive.Name != "hive" || status.Kafka.Name != "kafka" {
		t.Fatalf("数据源项不正确: %+v", status)
	}
	if status.GroupNo == nil || *status.GroupNo != group.GroupNo {
		t.Fatalf("group_no 不正确: %+v", status.GroupNo)
	}
	if status.KafkaGroupID == nil || *status.KafkaGroupID != "group_student_01" {
		t.Fatalf("kafka_group_id 不正确: %+v", status.KafkaGroupID)
	}

	// 未分组学生返回 null。
	otherToken := e.login(t, users[1].StudentID, "StudentPass1!")
	rec, resp = e.do(t, http.MethodGet, "/api/datasource/status", otherToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("未分组状态请求失败: %d", rec.Code)
	}
	var other struct {
		GroupNo      *int    `json:"group_no"`
		KafkaGroupID *string `json:"kafka_group_id"`
	}
	decodeData(t, resp, &other)
	if other.GroupNo != nil || other.KafkaGroupID != nil {
		t.Fatalf("未分组学生应返回 null: %+v", other)
	}
}

func TestExperimentsRBAC(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	seedUser(t, e.db, "1001", "张三", model.RoleStudent, "StudentPass1!")
	taToken := e.login(t, "ta001", "TaPass123!")
	studentToken := e.login(t, "1001", "StudentPass1!")

	if rec, _ := e.do(t, http.MethodPost, "/api/admin/experiments", taToken, map[string]any{}); rec.Code != http.StatusForbidden {
		t.Fatalf("TA 创建实验应 403，得到 %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodPost, "/api/admin/experiments", studentToken, map[string]any{}); rec.Code != http.StatusForbidden {
		t.Fatalf("学生创建实验应 403，得到 %d", rec.Code)
	}
}

func TestPerfNFR01(t *testing.T) {
	if os.Getenv("RUN_PERF") != "1" {
		t.Skip("设置 RUN_PERF=1 运行 60s NFR-01 压测")
	}
	e := newTestEnv(t)
	ctx := context.Background()
	seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")

	hash, err := auth.HashPassword("StudentPass1!")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	users := make([]model.User, 0, 150)
	for i := range 150 {
		users = append(users, model.User{
			StudentID: fmt.Sprintf("p%03d", i+1), RealName: fmt.Sprintf("压测学生%d", i+1),
			Username: fmt.Sprintf("p%03d", i+1), PasswordHash: &hash,
			AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
			CreatedAt: now, UpdatedAt: now,
		})
	}
	if err := e.db.CreateInBatches(&users, 50).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i += 3 {
		if _, err := e.groupSvc.AdminCreateGroup(ctx, fmt.Sprintf("压测组%d", i/3+1),
			[]int64{users[i].ID, users[i+1].ID, users[i+2].ID}); err != nil {
			t.Fatal(err)
		}
	}
	experiments := make([]model.Experiment, 0, 5)
	for i := range 5 {
		experiments = append(experiments, model.Experiment{
			Category: "压测", Title: fmt.Sprintf("实验%d", i+1), EvalMode: model.EvalModeBoth,
			AutoMaxScore: 60, ManualMaxScore: 40, CreatedAt: now, UpdatedAt: now,
		})
	}
	if err := e.db.Create(&experiments).Error; err != nil {
		t.Fatal(err)
	}
	tokens := make([]string, 0, 150)
	for i := range users {
		token, _, err := e.tokens.Sign(&users[i])
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}

	paths := []string{"/api/experiments", "/api/groups", "/api/datasource/status"}
	var mu sync.Mutex
	var latencies []time.Duration
	errCount := 0
	deadline := time.Now().Add(60 * time.Second)
	var wg sync.WaitGroup
	for w := range 30 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			local := make([]time.Duration, 0, 2048)
			localErrs := 0
			for i := 0; time.Now().Before(deadline); i++ {
				path := paths[(worker+i)%len(paths)]
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer "+tokens[(worker+i)%len(tokens)])
				rec := httptest.NewRecorder()
				start := time.Now()
				e.router.ServeHTTP(rec, req)
				local = append(local, time.Since(start))
				if rec.Code != http.StatusOK {
					localErrs++
				}
			}
			mu.Lock()
			latencies = append(latencies, local...)
			errCount += localErrs
			mu.Unlock()
		}(w)
	}
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p95 := latencies[int(float64(len(latencies))*0.95)-1]
	t.Logf("NFR-01: 请求数=%d 错误数=%d P95=%s", len(latencies), errCount, p95)
	if errCount != 0 {
		t.Fatalf("压测错误率应 0%%，实际 %d/%d", errCount, len(latencies))
	}
	if p95 > 500*time.Millisecond {
		t.Fatalf("P95 应 ≤ 500ms，实际 %s", p95)
	}
}
