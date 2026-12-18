package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// 批阅进度筛选值。
const (
	ProgressFilterAll           = "all"
	ProgressFilterNotSubmitted  = "not_submitted"
	ProgressFilterPendingReview = "pending_review"
	ProgressFilterReviewed      = "reviewed"
)

// 小组批阅状态。
const (
	ReviewStatusNotSubmitted  = "NOT_SUBMITTED"
	ReviewStatusPendingReview = "PENDING_REVIEW"
	ReviewStatusReviewed      = "REVIEWED"
)

// ReviewInput 是保存评分请求体。
// 序号与两项分值用指针区分「字段缺失/null」与「合法 0 值」，避免不完整请求覆盖既有成绩。
type ReviewInput struct {
	ExpectedRunSeq      *int                              `json:"expected_run_seq"`
	ManualScore         *float64                          `json:"manual_score"`
	BonusScore          *float64                          `json:"bonus_score"`
	ReviewComment       string                            `json:"review_comment"`
	MemberAdjustments   map[string]model.MemberAdjustment `json:"member_adjustments"`
	ConflictResolutions []ConflictResolution              `json:"conflict_resolutions"`
}

// validateRequired 校验必填字段存在且序号非负（缺失与 null 一律拒绝）。
func (in ReviewInput) validateRequired() error {
	if in.ExpectedRunSeq == nil {
		return response.BadRequest("缺少 expected_run_seq")
	}
	if *in.ExpectedRunSeq < 0 {
		return response.BadRequest("expected_run_seq 不能为负数")
	}
	if in.ManualScore == nil {
		return response.BadRequest("缺少 manual_score")
	}
	if in.BonusScore == nil {
		return response.BadRequest("缺少 bonus_score")
	}
	return nil
}

// ReviewSubmissionDTO 是批阅视角的提交视图：额外带成员快照、系数微调与固化明细。
type ReviewSubmissionDTO struct {
	SubmissionDTO
	MemberSnapshot    []model.MemberSnapshot            `json:"member_snapshot"`
	MemberAdjustments map[string]model.MemberAdjustment `json:"member_adjustments"`
	GradedResults     []judge.CheckResultItem           `json:"graded_results_snapshot"`
}

// ReviewService 负责批阅进度、手动切版与保存评分（含跨组归属冲突裁定）。
type ReviewService struct {
	db *gorm.DB
}

// NewReviewService 构造批阅服务。
func NewReviewService(db *gorm.DB) *ReviewService { return &ReviewService{db: db} }

// SetFinal 手动指定正式计分版；切回已批阅历史版时复用同一套跨组归属冲突校验与裁定。
func (s *ReviewService) SetFinal(ctx context.Context, submissionID int64, resolutions []ConflictResolution) (*ReviewSubmissionDTO, error) {
	var updated model.Submission
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		sub, _, err := lockReviewTargetTx(tx, submissionID)
		if err != nil {
			return err
		}
		now := time.Now()
		patch := &model.Submission{FinalManualSelected: true, UpdatedAt: now}
		fields := []string{"final_manual_selected", "updated_at"}
		if sub.ReviewedAt != nil {
			// 切回已批阅历史版同样要裁定归属：保留原组时本版快照须排除该学号。
			kept, err := resolveOwnershipTx(tx, sub.ExperimentID, sub.GroupID,
				sub.MemberSnapshot, resolutions)
			if err != nil {
				return err
			}
			patch.MemberSnapshot = kept
			fields = append(fields, "member_snapshot")
		}
		if err := setFinalSubmissionTx(tx, sub.ExperimentID, sub.GroupID, sub.ID); err != nil {
			return err
		}
		if err := tx.Model(&model.Submission{}).Where("id = ?", sub.ID).
			Select(fields).Updates(patch).Error; err != nil {
			return err
		}
		return tx.First(&updated, sub.ID).Error
	})
	if err != nil {
		return nil, err
	}
	name, err := s.submitterName(ctx, updated.SubmitterID)
	if err != nil {
		return nil, err
	}
	dto := toReviewSubmissionDTO(&updated, name)
	return &dto, nil
}

