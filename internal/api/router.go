// Package api 装配 Gin 路由与中间件。
package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"njudilab/internal/api/middleware"
	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// NewRouter 装配全部 M1 HTTP 路由。
func NewRouter(db *gorm.DB, tokens *auth.Manager, authSvc *service.AuthService, adminUserSvc *service.AdminUserService) *gin.Engine {
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(gin.CustomRecovery(func(c *gin.Context, _ any) {
		response.Fail(c, response.New(response.CodeInternal, http.StatusInternalServerError, "服务器内部错误"))
		c.Abort()
	}))
	r.Use(cors())
	r.NoRoute(func(c *gin.Context) {
		response.Fail(c, response.NotFound("接口不存在"))
	})
	r.NoMethod(func(c *gin.Context) {
		response.Fail(c, response.New(response.CodeBadRequest, http.StatusMethodNotAllowed, "请求方法不支持"))
	})

	authH := &AuthHandler{svc: authSvc}
	adminH := &AdminUserHandler{svc: adminUserSvc}

	api := r.Group("/api")
	api.POST("/auth/register", authH.register)
	api.POST("/auth/login", authH.login)
	api.GET("/auth/sso/login", authH.ssoDisabled)
	api.GET("/auth/sso/callback", authH.ssoDisabled)

	authed := api.Group("")
	authed.Use(middleware.RequireAuth(db, tokens))
	authed.POST("/auth/logout", authH.logout)
	authed.GET("/user/me", authH.me)
	authed.PUT("/user/profile", authH.updateProfile)
	authed.PUT("/user/password", authH.changePassword)

	admin := authed.Group("/admin")
	admin.Use(middleware.RequireRoles(model.RoleAdmin))
	admin.POST("/roster/import", adminH.importRoster)
	admin.GET("/roster", adminH.listRoster)
	admin.GET("/users", adminH.listUsers)
	admin.POST("/users", adminH.createUser)
	admin.PUT("/users/:id/role", adminH.changeRole)
	admin.POST("/users/:id/reset-password", adminH.resetPassword)

	return r
}

func cors() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
		}
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, Range")
		c.Header("Access-Control-Expose-Headers", "Content-Disposition, Content-Range, Accept-Ranges")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
