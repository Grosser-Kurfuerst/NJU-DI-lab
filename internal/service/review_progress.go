package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// ProgressMemberDTO 是批阅进度页的组员与个人系数。
type ProgressMemberDTO struct {
	UserID    int64   `json:"user_id"`
	StudentID string  `json:"student_id"`
	RealName  string  `json:"real_name"`
	Weight    float64 `json:"weight"`
	Offset    float64 `json:"offset"`
}

// GroupProgressDTO 是单个小组的提交与批阅进度。
type GroupProgressDTO struct {
	GroupID                  int64                 `json:"group_id"`
	GroupNo                  int                   `json:"group_no"`
	Name                     string                `json:"name"`
	Locked                   bool                  `json:"locked"`
	LatestSubmittedAt        *time.Time            `json:"latest_submitted_at"`
	FinalSubmission          *ReviewSubmissionDTO  `json:"final_submission"`
	BestAutoScore            *float64              `json:"best_auto_score"`
	BestAutoSubmissionID     *int64                `json:"best_auto_submission_id"`
	EffectiveAutoScore       *float64              `json:"effective_auto_score"`
	EffectiveAutoSourceID    *int64                `json:"effective_auto_source_id"`
	PostReviewUpdate         string                `json:"post_review_update"`
	LatestReportSubmissionID *int64                `json:"latest_report_submission_id"`
	SubmissionCount          int                   `json:"submission_count"`
	ReviewStatus             string                `json:"review_status"`
	Members                  []ProgressMemberDTO   `json:"members"`
	Submissions              []ReviewSubmissionDTO `json:"submissions"`
}

// 批阅后更新类型常量，按助教关注优先级 REPORT > CODE > EVAL_ONLY > NONE。
const (
	PostReviewUpdateNone     = "NONE"
	PostReviewUpdateReport   = "REPORT"
	PostReviewUpdateCode     = "CODE"
	PostReviewUpdateEvalOnly = "EVAL_ONLY"
)

// ExperimentProgressDTO 是全量小组进度总览。
type ExperimentProgressDTO struct {
	ExperimentID   int64              `json:"experiment_id"`
	Title          string             `json:"title"`
	EvalMode       string             `json:"eval_mode"`
	PureManual     bool               `json:"pure_manual"`
	AutoMaxScore   float64            `json:"auto_max_score"`
	ManualMaxScore float64            `json:"manual_max_score"`
	ScoreCap       *float64           `json:"score_cap"`
	Deadline       *time.Time         `json:"deadline"`
	Groups         []GroupProgressDTO `json:"groups"`
}

// Progress 以 lab_groups 为左表返回全量小组进度，支持状态筛选与学号/姓名关键词。
func (s *ReviewService) Progress(ctx context.Context, experimentID int64, status, keyword string) (*ExperimentProgressDTO, error) {
	filter := status
	if filter == "" {
		filter = ProgressFilterAll
	}
	switch filter {
	case ProgressFilterAll, ProgressFilterNotSubmitted, ProgressFilterPendingReview, ProgressFilterReviewed:
	default:
		return nil, response.BadRequest("status 只支持 all/not_submitted/pending_review/reviewed")
	}
	var exp model.Experiment
	if err := s.db.WithContext(ctx).First(&exp, experimentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("实验不存在")
		}
		return nil, err
	}
	var groups []model.LabGroup
	if err := s.db.WithContext(ctx).Order("group_no ASC").Find(&groups).Error; err != nil {
		return nil, err
	}
	var members []model.LabGroupMember
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&members).Error; err != nil {
		return nil, err
	}
	var users []model.User
	if err := s.db.WithContext(ctx).Select("id", "student_id", "real_name").Find(&users).Error; err != nil {
		return nil, err
	}
	userByID := make(map[int64]model.User, len(users))
	for i := range users {
		userByID[users[i].ID] = users[i]
	}
	var submissions []model.Submission
	if err := s.db.WithContext(ctx).Where("experiment_id = ?", experimentID).
		Order("id DESC").Find(&submissions).Error; err != nil {
		return nil, err
	}
	byGroup := make(map[int64][]model.Submission, len(groups))
	for i := range submissions {
		sub := submissions[i]
		byGroup[sub.GroupID] = append(byGroup[sub.GroupID], sub)
	}
	// 成员先按小组归拢，避免每个小组都遍历全班成员。
	membersByGroup := make(map[int64][]model.LabGroupMember, len(groups))
	for i := range members {
		member := members[i]
		membersByGroup[member.GroupID] = append(membersByGroup[member.GroupID], member)
	}

	out := &ExperimentProgressDTO{
		ExperimentID: exp.ID, Title: exp.Title, EvalMode: exp.EvalMode,
		PureManual: isPureManualExperiment(&exp), AutoMaxScore: exp.AutoMaxScore,
		ManualMaxScore: exp.ManualMaxScore, ScoreCap: exp.ScoreCap, Deadline: exp.Deadline,
		Groups: make([]GroupProgressDTO, 0, len(groups)),
	}
	for i := range groups {
		group := &groups[i]
		progress, err := buildGroupProgress(group, byGroup[group.ID], membersByGroup[group.ID], userByID, &exp)
		if err != nil {
			return nil, err
		}
		if !matchesProgressFilter(&progress, filter) || !matchesProgressKeyword(&progress, keyword) {
			continue
		}
		out.Groups = append(out.Groups, progress)
	}
	return out, nil
}

