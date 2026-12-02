// Package model 定义数据库实体及其显式表名绑定。
package model

import "time"

// 认证来源。
const (
	AuthSourceLocal  = "LOCAL"
	AuthSourceNjuSSO = "NJU_SSO"
)

// 角色。
const (
	RoleStudent = "STUDENT"
	RoleTA      = "TA"
	RoleAdmin   = "ADMIN"
)

// CourseRoster 是课程名册，作为注册核验与成绩导出的权威来源。
type CourseRoster struct {
	ID        int64     `gorm:"column:id;primaryKey"`
	StudentID string    `gorm:"column:student_id"`
	RealName  string    `gorm:"column:real_name"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 显式绑定表名，避免 GORM 复数化。
func (CourseRoster) TableName() string { return "course_roster" }

// User 是平台账号。
type User struct {
	ID           int64     `gorm:"column:id;primaryKey"`
	StudentID    string    `gorm:"column:student_id"`
	RealName     string    `gorm:"column:real_name"`
	Username     string    `gorm:"column:username"`
	Email        string    `gorm:"column:email"`
	PasswordHash *string   `gorm:"column:password_hash"`
	AuthSource   string    `gorm:"column:auth_source"`
	Role         string    `gorm:"column:role"`
	AuthVersion  int       `gorm:"column:auth_version"`
	CreatedAt    time.Time `gorm:"column:created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (User) TableName() string { return "users" }