// Review 保存评分并固化为唯一正式版；跨组归属冲突必须显式裁定后才允许保存。
func (s *ReviewService) Review(ctx context.Context, reviewerID, submissionID int64, in ReviewInput) (*ReviewSubmissionDTO, error) {
	// 必填校验在开启事务前完成：不完整请求绝不触碰既有评分与正式版。
	if err := in.validateRequired(); err != nil {
		return nil, err
	}
	var updated model.Submission
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		sub, exp, err := lockReviewTargetTx(tx, submissionID)
		if err != nil {
			return err
		}
		if err := checkReviewableState(sub, exp, *in.ExpectedRunSeq); err != nil {
			return err
		}
		if err := checkReviewScores(exp, in); err != nil {
			return err
		}
		members, err := currentMemberSnapshotTx(tx, sub.GroupID, in.MemberAdjustments)
		if err != nil {
			return err
		}
		members, err = resolveOwnershipTx(tx, sub.ExperimentID, sub.GroupID, members, in.ConflictResolutions)
		if err != nil {
			return err
		}
		gradedAuto, gradedRunSeq := gradedObjective(sub, exp)
		// 纯人工实验不把历史自动评测明细固化为本次人工评分明细。
		gradedResults := sub.ValidationResults
		if isPureManualExperiment(exp) {
			gradedResults = []judge.CheckResultItem{}
		}
		now := time.Now()
		if err := setFinalSubmissionTx(tx, sub.ExperimentID, sub.GroupID, sub.ID); err != nil {
			return err
		}
		patch := &model.Submission{
			FinalManualSelected: true,
			GradedAutoScore:     &gradedAuto,
			GradedRunSeq:        &gradedRunSeq,
			GradedResults:       gradedResults,
			MemberSnapshot:      members,
			MemberAdjustments:   in.MemberAdjustments,
			ManualScore:         in.ManualScore,
			BonusScore:          *in.BonusScore,
			ReviewComment:       in.ReviewComment,
			ReviewerID:          &reviewerID,
			ReviewedAt:          &now,
			UpdatedAt:           now,
		}
		if patch.MemberAdjustments == nil {
			patch.MemberAdjustments = map[string]model.MemberAdjustment{}
		}
		if err := tx.Model(&model.Submission{}).Where("id = ?", sub.ID).
			Select("final_manual_selected", "graded_auto_score", "graded_run_seq", "graded_results_snapshot",
				"member_snapshot", "member_adjustments", "manual_score", "bonus_score", "review_comment",
				"reviewer_id", "reviewed_at", "updated_at").
			Updates(patch).Error; err != nil {
			return err
		}
		return tx.First(&updated, sub.ID).Error
	})
	if err != nil {
		return nil, err
	}
	name, err := s.submitterName(ctx, updated.SubmitterID)
	if err != nil {
		return nil, err
	}
	dto := toReviewSubmissionDTO(&updated, name)
	return &dto, nil
}

// submitterName 读取提交人姓名。
func (s *ReviewService) submitterName(ctx context.Context, userID int64) (string, error) {
	var user model.User
	if err := s.db.WithContext(ctx).Select("id", "real_name").First(&user, userID).Error; err != nil {
		return "", err
	}
	return user.RealName, nil
}

// lockReviewTargetTx 按全局锁序取实验级批阅咨询锁 → 小组行锁 → 提交行锁。
func lockReviewTargetTx(tx *gorm.DB, submissionID int64) (*model.Submission, *model.Experiment, error) {
	var head model.Submission
	if err := tx.Select("id", "experiment_id", "group_id").First(&head, submissionID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, response.NotFound("提交记录不存在")
		}
		return nil, nil, err
	}
	if err := lockExperimentReviewTx(tx, head.ExperimentID); err != nil {
		return nil, nil, err
	}
	var group model.LabGroup
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, head.GroupID).Error; err != nil {
		return nil, nil, err
	}
	var sub model.Submission
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&sub, submissionID).Error; err != nil {
		return nil, nil, err
	}
	var exp model.Experiment
	if err := tx.First(&exp, sub.ExperimentID).Error; err != nil {
		return nil, nil, err
	}
	return &sub, &exp, nil
}

// lockExperimentReviewTx 获取实验级批阅咨询锁（事务结束自动释放）。
func lockExperimentReviewTx(tx *gorm.DB, experimentID int64) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))",
		fmt.Sprintf("exp_review_%d", experimentID)).Error
}

// isPureManualExperiment 判断实验是否为纯人工批阅实验。
func isPureManualExperiment(exp *model.Experiment) bool {
	return exp.AutoMaxScore == 0 && exp.TestUnitID == nil
}

// checkReviewableState 校验序号、可批终态与有效成绩，拒绝把未测或系统故障固化为 0 分。
func checkReviewableState(sub *model.Submission, exp *model.Experiment, expectedRunSeq int) error {
	stale := response.Conflict(response.CodeReviewStale, "提交版本已更新，请刷新后核对最新成绩")
	if sub.RunSeq != expectedRunSeq {
		return stale
	}
	if sub.TestStatus == model.TestStatusQueued || sub.TestStatus == model.TestStatusTesting {
		return response.Conflict(response.CodeReviewStale, "该提交正在排队或评测中，请等待本次评测完成")
	}
	if isPureManualExperiment(exp) {
		return nil
	}
	if sub.ValidRunSeq == nil {
		return response.Conflict(response.CodeReviewStale, "该提交尚无有效评测成绩，无法批阅")
	}
	return nil
}

// checkReviewScores 校验主观分、加分与个人系数范围。
func checkReviewScores(exp *model.Experiment, in ReviewInput) error {
	if *in.ManualScore < 0 || *in.ManualScore > exp.ManualMaxScore {
		return response.BadRequest(fmt.Sprintf("主观分必须在 0 ~ %.2f 之间", exp.ManualMaxScore))
	}
	if *in.BonusScore < 0 || *in.BonusScore > 9999.99 {
		return response.BadRequest("加分必须在 0 ~ 9999.99 之间")
	}
	for _, adjustment := range in.MemberAdjustments {
		if adjustment.Weight < 0 || adjustment.Weight > 2 {
			return response.BadRequest("个人权重系数必须在 0 ~ 2 之间")
		}
		if adjustment.Offset < -100 || adjustment.Offset > 100 {
			return response.BadRequest("个人加减分必须在 -100 ~ 100 之间")
		}
	}
	return nil
}

// gradedObjective 返回应固化的客观分与对应有效评测序号。
func gradedObjective(sub *model.Submission, exp *model.Experiment) (float64, int) {
	if isPureManualExperiment(exp) {
		return 0, 0
	}
	return sub.AutoScore, *sub.ValidRunSeq
}
