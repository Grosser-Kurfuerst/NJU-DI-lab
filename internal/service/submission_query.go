package service

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// SubmissionDTO 是提交记录视图，永不含 ClickHouse 凭据密文。
type SubmissionDTO struct {
	ID                  int64                        `json:"id"`
	ExperimentID        int64                        `json:"experiment_id"`
	GroupID             int64                        `json:"group_id"`
	SubmitterID         int64                        `json:"submitter_id"`
	SubmitterName       string                       `json:"submitter_name"`
	UsedEvalMode        string                       `json:"used_eval_mode"`
	IsFinal             bool                         `json:"is_final"`
	FinalManualSelected bool                         `json:"final_manual_selected"`
	ReportFilename      string                       `json:"report_filename"`
	CodeFilename        string                       `json:"code_filename"`
	HasWatermark        bool                         `json:"has_watermark"`
	OfflineFiles        map[string]model.OfflineFile `json:"offline_files"`
	TestStatus          string                       `json:"test_status"`
	RunSeq              int                          `json:"run_seq"`
	ValidRunSeq         *int                         `json:"valid_run_seq"`
	LastError           string                       `json:"last_error"`
	AutoScore           float64                      `json:"auto_score"`
	GradedAutoScore     *float64                     `json:"graded_auto_score"`
	GradedRunSeq        *int                         `json:"graded_run_seq"`
	ValidationResults   []judge.CheckResultItem      `json:"validation_results"`
	ManualScore         *float64                     `json:"manual_score"`
	BonusScore          float64                      `json:"bonus_score"`
	ReviewComment       string                       `json:"review_comment"`
	ReviewedAt          *time.Time                   `json:"reviewed_at"`
	MyFinalScore        *float64                     `json:"my_final_score"`
	CreatedAt           time.Time                    `json:"created_at"`
}

// GroupSubmissions 返回本组提交历史（可按实验过滤），并附带当前学生的折算最终成绩。
func (s *SubmissionService) GroupSubmissions(ctx context.Context, userID int64, experimentID *int64) ([]SubmissionDTO, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []SubmissionDTO{}, nil
	}
	if err != nil {
		return nil, err
	}
	q := s.db.WithContext(ctx).Model(&model.Submission{}).Where("group_id = ?", member.GroupID)
	if experimentID != nil {
		q = q.Where("experiment_id = ?", *experimentID)
	}
	var submissions []model.Submission
	if err := q.Order("id DESC").Find(&submissions).Error; err != nil {
		return nil, err
	}
	scoreCaps, err := s.scoreCaps(ctx, submissions)
	if err != nil {
		return nil, err
	}
	names, err := s.submitterNames(ctx, submissions)
	if err != nil {
		return nil, err
	}
	// 个人最终成绩统一按该实验当前正式且已批阅版本折算，与成绩导出保持同一口径。
	finalScores, err := s.finalScores(ctx, submissions, userID, scoreCaps)
	if err != nil {
		return nil, err
	}
	items := make([]SubmissionDTO, 0, len(submissions))
	for i := range submissions {
		sub := &submissions[i]
		dto := toSubmissionDTO(sub, names[sub.SubmitterID])
		if score, ok := finalScores[sub.ExperimentID]; ok {
			dto.MyFinalScore = score
		}
		items = append(items, dto)
	}
	return items, nil
}

// SubmissionFile 返回受控下载路径：仅本组成员或 TA/ADMIN 可读取。
func (s *SubmissionService) SubmissionFile(ctx context.Context, userID int64, staff bool, submissionID int64, kind string) (string, string, error) {
	var sub model.Submission
	err := s.db.WithContext(ctx).First(&sub, submissionID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", response.NotFound("提交记录不存在")
	}
	if err != nil {
		return "", "", err
	}
	if !staff {
		var count int64
		err := s.db.WithContext(ctx).Model(&model.LabGroupMember{}).
			Where("group_id = ? AND user_id = ?", sub.GroupID, userID).Count(&count).Error
		if err != nil {
			return "", "", err
		}
		if count == 0 {
			return "", "", response.Forbidden("无权访问其他小组的提交")
		}
	}
	switch kind {
	case "report":
		if sub.ReportPath == "" {
			return "", "", response.NotFound("该提交没有实验报告")
		}
		return sub.ReportPath, sub.ReportFilename, nil
	case "code":
		if sub.CodePath == "" {
			return "", "", response.NotFound("该提交没有源码包")
		}
		return sub.CodePath, sub.CodeFilename, nil
	default:
		return "", "", response.BadRequest("不支持的文件类型")
	}
}

