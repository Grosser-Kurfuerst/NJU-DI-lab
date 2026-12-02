package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// AuthHandler 暴露认证与个人资料接口。
type AuthHandler struct {
	svc    *service.AuthService
	groups *service.GroupService
}

type meResponse struct {
	service.UserSummaryDTO
	Group *service.MyGroupDTO `json:"group"`
}

func (h *AuthHandler) register(c *gin.Context) {
	var req service.RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u, err := h.svc.Register(c.Request.Context(), req)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, service.ToUserSummary(u))
}

func (h *AuthHandler) login(c *gin.Context) {
	var req struct {
		StudentID string `json:"student_id"`
		Password  string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	result, err := h.svc.Login(c.Request.Context(), req.StudentID, req.Password)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"token":      result.Token,
		"expires_at": result.ExpiresAt,
		"user":       service.ToUserSummary(result.User),
	})
}

func (h *AuthHandler) logout(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if err := h.svc.Logout(c.Request.Context(), u.ID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AuthHandler) ssoDisabled(c *gin.Context) {
	response.Fail(c, response.New(response.CodeNotImplemented, http.StatusNotImplemented, "NJU SSO 暂未启用"))
}

func (h *AuthHandler) me(c *gin.Context) {
	u := middleware.CurrentUser(c)
	var group *service.MyGroupDTO
	if h.groups != nil {
		g, err := h.groups.GetMyGroupByUser(c.Request.Context(), u.ID)
		if err != nil {
			response.Fail(c, err)
			return
		}
		group = g
	}
	response.OK(c, meResponse{UserSummaryDTO: service.ToUserSummary(u), Group: group})
}

func (h *AuthHandler) updateProfile(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Email    string `json:"email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u := middleware.CurrentUser(c)
	updated, err := h.svc.UpdateProfile(c.Request.Context(), u.ID, req.Username, req.Email)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, service.ToUserSummary(updated))
}

func (h *AuthHandler) changePassword(c *gin.Context) {
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u := middleware.CurrentUser(c)
	result, err := h.svc.ChangePassword(c.Request.Context(), u.ID, req.OldPassword, req.NewPassword)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"token": result.Token, "expires_at": result.ExpiresAt})
}
