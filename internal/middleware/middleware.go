// Package middleware access-layer middleware: JWT authentication + RBAC role permissions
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

// AuthJWT is the JWT authentication middleware
func AuthJWT() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			resp.Abort(c, http.StatusUnauthorized, e.CodeUnauthorized, "missing Bearer token")
			return
		}
		claims, err := jwtx.ParseToken(strings.TrimPrefix(header, "Bearer "))
		if err != nil {
			resp.Abort(c, http.StatusUnauthorized, e.CodeUnauthorized, "token invalid or expired")
			return
		}
		c.Set(CtxKeyUserID, claims.UserID)
		c.Set(CtxKeyUsername, claims.Username)
		c.Set(CtxKeyRole, claims.RoleCode)
		c.Next()
	}
}

// RequireRoles enforces RBAC roles; empty means any authenticated user has access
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
		resp.Abort(c, http.StatusForbidden, e.CodeForbidden, "current role ("+role+") is not allowed to perform this operation")
	}
}

// CurrentUser returns the current authenticated user (for handlers)
func CurrentUser(c *gin.Context) (userID int64, role string) {
	uid, _ := c.Get(CtxKeyUserID)
	roleStr, _ := c.Get(CtxKeyRole)
	id, _ := uid.(int64)
	return id, roleStr.(string)
}
