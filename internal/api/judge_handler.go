package api

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// JudgeHandler 暴露 ClickHouse 预检、双模提交、提交历史与受控下载接口。
type JudgeHandler struct {
	svc   *service.JudgeService
	subs  *service.SubmissionService
	store *filestore.Store
}

func (h *JudgeHandler) pingClickHouse(c *gin.Context) {
	user := middleware.CurrentUser(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var in service.PingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	result, err := h.svc.PingClickHouse(c.Request.Context(), user.ID, in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// submit 接收双模提交：逐文件流式落盘后交给服务层做事务写入。
func (h *JudgeHandler) submit(c *gin.Context) {
	user := middleware.CurrentUser(c)
	experimentID, ok := parseExperimentID(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.MaxSubmissionBodyBytes)
	// 上传前固定目标小组：上传期间被调组或退组时事务内会拒绝，绝不改投新组。
	groupID, err := h.subs.SubmissionGroup(c.Request.Context(), user.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	// 上传前只做可见性检查（不加载完整规则），详细校验在服务层完成。
	if err := h.subs.SubmissionAccess(c.Request.Context(), experimentID); err != nil {
		response.Fail(c, err)
		return
	}
	reader, err := c.Request.MultipartReader()
	if err != nil {
		response.Fail(c, response.BadRequest("请求必须是 multipart/form-data"))
		return
	}
	up := &service.SubmissionUpload{
		OfflineCSV:     make(map[string]*filestore.Saved),
		OfflineCSVName: make(map[string]string),
	}
	offlineTotal := int64(0)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			up.CleanupTemps(h.store)
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				response.Fail(c, response.New(response.CodeFileTooLarge,
					http.StatusRequestEntityTooLarge, "上传内容超过 210MB 上限"))
				return
			}
			response.Fail(c, response.BadRequest("解析上传内容失败"))
			return
		}
		if err := h.consumeSubmissionPart(part, up, &offlineTotal); err != nil {
			up.CleanupTemps(h.store)
			response.Fail(c, err)
			return
		}
	}
	dto, err := h.subs.Submit(c.Request.Context(), user.ID, experimentID, groupID, up)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, dto)
}

// consumeSubmissionPart 处理单个 multipart part（字段或文件）。
func (h *JudgeHandler) consumeSubmissionPart(part *multipart.Part, up *service.SubmissionUpload, offlineTotal *int64) error {
	field := part.FormName()
	switch field {
	case "used_eval_mode":
		value, err := readPartText(part, 16)
		if err != nil {
			return err
		}
		up.UsedEvalMode = strings.TrimSpace(value)
	case "base_submission_id":
		if up.BaseSubmissionID != nil {
			return response.BadRequest("base_submission_id 重复")
		}
		value, err := readPartText(part, 32)
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || id <= 0 {
			return response.BadRequest("base_submission_id 必须为正整数")
		}
		up.BaseSubmissionID = &id
	case "ch_database":
		value, err := readPartText(part, 256)
		if err != nil {
			return err
		}
		up.CHAuthProvided = true
		up.CHDatabase = strings.TrimSpace(value)
	case "ch_username":
		value, err := readPartText(part, 256)
		if err != nil {
			return err
		}
		up.CHAuthProvided = true
		up.CHUsername = strings.TrimSpace(value)
	case "ch_password":
		value, err := readPartText(part, 512)
		if err != nil {
			return err
		}
		up.CHAuthProvided = true
		// 密码按用户输入的原始值保存，绝不做任何裁剪。
		up.CHPassword = value
	case "report":
		if up.Report != nil {
			return response.BadRequest("实验报告重复上传")
		}
		if err := requireExtension(part.FileName(), "实验报告", ".pdf"); err != nil {
			return err
		}
		saved, err := h.store.SaveTemp(part, service.MaxSubmissionReportBytes, ".pdf", [][]byte{[]byte("%PDF-")})
		if err != nil {
			return mapUploadError(err, "实验报告 PDF")
		}
		up.Report = saved
		up.ReportName = part.FileName()
	case "code":
		if up.Code != nil {
			return response.BadRequest("源码包重复上传")
		}
		ext, magics, ok := service.SubmissionCodeFormat(part.FileName())
		if !ok {
			return response.New(response.CodeFileFormat, http.StatusBadRequest, "源码包仅支持 .zip/.tar.gz/.tgz")
		}
		saved, err := h.store.SaveTemp(part, service.MaxSubmissionCodeBytes, ext, magics)
		if err != nil {
			return mapUploadError(err, "源码包")
		}
		up.Code = saved
		up.CodeName = part.FileName()
	case "watermark":
		if up.Watermark != nil {
			return response.BadRequest("水印文件重复上传")
		}
		if err := requireExtension(part.FileName(), "水印文件", ".txt"); err != nil {
			return err
		}
		saved, err := h.store.SaveTemp(part, service.MaxSubmissionWatermarkBytes, ".txt", nil)
		if err != nil {
			return mapUploadError(err, "水印文件")
		}
		up.Watermark = saved
	default:
		if !strings.HasPrefix(field, "csv_") {
			return nil
		}
		slotKey := strings.TrimPrefix(field, "csv_")
		if slotKey == "" {
			return response.BadRequest("离线 CSV 槽位键不能为空")
		}
		if _, dup := up.OfflineCSV[slotKey]; dup {
			return response.BadRequest("离线槽位 " + slotKey + " 重复上传")
		}
		if err := requireExtension(part.FileName(), "离线 CSV", ".csv"); err != nil {
			return err
		}
		saved, err := h.store.SaveTemp(part, service.MaxOfflineCSVTotalBytes, ".csv", nil)
		if err != nil {
			return mapUploadError(err, "离线 CSV")
		}
		*offlineTotal += saved.Size
		if *offlineTotal > service.MaxOfflineCSVTotalBytes {
			h.store.RemoveTemp(saved.TempPath)
			return response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge,
				"离线 CSV 合计超过 20MB 上限")
		}
		up.OfflineCSV[slotKey] = saved
		up.OfflineCSVName[slotKey] = part.FileName()
	}
	return nil
}

