package service

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/config"
	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
)

// EnsureInitialAdmin 在空库中一次性引导首个 ADMIN；已有管理员时幂等返回 nil。
func EnsureInitialAdmin(ctx context.Context, db *gorm.DB, cfg *config.Config) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('bootstrap_admin'))").Error; err != nil {
			return fmt.Errorf("获取管理员引导锁失败: %w", err)
		}
		var adminCount int64
		if err := tx.Model(&model.User{}).Where("role = ?", model.RoleAdmin).Count(&adminCount).Error; err != nil {
			return fmt.Errorf("统计管理员失败: %w", err)
		}
		if adminCount > 0 {
			return nil
		}

		if cfg.InitAdminStudentID == "" && cfg.InitAdminPassword == "" {
			return fmt.Errorf("系统尚未初始化管理员：请同时配置 INIT_ADMIN_STUDENT_ID 与 INIT_ADMIN_PASSWORD 后重启")
		}
		if cfg.InitAdminStudentID == "" || cfg.InitAdminPassword == "" {
			return fmt.Errorf("INIT_ADMIN_STUDENT_ID 与 INIT_ADMIN_PASSWORD 必须成对配置")
		}
		if err := auth.ValidatePassword(cfg.InitAdminPassword); err != nil {
			return fmt.Errorf("INIT_ADMIN_PASSWORD 不合法: %w", err)
		}

		var conflicting int64
		if err := tx.Model(&model.User{}).Where("student_id = ?", cfg.InitAdminStudentID).Count(&conflicting).Error; err != nil {
			return err
		}
		if conflicting > 0 {
			return fmt.Errorf("学号 %s 已被非管理员账号占用，无法引导首个管理员", cfg.InitAdminStudentID)
		}

		hash, err := auth.HashPassword(cfg.InitAdminPassword)
		if err != nil {
			return err
		}
		admin := model.User{
			StudentID:    cfg.InitAdminStudentID,
			RealName:     cfg.InitAdminName,
			Username:     cfg.InitAdminName,
			Email:        "",
			PasswordHash: &hash,
			AuthSource:   model.AuthSourceLocal,
			Role:         model.RoleAdmin,
			AuthVersion:  1,
		}
		if err := tx.Create(&admin).Error; err != nil {
			return fmt.Errorf("创建首个管理员失败: %w", err)
		}
		return nil
	})
}

// lockUserForUpdate 在事务内按主键锁定用户行。
func lockUserForUpdate(tx *gorm.DB, uid int64) (*model.User, error) {
	var u model.User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, uid).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}
