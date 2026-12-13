package service

import (
	"gorm.io/gorm"

	"njudilab/internal/model"
)

// SubmissionGroupProtector 通过历史提交冻结已提交过作业的小组。
// 调用方必须已持有组行锁。
type SubmissionGroupProtector struct{}

var _ GroupProtector = (*SubmissionGroupProtector)(nil)

// NewSubmissionGroupProtector 构造提交历史保护器。
func NewSubmissionGroupProtector(_ *gorm.DB) *SubmissionGroupProtector {
	return &SubmissionGroupProtector{}
}

// IsGroupProtectedTx 判断小组是否已存在历史提交。
func (p *SubmissionGroupProtector) IsGroupProtectedTx(tx *gorm.DB, groupID int64) (bool, error) {
	var count int64
	if err := tx.Model(&model.Submission{}).Where("group_id = ?", groupID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// UnionGroupProtector 把多个保护器组合成并集：任一判定受保护即受保护。
// 调用方必须已持有组行锁，且各保护器查询均在传入的 tx 内执行。
type UnionGroupProtector struct {
	protectors []GroupProtector
}

var _ GroupProtector = (*UnionGroupProtector)(nil)

// NewUnionGroupProtector 构造并集保护器（忽略 nil 成员）。
func NewUnionGroupProtector(protectors ...GroupProtector) *UnionGroupProtector {
	valid := make([]GroupProtector, 0, len(protectors))
	for _, protector := range protectors {
		if protector != nil {
			valid = append(valid, protector)
		}
	}
	return &UnionGroupProtector{protectors: valid}
}

// IsGroupProtectedTx 依次询问各保护器，命中即返回受保护。
func (p *UnionGroupProtector) IsGroupProtectedTx(tx *gorm.DB, groupID int64) (bool, error) {
	for _, protector := range p.protectors {
		protected, err := protector.IsGroupProtectedTx(tx, groupID)
		if err != nil {
			return false, err
		}
		if protected {
			return true, nil
		}
	}
	return false, nil
}
