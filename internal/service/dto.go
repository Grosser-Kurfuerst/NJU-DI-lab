package service

import (
	"time"

	"njudilab/internal/model"
)

// UserSummaryDTO 是对外暴露的用户视图，绝不包含密码哈希。
type UserSummaryDTO struct {
	ID         int64     `json:"id"`
	StudentID  string    `json:"student_id"`
	RealName   string    `json:"real_name"`
	Username   string    `json:"username"`
	Email      string    `json:"email"`
	Role       string    `json:"role"`
	AuthSource string    `json:"auth_source"`
	CreatedAt  time.Time `json:"created_at"`
}

// ToUserSummary 将用户实体转换为脱敏 DTO。
func ToUserSummary(u *model.User) UserSummaryDTO {
	return UserSummaryDTO{
		ID:         u.ID,
		StudentID:  u.StudentID,
		RealName:   u.RealName,
		Username:   u.Username,
		Email:      u.Email,
		Role:       u.Role,
		AuthSource: u.AuthSource,
		CreatedAt:  u.CreatedAt,
	}
}

// Page 是统一分页信封。
type Page[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}
