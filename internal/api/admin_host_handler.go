package api

import (
	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// AdminHostHandler 暴露宿主机管理与静态覆盖接口。
type AdminHostHandler struct {
	svc *service.AdminHostService
}

func (h *AdminHostHandler) list(c *gin.Context) {
	hosts, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, hosts)
}

func (h *AdminHostHandler) create(c *gin.Context) {
	var input service.HostInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	host, err := h.svc.Create(c.Request.Context(), input)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, host)
}

func (h *AdminHostHandler) update(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	var input service.HostInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	host, err := h.svc.Update(c.Request.Context(), id, input)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, host)
}

func (h *AdminHostHandler) ping(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	result, err := h.svc.Ping(c.Request.Context(), id)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *AdminHostHandler) environments(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	envs, err := h.svc.Environments(c.Request.Context(), id)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, envs)
}

func (h *AdminHostHandler) setStaticEnv(c *gin.Context) {
	groupID, ok := parsePathID(c)
	if !ok {
		return
	}
	var input service.StaticEnvInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	if err := h.svc.SetStaticEnv(c.Request.Context(), groupID, input); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminHostHandler) reconcile(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	host, err := h.svc.Reconcile(c.Request.Context(), id)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, host)
}
