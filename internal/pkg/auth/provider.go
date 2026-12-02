package auth

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"njudilab/internal/model"
)

// ErrInvalidCredentials 表示学号或密码错误。
var ErrInvalidCredentials = errors.New("学号或密码错误")

// LoginRequest 是认证输入的通用结构。
type LoginRequest struct {
	StudentID string
	Password  string
}

// AuthProvider 抽象登录方式，便于后续接入 NJU SSO。
type AuthProvider interface {
	Name() string
	Authenticate(ctx context.Context, req LoginRequest) (*model.User, error)
}

// LocalAuthProvider 使用课程本地账号与 bcrypt 校验。
type LocalAuthProvider struct {
	db *gorm.DB
}

// NewLocalAuthProvider 构造本地认证提供者。
func NewLocalAuthProvider(db *gorm.DB) *LocalAuthProvider {
	return &LocalAuthProvider{db: db}
}

// Name 返回提供者名称。
func (p *LocalAuthProvider) Name() string { return "LOCAL" }

// Authenticate 按学号查询本地账号并校验密码。
func (p *LocalAuthProvider) Authenticate(ctx context.Context, req LoginRequest) (*model.User, error) {
	var u model.User
	err := p.db.WithContext(ctx).
		Where("student_id = ? AND auth_source = ?", req.StudentID, model.AuthSourceLocal).
		First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if u.PasswordHash == nil || !CheckPassword(*u.PasswordHash, req.Password) {
		return nil, ErrInvalidCredentials
	}
	return &u, nil
}
