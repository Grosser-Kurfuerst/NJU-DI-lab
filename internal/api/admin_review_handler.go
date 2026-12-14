package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// AdminReviewHandler 暴露批阅进度、手动切版、保存评分与成绩导出接口（TA/ADMIN）。
type AdminReviewHandler struct {
	svc    *service.ReviewService
	grades *service.GradeExportService
}

// progress 处理 GET /api/admin/experiments/:id/submissions。
func (h *AdminReviewHandler) progress(c *gin.Context) {
	experimentID, ok := parseExperimentID(c)
	if !ok {
		return
	}
	result, err := h.svc.Progress(c.Request.Context(), experimentID, c.Query("status"), c.Query("keyword"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// setFinal 处理 POST /api/admin/submissions/:id/set-final（请求体可选）。
func (h *AdminReviewHandler) setFinal(c *gin.Context) {
	submissionID, ok := parseSubmissionID(c)
	if !ok {
		return
	}
	var in struct {
		ConflictResolutions []service.ConflictResolution `json:"conflict_resolutions"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	// 空请求体与 {} 均兼容；chunked（ContentLength=-1）同样尝试解析。
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
			response.Fail(c, response.BadRequest("请求体格式错误"))
			return
		}
	}
	dto, err := h.svc.SetFinal(c.Request.Context(), submissionID, in.ConflictResolutions)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

// review 处理 POST /api/admin/submissions/:id/review。
func (h *AdminReviewHandler) review(c *gin.Context) {
	submissionID, ok := parseSubmissionID(c)
	if !ok {
		return
	}
	user := middleware.CurrentUser(c)
	var in service.ReviewInput
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	dto, err := h.svc.Review(c.Request.Context(), user.ID, submissionID, in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

// exportGrades 处理 GET /api/admin/experiments/:id/export-grades?format=csv|xlsx。
func (h *AdminReviewHandler) exportGrades(c *gin.Context) {
	experimentID, ok := parseExperimentID(c)
	if !ok {
		return
	}
	body, filename, contentType, err := h.grades.Export(c.Request.Context(), experimentID, c.Query("format"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	c.Header("Content-Disposition", filestore.ContentDisposition(filename, false))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, contentType, body)
}
