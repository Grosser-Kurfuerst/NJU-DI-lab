// Package response 提供统一的 JSON 信封与业务错误映射。
package response

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// 业务错误码。
const (
	CodeBadRequest           = 40001
	CodeRosterMismatch       = 40002
	CodeFileFormat           = 40003
	CodeImportRows           = 40004
	CodeTestUnitIncompatible = 40005
	CodeUnauthorized         = 40101
	CodeForbidden            = 40301
	CodeNotFound             = 40401
	CodeGroupFull            = 40901
	CodeGroupLocked          = 40902
	CodeOwnershipConflict    = 40903
	CodeStudentIDTaken       = 40904
	CodeLastAdmin            = 40905
	CodeGroupNotEmpty        = 40906
	CodeHostFull             = 40907
	CodePortVersionConflict  = 40908
	CodeJudgeBusy            = 40909
	CodeReviewStale          = 40910
	CodeOwnershipDuplicate   = 40911
	CodeFileTooLarge         = 41301
	CodeStaticReadOnly       = 40302
	CodeDeadlineExceeded     = 40303
	CodeEnvNotReady          = 40402
	CodeGatewayRolledBack    = 50002
	CodeGatewayUnconfirmed   = 50003
	CodeRateLimited          = 42901
	CodeNotImplemented       = 50101
	CodeInternal             = 50000
)

// AppError 是带 HTTP 状态与业务码的可返回错误。
type AppError struct {
	Code       int    `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"-"`
	Details    any    `json:"details"`
}

func (e *AppError) Error() string { return e.Message }

// New 构造业务错误。
func New(code, httpStatus int, message string) *AppError {
	return &AppError{Code: code, Message: message, HTTPStatus: httpStatus}
}

// WithDetails 返回带明细的错误副本。
func (e *AppError) WithDetails(details any) *AppError {
	cp := *e
	cp.Details = details
	return &cp
}

// 常用错误构造器。
func BadRequest(msg string) *AppError { return New(CodeBadRequest, http.StatusBadRequest, msg) }
func Unauthorized(msg string) *AppError {
	return New(CodeUnauthorized, http.StatusUnauthorized, msg)
}
func Forbidden(msg string) *AppError { return New(CodeForbidden, http.StatusForbidden, msg) }
func NotFound(msg string) *AppError  { return New(CodeNotFound, http.StatusNotFound, msg) }
func Conflict(code int, msg string) *AppError {
	return New(code, http.StatusConflict, msg)
}

// RosterMismatch 返回学号与真实姓名不匹配名册。
func RosterMismatch() *AppError {
	return New(CodeRosterMismatch, http.StatusBadRequest, "学号与真实姓名不匹配课程名册，请核对后重试")
}

// StudentIDTaken 返回学号已注册。
func StudentIDTaken() *AppError {
	return New(CodeStudentIDTaken, http.StatusConflict, "该学号已注册，如有异常请联系管理员重置密码")
}

type envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
	Details any    `json:"details"`
}

// OK 输出 200 成功信封。
func OK(c *gin.Context, data any) { c.JSON(http.StatusOK, envelope{Message: "ok", Data: data}) }

// Created 输出 201 成功信封。
func Created(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, envelope{Message: "ok", Data: data})
}

// Fail 按错误类型输出统一错误信封；非业务错误记录日志并统一 500。
func Fail(c *gin.Context, err error) {
	var appErr *AppError
	if errors.As(err, &appErr) {
		c.JSON(appErr.HTTPStatus, envelope{
			Code:    appErr.Code,
			Message: appErr.Message,
			Details: appErr.Details,
		})
		return
	}
	slog.Error("请求处理失败", "method", c.Request.Method, "path", c.Request.URL.Path, "error", err)
	c.JSON(http.StatusInternalServerError, envelope{
		Code:    CodeInternal,
		Message: "服务器内部错误",
	})
}
