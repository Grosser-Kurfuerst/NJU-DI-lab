// Package middleware 提供 JWT 鉴权与 RBAC 角色守卫。
package middleware

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/response"
)

const userKey = "auth.user"

// RequireAuth 校验 Bearer JWT、DB auth_version 与用户存在性。
func RequireAuth(db *gorm.DB, tokens *auth.Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			abortUnauthorized(c)
			return
		}
		raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		claims, err := tokens.Parse(raw)
		if err != nil {
			abortUnauthorized(c)
			return
		}
		var u model.User
		err = db.WithContext(c.Request.Context()).First(&u, claims.UID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			abortUnauthorized(c)
			return
		}
		if err != nil {
			slog.Error("鉴权查询用户失败", "uid", claims.UID, "error", err)
			response.Fail(c, err)
			c.Abort()
			return
		}
		if u.AuthVersion != claims.AuthVersion {
			abortUnauthorized(c)
			return
		}
		c.Set(userKey, &u)
		c.Next()
	}
}

// CurrentUser 返回中间件注入的最新用户。
func CurrentUser(c *gin.Context) *model.User {
	v, ok := c.Get(userKey)
	if !ok {
		return nil
	}
	u, _ := v.(*model.User)
	return u
}

// RequireRoles 依据数据库中的最新角色放行。
func RequireRoles(roles ...string) gin.HandlerFunc {
	allowed := make(map[string]bool, len(roles))
	for _, r := range roles {
		allowed[r] = true
	}
	return func(c *gin.Context) {
		u := CurrentUser(c)
		if u == nil {
			abortUnauthorized(c)
			return
		}
		if !allowed[u.Role] {
			response.Fail(c, response.Forbidden("当前角色无权执行该操作"))
			c.Abort()
			return
		}
		c.Next()
	}
}

func abortUnauthorized(c *gin.Context) {
	response.Fail(c, response.Unauthorized("未登录或登录已失效，请重新登录"))
	c.Abort()
}
