package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// 成绩导出格式。
const (
	GradeFormatCSV  = "csv"
	GradeFormatXLSX = "xlsx"
)

// 名册基准的学生状态。
const (
	GradeStatusUnregistered = "未注册"
	GradeStatusNoGroup      = "未入组"
	GradeStatusNoSubmission = "未提交"
	GradeStatusNotTested    = "未测试"
	GradeStatusSystemError  = "系统异常"
	GradeStatusPending      = "未批阅"
	GradeStatusReviewed     = "已批阅"
)

// GradeRowDTO 是名册中一名学生的成绩行；未产生的分值一律为 null。
type GradeRowDTO struct {
	StudentID              string   `json:"student_id"`
	RealName               string   `json:"real_name"`
	Status                 string   `json:"status"`
	GroupNo                *int     `json:"group_no"`
	GroupName              string   `json:"group_name"`
	SubmissionID           *int64   `json:"submission_id"`
	AutoScore              *float64 `json:"auto_score"`
	AutoSourceSubmissionID *int64   `json:"auto_source_submission_id"`
	GradedAutoScore        *float64 `json:"graded_auto_score"`
	ManualScore            *float64 `json:"manual_score"`
	BonusScore             *float64 `json:"bonus_score"`
	Weight                 *float64 `json:"weight"`
	Offset                 *float64 `json:"offset"`
	FinalScore             *float64 `json:"final_score"`
	ReviewComment          string   `json:"review_comment"`
}

// GradeExportDTO 是成绩表数据（导出与学生端核对共用）。
type GradeExportDTO struct {
	ExperimentID int64         `json:"experiment_id"`
	Title        string        `json:"title"`
	ScoreCap     *float64      `json:"score_cap"`
	Rows         []GradeRowDTO `json:"rows"`
}

// GradeExportService 以课程名册为基准导出全班成绩。
type GradeExportService struct {
	db *gorm.DB
}

// NewGradeExportService 构造成绩导出服务。
func NewGradeExportService(db *gorm.DB) *GradeExportService { return &GradeExportService{db: db} }

// Rows 在 REPEATABLE READ 只读事务内一次性读取名册与正式版提交，逐人匹配状态与分值。
func (s *GradeExportService) Rows(ctx context.Context, experimentID int64) (*GradeExportDTO, error) {
	var out GradeExportDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var exp model.Experiment
		if err := tx.First(&exp, experimentID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.NotFound("实验不存在")
			}
			return err
		}
		var roster []model.CourseRoster
		if err := tx.Order("student_id ASC").Find(&roster).Error; err != nil {
			return err
		}
		var users []model.User
		if err := tx.Select("id", "student_id", "real_name").Find(&users).Error; err != nil {
			return err
		}
		var members []model.LabGroupMember
		if err := tx.Find(&members).Error; err != nil {
			return err
		}
		var groups []model.LabGroup
		if err := tx.Select("id", "group_no", "name").Find(&groups).Error; err != nil {
			return err
		}
		var finals []model.Submission
		if err := tx.Where("experiment_id = ? AND is_final = TRUE", experimentID).
			Order("id ASC").Find(&finals).Error; err != nil {
			return err
		}
		metas := map[int64]experimentScoringMeta{
			exp.ID: {ScoreCap: exp.ScoreCap, PureManual: isPureManualExperiment(&exp)},
		}
		bestScores, err := bestObjectiveScoresTx(tx, []int64{exp.ID}, metas)
		if err != nil {
			return err
		}
		rows, err := buildGradeRows(&exp, roster, users, members, groups, finals, bestScores)
		if err != nil {
			return err
		}
		out = GradeExportDTO{ExperimentID: exp.ID, Title: exp.Title, ScoreCap: exp.ScoreCap, Rows: rows}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Export 按 format 生成 CSV（含 UTF-8 BOM）或 XLSX 字节流与文件名。
func (s *GradeExportService) Export(ctx context.Context, experimentID int64, format string) ([]byte, string, string, error) {
	data, err := s.Rows(ctx, experimentID)
	if err != nil {
		return nil, "", "", err
	}
	switch format {
	case GradeFormatCSV, "":
		body, err := renderGradeCSV(data)
		if err != nil {
			return nil, "", "", err
		}
		return body, gradeFileName(data.Title, "csv"), "text/csv; charset=utf-8", nil
	case GradeFormatXLSX:
		body, err := renderGradeXLSX(data)
		if err != nil {
			return nil, "", "", err
		}
		return body, gradeFileName(data.Title, "xlsx"),
			"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil
	default:
		return nil, "", "", response.BadRequest("format 只支持 csv 或 xlsx")
	}
}

