package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// AdminExperimentHandler 暴露实验增删改与文件上传接口。
type AdminExperimentHandler struct {
	svc                *service.ExperimentService
	maxPDFBytes        int64
	maxAttachmentBytes int64
}

func (h *AdminExperimentHandler) create(c *gin.Context) {
	var in service.ExperimentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	detail, err := h.svc.Create(c.Request.Context(), in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, detail)
}

func (h *AdminExperimentHandler) update(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	var in service.ExperimentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	detail, err := h.svc.Update(c.Request.Context(), id, in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, detail)
}

func (h *AdminExperimentHandler) delete(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), id); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminExperimentHandler) uploadPDF(c *gin.Context) {
	h.upload(c, h.maxPDFBytes, func(id int64, filename string, r io.Reader) error {
		_, err := h.svc.UploadPDF(c.Request.Context(), id, filename, r)
		return err
	})
}

func (h *AdminExperimentHandler) uploadAttachment(c *gin.Context) {
	h.upload(c, h.maxAttachmentBytes, func(id int64, filename string, r io.Reader) error {
		_, err := h.svc.UploadAttachment(c.Request.Context(), id, filename, r)
		return err
	})
}

func (h *AdminExperimentHandler) deletePDF(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	if err := h.svc.ClearPDF(c.Request.Context(), id); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminExperimentHandler) deleteAttachment(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	if err := h.svc.ClearAttachment(c.Request.Context(), id); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminExperimentHandler) upload(c *gin.Context, maxBytes int64,
	do func(id int64, filename string, r io.Reader) error) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes+(4<<20))
	fileHeader, err := c.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			response.Fail(c, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "文件超过大小上限"))
			return
		}
		response.Fail(c, response.BadRequest("缺少 file 文件字段"))
		return
	}
	f, err := fileHeader.Open()
	if err != nil {
		response.Fail(c, response.BadRequest("无法读取上传文件"))
		return
	}
	defer f.Close()
	if err := do(id, fileHeader.Filename, f); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