// buildGroupProgress 汇总单个小组的提交历史、正式版、生效客观分与成员系数（members 已按小组归拢）。
// 已批阅正式版缺少固化字段时直接返回错误暴露损坏数据，不静默降级。
func buildGroupProgress(group *model.LabGroup, submissions []model.Submission,
	members []model.LabGroupMember, userByID map[int64]model.User, exp *model.Experiment) (GroupProgressDTO, error) {
	progress := GroupProgressDTO{
		GroupID: group.ID, GroupNo: group.GroupNo, Name: group.Name, Locked: group.Locked,
		SubmissionCount: len(submissions), ReviewStatus: ReviewStatusNotSubmitted,
		Members: make([]ProgressMemberDTO, 0), Submissions: make([]ReviewSubmissionDTO, 0, len(submissions)),
	}
	pureManual := isPureManualExperiment(exp)
	var final *model.Submission
	for i := range submissions {
		sub := &submissions[i]
		if progress.LatestSubmittedAt == nil || sub.CreatedAt.After(*progress.LatestSubmittedAt) {
			created := sub.CreatedAt
			progress.LatestSubmittedAt = &created
		}
		if sub.IsFinal {
			final = sub
		}
		progress.Submissions = append(progress.Submissions,
			toReviewSubmissionDTO(sub, userByID[sub.SubmitterID].RealName))
	}
	if final != nil {
		dto := toReviewSubmissionDTO(final, userByID[final.SubmitterID].RealName)
		progress.FinalSubmission = &dto
		if final.ReviewedAt != nil {
			progress.ReviewStatus = ReviewStatusReviewed
		} else {
			progress.ReviewStatus = ReviewStatusPendingReview
		}
	}
	progress.PostReviewUpdate, progress.LatestReportSubmissionID = computePostReviewUpdate(final, submissions)
	// 纯人工实验不参与组内历史客观分取最大。
	var best *objectiveScore
	if !pureManual {
		best = pickBestObjective(submissions, exp.Deadline)
		if best != nil {
			score, id := best.Score, best.SubmissionID
			progress.BestAutoScore = &score
			progress.BestAutoSubmissionID = &id
		}
	}
	if final != nil {
		var effective *objectiveScore
		if final.ReviewedAt != nil {
			obj, err := effectiveObjectiveScore(final, best, pureManual)
			if err != nil {
				return GroupProgressDTO{}, err
			}
			effective = &obj
		} else {
			effective = unreviewedObjectiveScore(final, best, pureManual)
		}
		if effective != nil {
			score, id := effective.Score, effective.SubmissionID
			progress.EffectiveAutoScore = &score
			progress.EffectiveAutoSourceID = &id
		}
	}
	for i := range members {
		user := userByID[members[i].UserID]
		member := ProgressMemberDTO{
			UserID: user.ID, StudentID: user.StudentID, RealName: user.RealName, Weight: 1, Offset: 0,
		}
		if final != nil {
			if adjustment, ok := final.MemberAdjustments[fmt.Sprintf("%d", user.ID)]; ok {
				member.Weight = adjustment.Weight
				member.Offset = adjustment.Offset
			}
		}
		progress.Members = append(progress.Members, member)
	}
	return progress, nil
}