// buildGradeRows 逐名册条目匹配状态与分值；已批阅一律复用 finalScoreForStudent 折算。
// bestScores 为各小组截止前最高有效客观分候选；已批阅记录损坏或快照学号与用户不一致时显式报错。
func buildGradeRows(exp *model.Experiment, roster []model.CourseRoster, users []model.User,
	members []model.LabGroupMember, groups []model.LabGroup, finals []model.Submission,
	bestScores map[groupExpKey]objectiveScore) ([]GradeRowDTO, error) {
	pureManual := isPureManualExperiment(exp)
	bestForGroup := func(groupID int64) *objectiveScore {
		best, ok := bestScores[groupExpKey{ExperimentID: exp.ID, GroupID: groupID}]
		if !ok {
			return nil
		}
		return &best
	}
	userByStudentID := make(map[string]model.User, len(users))
	userByID := make(map[int64]model.User, len(users))
	for i := range users {
		userByStudentID[users[i].StudentID] = users[i]
		userByID[users[i].ID] = users[i]
	}
	groupByUserID := make(map[int64]int64, len(members))
	for i := range members {
		groupByUserID[members[i].UserID] = members[i].GroupID
	}
	groupByID := make(map[int64]model.LabGroup, len(groups))
	for i := range groups {
		groupByID[groups[i].ID] = groups[i]
	}
	finalByGroup := make(map[int64]*model.Submission, len(finals))
	// ownership 按学号索引当前正式已批阅快照，支持「批后调组 + 裁定保留原组」。
	ownership := make(map[string]*model.Submission, len(finals))
	for i := range finals {
		sub := &finals[i]
		finalByGroup[sub.GroupID] = sub
		if sub.ReviewedAt == nil {
			continue
		}
		for _, member := range sub.MemberSnapshot {
			if previous, dup := ownership[member.StudentID]; dup {
				return nil, duplicateOwnershipConflict(member.StudentID, member.RealName,
					previous, sub, groupByID)
			}
			// 双向校验快照的学号与用户 ID：防止同组两名成员互换 user_id 后仍能命中对方条目。
			if u, ok := userByStudentID[member.StudentID]; ok && u.ID != member.UserID {
				return nil, fmt.Errorf("提交 %d 的成员快照学号与用户 ID 不一致（学生 %s）", sub.ID, member.StudentID)
			}
			if u, ok := userByID[member.UserID]; ok && u.StudentID != member.StudentID {
				return nil, fmt.Errorf("提交 %d 的成员快照学号与用户 ID 不一致（学生 %s）", sub.ID, member.StudentID)
			}
			ownership[member.StudentID] = sub
		}
	}

	rows := make([]GradeRowDTO, 0, len(roster))
	for i := range roster {
		entry := &roster[i]
		row := GradeRowDTO{StudentID: entry.StudentID, RealName: entry.RealName}
		user, registered := userByStudentID[entry.StudentID]
		if !registered {
			row.Status = GradeStatusUnregistered
			rows = append(rows, row)
			continue
		}
		// 成绩归属优先按正式已批阅快照判定：即使学生已被调组或移出小组，
		// 仍保留其有效批阅成绩，且组号/组名必须来自成绩所属提交。
		if reviewed, owned := ownership[entry.StudentID]; owned {
			ownerGroup := groupByID[reviewed.GroupID]
			row.GroupNo = &ownerGroup.GroupNo
			row.GroupName = ownerGroup.Name
			// 最高有效客观分按成绩所属小组（reviewed.GroupID）查询，不取当前所在新组。
			score, obj, err := finalScoreForStudent(reviewed, user.ID, bestForGroup(reviewed.GroupID),
				pureManual, exp.ScoreCap)
			if err != nil {
				return nil, err
			}
			if score == nil || obj == nil {
				return nil, fmt.Errorf("提交 %d 的成员快照学号与用户 ID 不一致（学生 %s）",
					reviewed.ID, entry.StudentID)
			}
			row.Status = GradeStatusReviewed
			row.SubmissionID = &reviewed.ID
			row.AutoScore = &obj.Score
			row.AutoSourceSubmissionID = &obj.SubmissionID
			row.GradedAutoScore = reviewed.GradedAutoScore
			row.ManualScore = reviewed.ManualScore
			bonus := reviewed.BonusScore
			row.BonusScore = &bonus
			row.FinalScore = score
			row.ReviewComment = reviewed.ReviewComment
			for _, member := range reviewed.MemberSnapshot {
				if member.UserID == user.ID {
					weight, offset := member.Weight, member.Offset
					row.Weight, row.Offset = &weight, &offset
					break
				}
			}
			rows = append(rows, row)
			continue
		}
		groupID, inGroup := groupByUserID[user.ID]
		if !inGroup {
			row.Status = GradeStatusNoGroup
			rows = append(rows, row)
			continue
		}
		group := groupByID[groupID]
		row.GroupNo = &group.GroupNo
		row.GroupName = group.Name

		final := finalByGroup[groupID]
		if final == nil {
			row.Status = GradeStatusNoSubmission
			rows = append(rows, row)
			continue
		}
		row.SubmissionID = &final.ID
		switch {
		case pureManual:
			// 纯人工实验永不自动评测：已提交未批阅一律归「未批阅」并输出生效客观分 0。
			row.Status = GradeStatusPending
		case final.ValidRunSeq == nil && final.TestStatus == model.TestStatusSystemError:
			row.Status = GradeStatusSystemError
		case final.ValidRunSeq == nil:
			row.Status = GradeStatusNotTested
		default:
			row.Status = GradeStatusPending
		}
		// 未批阅正式版展示生效客观分与来源（纯人工固定 0；未测为空；其余取自身与组最高较大值）。
		if obj := unreviewedObjectiveScore(final, bestForGroup(groupID), pureManual); obj != nil {
			row.AutoScore = &obj.Score
			row.AutoSourceSubmissionID = &obj.SubmissionID
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// duplicateOwnershipConflict 构造导出前的双归属中断错误（40911）。
func duplicateOwnershipConflict(studentID, realName string, first, second *model.Submission,
	groupByID map[int64]model.LabGroup) error {
	conflicts := []OwnershipConflict{
		{
			StudentID: studentID, RealName: realName,
			PreviousGroupNo: groupByID[first.GroupID].GroupNo, PreviousGroupID: first.GroupID,
			PreviousSubmissionID: first.ID,
		},
		{
			StudentID: studentID, RealName: realName,
			PreviousGroupNo: groupByID[second.GroupID].GroupNo, PreviousGroupID: second.GroupID,
			PreviousSubmissionID: second.ID,
		},
	}
	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].PreviousGroupNo < conflicts[j].PreviousGroupNo })
	return response.Conflict(response.CodeOwnershipDuplicate,
		"同一学生在多个小组存在已批阅成绩归属，请先裁定后再导出").
		WithDetails(map[string]any{"conflicts": conflicts})
}

