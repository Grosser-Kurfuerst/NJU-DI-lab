package model

import "time"

// LabGroup 是实验小组；expected_watermarks 仅管理员接口可读。
type LabGroup struct {
	ID                 int64     `gorm:"column:id;primaryKey"`
	GroupNo            int       `gorm:"column:group_no"`
	Name               string    `gorm:"column:name"`
	LeaderID           *int64    `gorm:"column:leader_id"`
	Locked             bool      `gorm:"column:locked"`
	ExpectedWatermarks []string  `gorm:"column:expected_watermarks;type:jsonb;serializer:json"`
	CreatedAt          time.Time `gorm:"column:created_at"`
	UpdatedAt          time.Time `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (LabGroup) TableName() string { return "lab_groups" }

// LabGroupMember 是小组与用户的唯一归属关系。
type LabGroupMember struct {
	ID       int64     `gorm:"column:id;primaryKey"`
	GroupID  int64     `gorm:"column:group_id"`
	UserID   int64     `gorm:"column:user_id"`
	JoinedAt time.Time `gorm:"column:joined_at"`
}

// TableName 显式绑定表名。
func (LabGroupMember) TableName() string { return "lab_group_members" }
