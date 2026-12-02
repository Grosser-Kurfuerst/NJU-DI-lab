package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

const rosterMaxBodyBytes = 6 << 20

// AdminUserHandler 暴露名册与用户管理接口。
type AdminUserHandler struct {
	svc *service.AdminUserService
}

func (h *AdminUserHandler) importRoster(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, rosterMaxBodyBytes)
	file, err := c.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			response.Fail(c, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "名册文件超过 6MB 上限"))
			return
		}
		response.Fail(c, response.BadRequest("缺少 file 文件字段"))
		return
	}
	f, err := file.Open()
	if err != nil {
		response.Fail(c, response.BadRequest("无法读取名册文件"))
		return
	}
	defer f.Close()
	result, err := h.svc.ImportRoster(c.Request.Context(), file.Filename, f)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *AdminUserHandler) listRoster(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	result, err := h.svc.ListRoster(c.Request.Context(), c.Query("keyword"), c.Query("registered"), page, pageSize)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *AdminUserHandler) listUsers(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	result, err := h.svc.ListUsers(c.Request.Context(), c.Query("keyword"), c.Query("role"), page, pageSize)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *AdminUserHandler) createUser(c *gin.Context) {
	var req service.CreateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u, err := h.svc.CreateUser(c.Request.Context(), req)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, service.ToUserSummary(u))
}

func (h *AdminUserHandler) changeRole(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("用户 ID 不合法"))
		return
	}
	var req struct {
		Role string `json:"role"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u, err := h.svc.ChangeRole(c.Request.Context(), id, req.Role)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, service.ToUserSummary(u))
}

func (h *AdminUserHandler) resetPassword(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("用户 ID 不合法"))
		return
	}
	var req struct {
		NewPassword string `json:"new_password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	if err := h.svc.ResetPassword(c.Request.Context(), id, req.NewPassword); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
