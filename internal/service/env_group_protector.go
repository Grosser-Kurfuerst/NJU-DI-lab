package service

import (
	"gorm.io/gorm"

	"njudilab/internal/model"
)

// EnvGroupProtector 通过 group_environments 冻结有环境记录的小组。
// 调用方必须已持有组行锁。
type EnvGroupProtector struct{}

var _ GroupProtector = (*EnvGroupProtector)(nil)

// NewEnvGroupProtector 构造环境保护器。
func NewEnvGroupProtector(_ *gorm.DB) *EnvGroupProtector {
	return &EnvGroupProtector{}
}

// IsGroupProtectedTx 判断小组是否已有环境记录。
func (p *EnvGroupProtector) IsGroupProtectedTx(tx *gorm.DB, groupID int64) (bool, error) {
	var count int64
	if err := tx.Model(&model.GroupEnvironment{}).Where("group_id = ?", groupID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}
