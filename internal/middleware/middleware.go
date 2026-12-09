// Package middleware 接入层中间件：JWT认证 + RBAC角色权限
package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/jwtx"
	"web3-asset-platform/internal/pkg/resp"
)

const (
	CtxKeyUserID   = "ctx_user_id"
	CtxKeyUsername = "ctx_username"
	CtxKeyRole     = "ctx_role"
)

// AuthJWT JWT 认证中间件
func AuthJWT() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			resp.Abort(c, http.StatusUnauthorized, e.CodeUnauthorized, "缺少 Bearer Token")
			return
		}
		claims, err := jwtx.ParseToken(strings.TrimPrefix(header, "Bearer "))
		if err != nil {
			resp.Abort(c, http.StatusUnauthorized, e.CodeUnauthorized, "Token无效或已过期")
			return
		}
		c.Set(CtxKeyUserID, claims.UserID)
		c.Set(CtxKeyUsername, claims.Username)
		c.Set(CtxKeyRole, claims.RoleCode)
		c.Next()
	}
}

// RequireRoles RBAC 角色校验；留空表示登录即可访问
func RequireRoles(roles ...string) gin.HandlerFunc {
	allowAll := len(roles) == 0
	allowed := map[string]bool{}
	for _, r := range roles {
		allowed[r] = true
	}
	return func(c *gin.Context) {
		if allowAll {
			c.Next()
			return
		}
		role := c.GetString(CtxKeyRole)
		if role == model.RoleAdmin || allowed[role] {
			c.Next()
			return
		}
		resp.Abort(c, http.StatusForbidden, e.CodeForbidden, "当前角色("+role+")无权限执行该操作")
	}
}

// CurrentUser 获取当前登录用户（处理器使用）
func CurrentUser(c *gin.Context) (userID int64, role string) {
	uid, _ := c.Get(CtxKeyUserID)
	roleStr, _ := c.Get(CtxKeyRole)
	id, _ := uid.(int64)
	return id, roleStr.(string)
}
