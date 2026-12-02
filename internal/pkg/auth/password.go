package auth

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// ValidatePassword 是注册、引导管理员、建号、改密、重置密码共用的密码规则：
// 至少 8 个字符，且 UTF-8 编码后不超过 72 字节（bcrypt 上限）。
func ValidatePassword(pw string) error {
	if len([]rune(pw)) < 8 {
		return fmt.Errorf("密码至少需要 8 个字符")
	}
	if len([]byte(pw)) > 72 {
		return fmt.Errorf("密码 UTF-8 编码后不能超过 72 字节")
	}
	return nil
}

// HashPassword 使用 bcrypt 默认成本生成哈希。
func HashPassword(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// CheckPassword 校验明文与哈希是否匹配。
func CheckPassword(hash, pw string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil
}