// gradeHeader 是成绩表列头（CSV 与 XLSX 共用）。
var gradeHeader = []string{
	"学号", "姓名", "状态", "小组号", "小组名", "提交ID",
	"客观分", "客观分来源提交ID", "批阅时客观分",
	"主观分", "加分", "个人权重", "个人加减分", "个人最终成绩", "评语",
}

// gradeRowValues 把成绩行转换为单元格文本（nil 输出空串）。
func gradeRowValues(row *GradeRowDTO) []string {
	return []string{
		row.StudentID, row.RealName, row.Status,
		formatOptionalInt(row.GroupNo), row.GroupName, formatOptionalInt64(row.SubmissionID),
		formatOptionalScore(row.AutoScore), formatOptionalInt64(row.AutoSourceSubmissionID),
		formatOptionalScore(row.GradedAutoScore),
		formatOptionalScore(row.ManualScore), formatOptionalScore(row.BonusScore),
		formatOptionalFloat(row.Weight), formatOptionalFloat(row.Offset),
		formatOptionalScore(row.FinalScore), row.ReviewComment,
	}
}

// renderGradeCSV 生成带 UTF-8 BOM 的 CSV，避免 Windows Excel 中文乱码。
func renderGradeCSV(data *GradeExportDTO) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	writer := csv.NewWriter(&buf)
	if err := writer.Write(gradeHeader); err != nil {
		return nil, err
	}
	for i := range data.Rows {
		if err := writer.Write(gradeRowValues(&data.Rows[i])); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// renderGradeXLSX 生成单表 XLSX，单元格文本与 CSV 完全一致（空值留空）。
func renderGradeXLSX(data *GradeExportDTO) ([]byte, error) {
	file := excelize.NewFile()
	defer func() { _ = file.Close() }()
	sheet := "成绩表"
	if err := file.SetSheetName(file.GetSheetName(0), sheet); err != nil {
		return nil, err
	}
	for i, title := range gradeHeader {
		cell, err := excelize.CoordinatesToCellName(i+1, 1)
		if err != nil {
			return nil, err
		}
		if err := file.SetCellValue(sheet, cell, title); err != nil {
			return nil, err
		}
	}
	for r := range data.Rows {
		values := gradeRowValues(&data.Rows[r])
		for c, value := range values {
			cell, err := excelize.CoordinatesToCellName(c+1, r+2)
			if err != nil {
				return nil, err
			}
			if err := file.SetCellValue(sheet, cell, value); err != nil {
				return nil, err
			}
		}
	}
	buf, err := file.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gradeFileName 生成导出文件名。
func gradeFileName(title, ext string) string {
	return fmt.Sprintf("成绩表-%s.%s", title, ext)
}

// formatOptionalScore 输出两位小数分值，nil 为空串。
func formatOptionalScore(value *float64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatFloat(*value, 'f', 2, 64)
}

// formatOptionalFloat 输出个人系数，nil 为空串。
func formatOptionalFloat(value *float64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatFloat(*value, 'f', -1, 64)
}

// formatOptionalInt 输出整数，nil 为空串。
func formatOptionalInt(value *int) string {
	if value == nil {
		return ""
	}
	return strconv.Itoa(*value)
}

// formatOptionalInt64 输出 64 位整数，nil 为空串。
func formatOptionalInt64(value *int64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatInt(*value, 10)
}