// finalScores 按实验取当前正式且已批阅版本，折算该学生的个人最终成绩。
// 与成绩导出复用同一 finalScoreForStudent 口径；未批阅的实验不出现在结果中。
func (s *SubmissionService) finalScores(ctx context.Context, submissions []model.Submission,
	userID int64, scoreCaps map[int64]*float64) (map[int64]*float64, error) {
	scores := make(map[int64]*float64, len(submissions))
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].ExperimentID] {
			seen[submissions[i].ExperimentID] = true
			ids = append(ids, submissions[i].ExperimentID)
		}
	}
	if len(ids) == 0 {
		return scores, nil
	}
	var finals []model.Submission
	if err := s.db.WithContext(ctx).
		Where("experiment_id IN ? AND is_final = TRUE AND reviewed_at IS NOT NULL", ids).
		Find(&finals).Error; err != nil {
		return nil, err
	}
	for i := range finals {
		sub := &finals[i]
		score, err := finalScoreForStudent(sub, userID, scoreCaps[sub.ExperimentID])
		if err != nil {
			return nil, err
		}
		if score != nil {
			scores[sub.ExperimentID] = score
		}
	}
	return scores, nil
}

func (s *SubmissionService) submitterNames(ctx context.Context, submissions []model.Submission) (map[int64]string, error) {
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].SubmitterID] {
			seen[submissions[i].SubmitterID] = true
			ids = append(ids, submissions[i].SubmitterID)
		}
	}
	if len(ids) == 0 {
		return map[int64]string{}, nil
	}
	var users []model.User
	if err := s.db.WithContext(ctx).Select("id, real_name").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(users))
	for i := range users {
		names[users[i].ID] = users[i].RealName
	}
	return names, nil
}

func (s *SubmissionService) scoreCaps(ctx context.Context, submissions []model.Submission) (map[int64]*float64, error) {
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].ExperimentID] {
			seen[submissions[i].ExperimentID] = true
			ids = append(ids, submissions[i].ExperimentID)
		}
	}
	if len(ids) == 0 {
		return map[int64]*float64{}, nil
	}
	var experiments []model.Experiment
	if err := s.db.WithContext(ctx).Select("id, score_cap").Where("id IN ?", ids).Find(&experiments).Error; err != nil {
		return nil, err
	}
	caps := make(map[int64]*float64, len(experiments))
	for i := range experiments {
		caps[experiments[i].ID] = experiments[i].ScoreCap
	}
	return caps, nil
}

// toSubmissionDTO 转换为视图（个人最终成绩由 finalScores 统一折算）。
func toSubmissionDTO(sub *model.Submission, submitterName string) SubmissionDTO {
	results := sub.ValidationResults
	if results == nil {
		results = []judge.CheckResultItem{}
	}
	offlineFiles := sub.OfflineFiles
	if offlineFiles == nil {
		offlineFiles = map[string]model.OfflineFile{}
	}
	return SubmissionDTO{
		ID: sub.ID, ExperimentID: sub.ExperimentID, GroupID: sub.GroupID,
		SubmitterID: sub.SubmitterID, SubmitterName: submitterName,
		UsedEvalMode: sub.UsedEvalMode, IsFinal: sub.IsFinal,
		FinalManualSelected: sub.FinalManualSelected,
		ReportFilename:      sub.ReportFilename, CodeFilename: sub.CodeFilename,
		HasWatermark: sub.WatermarkPath != "", OfflineFiles: offlineFiles,
		TestStatus: sub.TestStatus, RunSeq: sub.RunSeq, ValidRunSeq: sub.ValidRunSeq,
		LastError: sub.LastError, AutoScore: sub.AutoScore,
		GradedAutoScore: sub.GradedAutoScore, GradedRunSeq: sub.GradedRunSeq,
		ValidationResults: results,
		ManualScore:       sub.ManualScore, BonusScore: sub.BonusScore,
		ReviewComment: sub.ReviewComment, ReviewedAt: sub.ReviewedAt,
		CreatedAt: sub.CreatedAt,
	}
}
