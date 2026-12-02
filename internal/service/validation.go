package service

import (
	"fmt"
	"unicode/utf8"

	"njudilab/internal/pkg/response"
)

// 与 0001 迁移中的列宽保持一致，避免超长输入落到 PostgreSQL 变成 500。
const (
	maxStudentIDLen = 32
	maxRealNameLen  = 64
	maxUsernameLen  = 64
	maxEmailLen     = 128
)

func validateUserFields(studentID, realName, username, email string) error {
	if utf8.RuneCountInString(studentID) > maxStudentIDLen {
		return response.BadRequest(fmt.Sprintf("学号长度不能超过 %d 个字符", maxStudentIDLen))
	}
	if utf8.RuneCountInString(realName) > maxRealNameLen {
		return response.BadRequest(fmt.Sprintf("真实姓名长度不能超过 %d 个字符", maxRealNameLen))
	}
	if utf8.RuneCountInString(username) > maxUsernameLen {
		return response.BadRequest(fmt.Sprintf("昵称长度不能超过 %d 个字符", maxUsernameLen))
	}
	if utf8.RuneCountInString(email) > maxEmailLen {
		return response.BadRequest(fmt.Sprintf("邮箱长度不能超过 %d 个字符", maxEmailLen))
	}
	return nil
}

func validateRosterFieldLengths(studentID, realName string) string {
	if utf8.RuneCountInString(studentID) > maxStudentIDLen {
		return fmt.Sprintf("学号长度不能超过 %d 个字符", maxStudentIDLen)
	}
	if utf8.RuneCountInString(realName) > maxRealNameLen {
		return fmt.Sprintf("姓名长度不能超过 %d 个字符", maxRealNameLen)
	}
	return ""
}