// computePostReviewUpdate 按本组最近一次批阅时间判定批阅之后是否又出现新的报告、源码或仅评测材料更新。
// 直接复用已加载的小组全量提交，零额外 SQL；仅统计未批阅且创建时间晚于最近批阅时间的记录。
func computePostReviewUpdate(final *model.Submission, submissions []model.Submission) (string, *int64) {
	if final == nil || final.ReviewedAt == nil {
		return PostReviewUpdateNone, nil
	}
	lastReviewedAt := *final.ReviewedAt
	for i := range submissions {
		reviewedAt := submissions[i].ReviewedAt
		if reviewedAt != nil && reviewedAt.After(lastReviewedAt) {
			lastReviewedAt = *reviewedAt
		}
	}
	kind := PostReviewUpdateNone
	var latestReportID *int64
	for i := range submissions {
		sub := &submissions[i]
		if sub.ReviewedAt != nil || !sub.CreatedAt.After(lastReviewedAt) {
			continue
		}
		if sub.BaseSubmissionID == nil || slices.Contains(sub.ChangedFields, "report") {
			kind = PostReviewUpdateReport
			if latestReportID == nil || sub.ID > *latestReportID {
				id := sub.ID
				latestReportID = &id
			}
			continue
		}
		if slices.Contains(sub.ChangedFields, "code") {
			if kind != PostReviewUpdateReport {
				kind = PostReviewUpdateCode
			}
			continue
		}
		if kind == PostReviewUpdateNone {
			kind = PostReviewUpdateEvalOnly
		}
	}
	if kind != PostReviewUpdateReport {
		return kind, nil
	}
	return kind, latestReportID
}

// matchesProgressFilter 判断小组是否命中批阅状态筛选。
func matchesProgressFilter(progress *GroupProgressDTO, filter string) bool {
	switch filter {
	case ProgressFilterNotSubmitted:
		return progress.ReviewStatus == ReviewStatusNotSubmitted
	case ProgressFilterPendingReview:
		return progress.ReviewStatus == ReviewStatusPendingReview
	case ProgressFilterReviewed:
		return progress.ReviewStatus == ReviewStatusReviewed
	default:
		return true
	}
}

// matchesProgressKeyword 按学号或姓名匹配小组成员（忽略大小写）。
func matchesProgressKeyword(progress *GroupProgressDTO, keyword string) bool {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	if kw == "" {
		return true
	}
	for _, member := range progress.Members {
		if strings.Contains(strings.ToLower(member.StudentID), kw) ||
			strings.Contains(strings.ToLower(member.RealName), kw) {
			return true
		}
	}
	return false
}

// toReviewSubmissionDTO 转换为批阅视图（含成员快照与固化明细）。
func toReviewSubmissionDTO(sub *model.Submission, submitterName string) ReviewSubmissionDTO {
	snapshot := sub.MemberSnapshot
	if snapshot == nil {
		snapshot = []model.MemberSnapshot{}
	}
	adjustments := sub.MemberAdjustments
	if adjustments == nil {
		adjustments = map[string]model.MemberAdjustment{}
	}
	graded := sub.GradedResults
	if graded == nil {
		graded = []judge.CheckResultItem{}
	}
	return ReviewSubmissionDTO{
		SubmissionDTO:     toSubmissionDTO(sub, submitterName),
		MemberSnapshot:    snapshot,
		MemberAdjustments: adjustments,
		GradedResults:     graded,
	}
}
