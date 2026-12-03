package api

import (
	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// EnvHandler 暴露学生端实验环境接口。
type EnvHandler struct {
	svc *service.EnvService
}

func (h *EnvHandler) my(c *gin.Context) {
	u := middleware.CurrentUser(c)
	dto, err := h.svc.MyEnv(c.Request.Context(), u.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

func (h *EnvHandler) provision(c *gin.Context) {
	u := middleware.CurrentUser(c)
	dto, err := h.svc.Provision(c.Request.Context(), u.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

func (h *EnvHandler) start(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if err := h.svc.Start(c.Request.Context(), u.ID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *EnvHandler) stop(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if err := h.svc.Stop(c.Request.Context(), u.ID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *EnvHandler) reset(c *gin.Context) {
	var req struct {
		ConfirmGroupName string `json:"confirm_group_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u := middleware.CurrentUser(c)
	dto, err := h.svc.Reset(c.Request.Context(), u.ID, req.ConfirmGroupName)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

func (h *EnvHandler) updatePorts(c *gin.Context) {
	var req struct {
		PortConfigVersion int                 `json:"port_config_version"`
		Mappings          []model.PortMapping `json:"mappings"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u := middleware.CurrentUser(c)
	dto, err := h.svc.UpdatePorts(c.Request.Context(), u.ID, req.PortConfigVersion, req.Mappings)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}