// requireExtension 校验上传文件扩展名（忽略大小写），只接受白名单后缀。
func requireExtension(filename, label string, allowed ...string) error {
	lower := strings.ToLower(filename)
	for _, ext := range allowed {
		if strings.HasSuffix(lower, ext) {
			return nil
		}
	}
	return response.New(response.CodeFileFormat, http.StatusBadRequest,
		label+"仅支持 "+strings.Join(allowed, "/")+" 格式")
}

// readPartText 读取短文本字段的原始内容并限制长度；规范化由调用方按字段语义处理。
// 读取阶段的请求体超限统一映射为 413。
func readPartText(part *multipart.Part, maxBytes int64) (string, error) {
	body, err := io.ReadAll(io.LimitReader(part, maxBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return "", response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge,
				"上传内容超过 210MB 上限")
		}
		return "", response.BadRequest("读取上传字段失败")
	}
	if int64(len(body)) > maxBytes {
		return "", response.BadRequest("上传字段 " + part.FormName() + " 过长")
	}
	return string(body), nil
}

// mapUploadError 把文件存储错误映射为统一业务错误。
func mapUploadError(err error, label string) error {
	var maxErr *http.MaxBytesError
	switch {
	case errors.As(err, &maxErr):
		return response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "上传内容超过 210MB 上限")
	case errors.Is(err, filestore.ErrTooLarge):
		return response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, label+"超过大小上限")
	case errors.Is(err, filestore.ErrUnsupportedFormat):
		return response.New(response.CodeFileFormat, http.StatusBadRequest, label+"格式或魔数不合法")
	default:
		return err
	}
}

// runJudge 触发（或重测）一次异步评测。
func (h *JudgeHandler) runJudge(c *gin.Context) {
	user := middleware.CurrentUser(c)
	var in struct {
		SubmissionID int64 `json:"submission_id"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	result, err := h.svc.RunJudge(c.Request.Context(), user.ID, staffOf(user), in.SubmissionID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// judgeResult 返回评测状态与逐项诊断。
func (h *JudgeHandler) judgeResult(c *gin.Context) {
	user := middleware.CurrentUser(c)
	submissionID, err := strconv.ParseInt(c.Param("submissionId"), 10, 64)
	if err != nil || submissionID <= 0 {
		response.Fail(c, response.BadRequest("提交 ID 不合法"))
		return
	}
	result, err := h.svc.JudgeResult(c.Request.Context(), user.ID, staffOf(user), submissionID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// groupSubmissions 返回本组提交历史。
func (h *JudgeHandler) groupSubmissions(c *gin.Context) {
	user := middleware.CurrentUser(c)
	experimentID, ok := optionalExperimentIDQuery(c)
	if !ok {
		return
	}
	items, err := h.subs.GroupSubmissions(c.Request.Context(), user.ID, experimentID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// myGrades 返回当前学生的实验维度个人成绩（独立于本组提交历史）。
func (h *JudgeHandler) myGrades(c *gin.Context) {
	user := middleware.CurrentUser(c)
	experimentID, ok := optionalExperimentIDQuery(c)
	if !ok {
		return
	}
	items, err := h.subs.MyGrades(c.Request.Context(), user.ID, experimentID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

func (h *JudgeHandler) submissionReport(c *gin.Context) {
	h.serveSubmissionFile(c, "report", true, "application/pdf")
}

func (h *JudgeHandler) submissionCode(c *gin.Context) {
	h.serveSubmissionFile(c, "code", false, "application/octet-stream")
}

// serveSubmissionFile 输出受控提交文件：本组成员或 TA/ADMIN 可读。
func (h *JudgeHandler) serveSubmissionFile(c *gin.Context, kind string, inline bool, contentType string) {
	submissionID, ok := parseSubmissionID(c)
	if !ok {
		return
	}
	user := middleware.CurrentUser(c)
	rel, name, err := h.subs.SubmissionFile(c.Request.Context(), user.ID, isStaff(c), submissionID, kind)
	if err != nil {
		response.Fail(c, err)
		return
	}
	serveStoredFile(c, h.store, rel, name, inline, contentType)
}

// optionalExperimentIDQuery 解析可选的 experiment_id 查询参数。
func optionalExperimentIDQuery(c *gin.Context) (*int64, bool) {
	raw := strings.TrimSpace(c.Query("experiment_id"))
	if raw == "" {
		return nil, true
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("experiment_id 不合法"))
		return nil, false
	}
	return &id, true
}

func parseSubmissionID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("提交 ID 不合法"))
		return 0, false
	}
	return id, true
}
