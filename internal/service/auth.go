package service

import (
	"errors"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/jwtx"
)

// AuthService 后台账号认证
type AuthService struct {
	db *gorm.DB
}

// NewAuthService 构造
func NewAuthService(db *gorm.DB) *AuthService { return &AuthService{db: db} }

// Login 登录：校验账号密码，签发JWT
func (s *AuthService) Login(username, password string) (token string, roleCode string, err error) {
	var user model.SysUser
	err = s.db.Where("username = ? AND is_deleted = false", username).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", e.New(e.CodeUnauthorized, "账号或密码错误")
	}
	if err != nil {
		return "", "", err
	}
	if !user.Enable {
		return "", "", e.New(e.CodeForbidden, "账号已禁用")
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return "", "", e.New(e.CodeUnauthorized, "账号或密码错误")
	}
	token, err = jwtx.GenerateToken(user.ID, user.Username, user.RoleCode)
	if err != nil {
		return "", "", e.New(e.CodeInternal, "签发凭证失败")
	}
	return token, user.RoleCode, nil
}
