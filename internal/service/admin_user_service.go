package service

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/response"
)

// AdminUserService 负责课程名册导入与用户管理。
type AdminUserService struct {
	db *gorm.DB
}

// NewAdminUserService 构造管理员用户服务。
func NewAdminUserService(db *gorm.DB) *AdminUserService {
	return &AdminUserService{db: db}
}

// RowError 描述名册中的一行校验失败。
type RowError struct {
	Row    int    `json:"row"`
	Reason string `json:"reason"`
}

// RosterImportResult 是名册导入的幂等统计。
type RosterImportResult struct {
	Total       int `json:"total"`
	Inserted    int `json:"inserted"`
	Updated     int `json:"updated"`
	Unchanged   int `json:"unchanged"`
	SyncedUsers int `json:"synced_users"`
}

// RosterEntryDTO 是名册检索行。
type RosterEntryDTO struct {
	StudentID  string    `json:"student_id"`
	RealName   string    `json:"real_name"`
	Registered bool      `json:"registered"`
	UserID     *int64    `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type rosterRow struct {
	StudentID string
	RealName  string
	Row       int
}

// ImportRoster 解析 CSV/XLSX、幂等写入名册并同步已注册用户真名。
func (s *AdminUserService) ImportRoster(ctx context.Context, filename string, content io.Reader) (*RosterImportResult, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	var rows []rosterRow
	var err error
	switch ext {
	case ".csv":
		rows, err = parseRosterCSV(content)
	case ".xlsx":
		rows, err = parseRosterXLSX(content)
	default:
		return nil, response.New(response.CodeFileFormat, http.StatusBadRequest, "仅支持 .csv 或 .xlsx 名册文件")
	}
	if err != nil {
		return nil, err
	}

	entries, rowErrs := dedupeRoster(rows)
	if len(rowErrs) > 0 {
		return nil, response.New(response.CodeImportRows, http.StatusBadRequest, "名册校验失败").
			WithDetails(map[string]any{"row_errors": rowErrs})
	}

	result := &RosterImportResult{Total: len(entries)}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ids := make([]string, 0, len(entries))
		for _, e := range entries {
			ids = append(ids, e.StudentID)
		}
		var existing []model.CourseRoster
		if err := tx.Where("student_id IN ?", ids).Find(&existing).Error; err != nil {
			return err
		}
		oldNames := make(map[string]string, len(existing))
		for _, r := range existing {
			oldNames[r.StudentID] = r.RealName
		}
		for _, e := range entries {
			oldName, exists := oldNames[e.StudentID]
			switch {
			case !exists:
				result.Inserted++
			case oldName != e.RealName:
				result.Updated++
			default:
				result.Unchanged++
				continue
			}
			if err := tx.Exec(`INSERT INTO course_roster (student_id, real_name) VALUES (?, ?)
				ON CONFLICT (student_id) DO UPDATE SET real_name = EXCLUDED.real_name, updated_at = NOW()`,
				e.StudentID, e.RealName).Error; err != nil {
				return err
			}
		}
		res := tx.Exec(`UPDATE users u SET real_name = r.real_name, updated_at = NOW()
			FROM course_roster r
			WHERE u.student_id = r.student_id AND u.real_name <> r.real_name`)
		if res.Error != nil {
			return res.Error
		}
		result.SyncedUsers = int(res.RowsAffected)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func parseRosterCSV(content io.Reader) ([]rosterRow, error) {
	r := csv.NewReader(content)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, response.BadRequest("CSV 名册为空或格式错误")
	}
	if err := validateHeader(header); err != nil {
		return nil, err
	}
	var rows []rosterRow
	for line := 2; ; line++ {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, response.BadRequest(fmt.Sprintf("CSV 第 %d 行无法解析", line))
		}
		rows = append(rows, rosterRow{StudentID: field(record, 0), RealName: field(record, 1), Row: line})
	}
	return rows, nil
}

func parseRosterXLSX(content io.Reader) ([]rosterRow, error) {
	f, err := excelize.OpenReader(content)
	if err != nil {
		return nil, response.BadRequest("XLSX 文件无法解析")
	}
	defer f.Close()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, response.BadRequest("XLSX 缺少工作表")
	}
	iter, err := f.Rows(sheets[0])
	if err != nil {
		return nil, response.BadRequest("XLSX 第一工作表无法读取")
	}
	defer iter.Close()

	var rows []rosterRow
	line := 0
	for iter.Next() {
		line++
		cols, err := iter.Columns()
		if err != nil {
			return nil, response.BadRequest(fmt.Sprintf("XLSX 第 %d 行无法读取", line))
		}
		if line == 1 {
			if err := validateHeader(cols); err != nil {
				return nil, err
			}
			continue
		}
		rows = append(rows, rosterRow{StudentID: field(cols, 0), RealName: field(cols, 1), Row: line})
	}
	if err := iter.Error(); err != nil {
		return nil, err
	}
	return rows, nil
}

func validateHeader(header []string) error {
	if len(header) < 2 {
		return response.BadRequest("名册表头至少需要学号与姓名两列")
	}
	first, second := normalizeHeader(header[0]), normalizeHeader(header[1])
	firstOK := first == "student_id" || first == "学号"
	secondOK := second == "real_name" || second == "姓名"
	if !firstOK || !secondOK {
		return response.BadRequest("名册表头必须为 student_id/学号 与 real_name/姓名")
	}
	return nil
}

func normalizeHeader(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
}

func field(record []string, idx int) string {
	if idx >= len(record) {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(record[idx]), "\uFEFF")
}

// dedupeRoster 跳过空行、收集缺字段行，并对同号同名去重、同号异名报错。
func dedupeRoster(rows []rosterRow) ([]rosterRow, []RowError) {
	seen := make(map[string]rosterRow)
	var entries []rosterRow
	var rowErrs []RowError
	for _, r := range rows {
		if r.StudentID == "" && r.RealName == "" {
			continue
		}
		if r.StudentID == "" || r.RealName == "" {
			rowErrs = append(rowErrs, RowError{Row: r.Row, Reason: "学号与姓名不能为空"})
			continue
		}
		if reason := validateRosterFieldLengths(r.StudentID, r.RealName); reason != "" {
			rowErrs = append(rowErrs, RowError{Row: r.Row, Reason: reason})
			continue
		}
		prev, exists := seen[r.StudentID]
		if !exists {
			seen[r.StudentID] = r
			entries = append(entries, r)
			continue
		}
		if prev.RealName != r.RealName {
			rowErrs = append(rowErrs, RowError{
				Row:    r.Row,
				Reason: fmt.Sprintf("学号 %s 与第 %d 行姓名冲突", r.StudentID, prev.Row),
			})
		}
	}
	return entries, rowErrs
}

// ListRoster 分页检索名册及其注册状态。
func (s *AdminUserService) ListRoster(ctx context.Context, keyword, registered string, page, pageSize int) (*Page[RosterEntryDTO], error) {
	page, pageSize = normalizePage(page, pageSize)
	base := s.db.WithContext(ctx).Table("course_roster r").
		Joins("LEFT JOIN users u ON u.student_id = r.student_id")
	if kw := strings.TrimSpace(keyword); kw != "" {
		like := "%" + kw + "%"
		base = base.Where("(r.student_id ILIKE ? OR r.real_name ILIKE ?)", like, like)
	}
	switch registered {
	case "yes":
		base = base.Where("u.id IS NOT NULL")
	case "no":
		base = base.Where("u.id IS NULL")
	}

	var total int64
	if err := base.Count(&total).Error; err != nil {
		return nil, err
	}
	var rows []struct {
		StudentID string
		RealName  string
		CreatedAt time.Time
		UserID    *int64
	}
	if err := base.Select("r.student_id, r.real_name, r.created_at, u.id AS user_id").
		Order("r.id ASC").Limit(pageSize).Offset((page - 1) * pageSize).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	items := make([]RosterEntryDTO, 0, len(rows))
	for _, r := range rows {
		items = append(items, RosterEntryDTO{
			StudentID:  r.StudentID,
			RealName:   r.RealName,
			Registered: r.UserID != nil,
			UserID:     r.UserID,
			CreatedAt:  r.CreatedAt,
		})
	}
	return &Page[RosterEntryDTO]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// ListUsers 分页检索用户。
func (s *AdminUserService) ListUsers(ctx context.Context, keyword, role string, page, pageSize int) (*Page[UserSummaryDTO], error) {
	page, pageSize = normalizePage(page, pageSize)
	q := s.db.WithContext(ctx).Model(&model.User{})
	if kw := strings.TrimSpace(keyword); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("(student_id ILIKE ? OR real_name ILIKE ? OR username ILIKE ? OR email ILIKE ?)",
			like, like, like, like)
	}
	if role != "" {
		q = q.Where("role = ?", role)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, err
	}
	var users []model.User
	if err := q.Order("id ASC").Limit(pageSize).Offset((page - 1) * pageSize).Find(&users).Error; err != nil {
		return nil, err
	}
	items := make([]UserSummaryDTO, 0, len(users))
	for i := range users {
		items = append(items, ToUserSummary(&users[i]))
	}
	return &Page[UserSummaryDTO]{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// CreateUserRequest 是管理员手动建号输入。
type CreateUserRequest struct {
	StudentID string `json:"student_id"`
	RealName  string `json:"real_name"`
	Username  string `json:"username"`
	Email     string `json:"email"`
	Password  string `json:"password"`
	Role      string `json:"role"`
}

// CreateUser 手动建号；STUDENT 会在同一事务内同步课程名册。
func (s *AdminUserService) CreateUser(ctx context.Context, req CreateUserRequest) (*model.User, error) {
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
	if !validRole(req.Role) {
		return nil, response.BadRequest("角色必须为 STUDENT、TA 或 ADMIN")
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		return nil, response.BadRequest(err.Error())
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return nil, err
	}

	user := model.User{
		StudentID:    req.StudentID,
		RealName:     req.RealName,
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: &hash,
		AuthSource:   model.AuthSourceLocal,
		Role:         req.Role,
		AuthVersion:  1,
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&user).Error; err != nil {
			if isUniqueViolation(err) {
				return response.StudentIDTaken()
			}
			return err
		}
		if req.Role == model.RoleStudent {
			return tx.Exec(`INSERT INTO course_roster (student_id, real_name) VALUES (?, ?)
				ON CONFLICT (student_id) DO UPDATE SET real_name = EXCLUDED.real_name, updated_at = NOW()`,
				req.StudentID, req.RealName).Error
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// ChangeRole 修改角色并递增 auth_version；串行保护最后一名管理员。
func (s *AdminUserService) ChangeRole(ctx context.Context, uid int64, role string) (*model.User, error) {
	if !validRole(role) {
		return nil, response.BadRequest("角色必须为 STUDENT、TA 或 ADMIN")
	}
	var updated model.User
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('admin_role_mutation'))").Error; err != nil {
			return err
		}
		u, err := lockUserForUpdate(tx, uid)
		if err != nil {
			return err
		}
		if u == nil {
			return response.NotFound("用户不存在")
		}
		if u.Role == model.RoleAdmin && role != model.RoleAdmin {
			var admins int64
			if err := tx.Model(&model.User{}).Where("role = ?", model.RoleAdmin).Count(&admins).Error; err != nil {
				return err
			}
			if admins <= 1 {
				return response.New(response.CodeLastAdmin, http.StatusConflict, "系统至少需保留一名管理员")
			}
		}
		if err := tx.Model(&model.User{}).Where("id = ?", uid).Updates(map[string]any{
			"role":         role,
			"auth_version": gorm.Expr("auth_version + 1"),
		}).Error; err != nil {
			return err
		}
		return tx.First(&updated, uid).Error
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// ResetPassword 由管理员重置密码并递增 auth_version。
func (s *AdminUserService) ResetPassword(ctx context.Context, uid int64, newPassword string) error {
	if err := auth.ValidatePassword(newPassword); err != nil {
		return response.BadRequest(err.Error())
	}
	hash, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}
	res := s.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", uid).Updates(map[string]any{
		"password_hash": hash,
		"auth_version":  gorm.Expr("auth_version + 1"),
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return response.NotFound("用户不存在")
	}
	return nil
}

func validRole(role string) bool {
	return role == model.RoleStudent || role == model.RoleTA || role == model.RoleAdmin
}

func normalizePage(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}
