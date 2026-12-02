package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/response"
)

// AuthService 负责注册、登录、登出与个人资料维护。
type AuthService struct {
	db       *gorm.DB
	tokens   *auth.Manager
	provider auth.AuthProvider
}

// NewAuthService 构造认证服务。
func NewAuthService(db *gorm.DB, tokens *auth.Manager, provider auth.AuthProvider) *AuthService {
	return &AuthService{db: db, tokens: tokens, provider: provider}
}

// RegisterRequest 是学生注册输入。
type RegisterRequest struct {
	StudentID string `json:"student_id"`
	RealName  string `json:"real_name"`
	Username  string `json:"username"`
	Email     string `json:"email"`
	Password  string `json:"password"`
}

// LoginResult 是登录/改密后返回的令牌与用户。
type LoginResult struct {
	Token     string      `json:"token"`
	ExpiresAt time.Time   `json:"expires_at"`
	User      *model.User `json:"-"`
}

// Register 在名册行共享锁内完成双字段核验并创建本地账号。
func (s *AuthService) Register(ctx context.Context, req RegisterRequest) (*model.User, error) {
	req.StudentID = strings.TrimSpace(req.StudentID)
	req.RealName = strings.TrimSpace(req.RealName)
	req.Username = strings.TrimSpace(req.Username)
	req.Email = strings.TrimSpace(req.Email)
	if req.StudentID == "" || req.RealName == "" || req.Username == "" {
		return nil, response.BadRequest("学号、真实姓名与昵称均不能为空")
	}
	if err := validateUserFields(req.StudentID, req.RealName, req.Username, req.Email); err != nil {
		return nil, err
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		return nil, response.BadRequest(err.Error())
	}

	var user model.User
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var roster model.CourseRoster
		err := tx.Clauses(clause.Locking{Strength: "SHARE"}).
			Where("student_id = ?", req.StudentID).First(&roster).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.RosterMismatch()
		}
		if err != nil {
			return err
		}
		if roster.RealName != req.RealName {
			return response.RosterMismatch()
		}

		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			return err
		}
		user = model.User{
			StudentID:    roster.StudentID,
			RealName:     roster.RealName,
			Username:     req.Username,
			Email:        req.Email,
			PasswordHash: &hash,
			AuthSource:   model.AuthSourceLocal,
			Role:         model.RoleStudent,
			AuthVersion:  1,
		}
		if err := tx.Create(&user).Error; err != nil {
			if isUniqueViolation(err) {
				return response.StudentIDTaken()
			}
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// Login 通过认证提供者校验凭据并签发 JWT。
func (s *AuthService) Login(ctx context.Context, studentID, password string) (*LoginResult, error) {
	studentID = strings.TrimSpace(studentID)
	if studentID == "" || password == "" {
		return nil, response.BadRequest("学号与密码不能为空")
	}
	u, err := s.provider.Authenticate(ctx, auth.LoginRequest{StudentID: studentID, Password: password})
	if errors.Is(err, auth.ErrInvalidCredentials) {
		return nil, response.BadRequest("学号或密码错误")
	}
	if err != nil {
		return nil, err
	}
	token, exp, err := s.tokens.Sign(u)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: token, ExpiresAt: exp, User: u}, nil
}

// Logout 递增 auth_version，使该用户全部旧令牌立即失效。
func (s *AuthService) Logout(ctx context.Context, uid int64) error {
	res := s.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", uid).
		UpdateColumn("auth_version", gorm.Expr("auth_version + 1"))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return response.NotFound("用户不存在")
	}
	return nil
}

// GetUser 读取用户当前状态。
func (s *AuthService) GetUser(ctx context.Context, uid int64) (*model.User, error) {
	var u model.User
	if err := s.db.WithContext(ctx).First(&u, uid).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("用户不存在")
		}
		return nil, err
	}
	return &u, nil
}

// UpdateProfile 仅允许修改昵称与邮箱。
func (s *AuthService) UpdateProfile(ctx context.Context, uid int64, username, email string) (*model.User, error) {
	username = strings.TrimSpace(username)
	email = strings.TrimSpace(email)
	if username == "" {
		return nil, response.BadRequest("昵称不能为空")
	}
	if err := validateUserFields("", "", username, email); err != nil {
		return nil, err
	}
	res := s.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", uid).
		Updates(map[string]any{"username": username, "email": email})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, response.NotFound("用户不存在")
	}
	return s.GetUser(ctx, uid)
}

// ChangePassword 校验原密码、更新哈希并递增 auth_version，返回新令牌。
func (s *AuthService) ChangePassword(ctx context.Context, uid int64, oldPassword, newPassword string) (*LoginResult, error) {
	if err := auth.ValidatePassword(newPassword); err != nil {
		return nil, response.BadRequest(err.Error())
	}
	var updated model.User
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		u, err := lockUserForUpdate(tx, uid)
		if err != nil {
			return err
		}
		if u == nil {
			return response.NotFound("用户不存在")
		}
		if u.PasswordHash == nil || !auth.CheckPassword(*u.PasswordHash, oldPassword) {
			return response.BadRequest("原密码错误")
		}
		hash, err := auth.HashPassword(newPassword)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.User{}).Where("id = ?", uid).Updates(map[string]any{
			"password_hash": hash,
			"auth_version":  gorm.Expr("auth_version + 1"),
		}).Error; err != nil {
			return err
		}
		return tx.First(&updated, uid).Error
	})
	if err != nil {
		return nil, err
	}
	token, exp, err := s.tokens.Sign(&updated)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: token, ExpiresAt: exp, User: &updated}, nil
}
