package service

import (
	"errors"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"web3-asset-platform/internal/model"
	"web3-asset-platform/internal/pkg/e"
	"web3-asset-platform/internal/pkg/jwtx"
)

// AuthService provides admin account authentication.
type AuthService struct {
	db *gorm.DB
}

// NewAuthService constructs the service.
func NewAuthService(db *gorm.DB) *AuthService { return &AuthService{db: db} }

// Login performs login: validates credentials and issues a JWT.
func (s *AuthService) Login(username, password string) (token string, roleCode string, err error) {
	var user model.SysUser
	err = s.db.Where("username = ? AND is_deleted = false", username).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", e.New(e.CodeUnauthorized, "Invalid username or password")
	}
	if err != nil {
		return "", "", err
	}
	if !user.Enable {
		return "", "", e.New(e.CodeForbidden, "Account disabled")
	}
	if bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) != nil {
		return "", "", e.New(e.CodeUnauthorized, "Invalid username or password")
	}
	token, err = jwtx.GenerateToken(user.ID, user.Username, user.RoleCode)
	if err != nil {
		return "", "", e.New(e.CodeInternal, "Failed to issue credentials")
	}
	return token, user.RoleCode, nil
}
