package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// JudgeHandler 暴露 ClickHouse 同步预检接口。
type JudgeHandler struct {
	svc *service.JudgeService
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
