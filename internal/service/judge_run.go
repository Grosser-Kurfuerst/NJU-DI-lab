package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// JudgeRunResult 是评测入队成功的响应。
type JudgeRunResult struct {
	SubmissionID int64  `json:"submission_id"`
	RunSeq       int    `json:"run_seq"`
	TestStatus   string `json:"test_status"`
}

// JudgeResultDTO 是评测结果视图：不含水印原文、ClickHouse 凭据与规则 SQL。
type JudgeResultDTO struct {
	SubmissionID         int64                   `json:"submission_id"`
	ExperimentID         int64                   `json:"experiment_id"`
	GroupID              int64                   `json:"group_id"`
	UsedEvalMode         string                  `json:"used_eval_mode"`
	TestStatus           string                  `json:"test_status"`
	RunSeq               int                     `json:"run_seq"`
	ValidRunSeq          *int                    `json:"valid_run_seq"`
	LastError            string                  `json:"last_error"`
	AutoScore            float64                 `json:"auto_score"`
	ScoreInheritedFromID *int64                  `json:"score_inherited_from_id"`
	GradedAutoScore      *float64                `json:"graded_auto_score"`
	ValidationResults    []judge.CheckResultItem `json:"validation_results"`
	QueuedAt             *time.Time              `json:"queued_at"`
	StartedAt            *time.Time              `json:"started_at"`
	JudgedAt             *time.Time              `json:"judged_at"`
}

// queueStatuses 是允许入队的终态集合：QUEUED / TESTING 在途时不重复入队。
var queueStatuses = []string{
	model.TestStatusNotTested, model.TestStatusPassed, model.TestStatusPartialPassed,
	model.TestStatusFailed, model.TestStatusSystemError,
}

// RunJudge 在单事务内校验权限、截止时间与规则兼容性，固化快照后把提交置为 QUEUED。
// staff 为真时不校验小组归属与截止时间（TA/ADMIN 可代触发）。
func (s *JudgeService) RunJudge(ctx context.Context, userID int64, staff bool, submissionID int64) (*JudgeRunResult, error) {
	if submissionID <= 0 {
		return nil, response.BadRequest("提交 ID 不合法")
	}
	var runSeq int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var sub model.Submission
		if err := tx.First(&sub, submissionID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.NotFound("提交记录不存在")
			}
			return err
		}
		// 全局锁序：先锁 lab_groups 行，再更新 submissions。
		var group model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, sub.GroupID).Error; err != nil {
			return err
		}
		if !staff && !isGroupMemberTx(tx, sub.GroupID, userID) {
			return response.Forbidden("无权评测其他小组的提交")
		}
		var exp model.Experiment
		if err := tx.First(&exp, sub.ExperimentID).Error; err != nil {
			return err
		}
		if exp.Archived {
			return response.NotFound("实验不存在")
		}
		now := time.Now()
		if !staff {
			// 超期后学生侧统一禁止首次测试与重测；已入队任务照常完成。
			if err := checkDeadline(&exp, now); err != nil {
				return err
			}
		}
		if exp.TestUnitID == nil {
			return response.BadRequest("该实验未配置自动评测规则，无法测试")
		}
		var unit model.TestUnit
		if err := tx.First(&unit, *exp.TestUnitID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.BadRequest("实验绑定的评测规则不存在，请联系管理员")
			}
			return err
		}
		if err := checkJudgeCompatibility(&exp, &unit, &sub); err != nil {
			return err
		}
		watermarks := group.ExpectedWatermarks
		if watermarks == nil {
			watermarks = []string{}
		}
		watermarkJSON, err := json.Marshal(watermarks)
		if err != nil {
			return err
		}
		return tx.Raw(`UPDATE submissions
				SET test_status = ?, run_seq = run_seq + 1,
				    test_unit_id = ?, test_unit_version = ?, watermark_snapshot = ?::jsonb,
				    queued_at = ?, started_at = NULL, judged_at = NULL, last_error = '', updated_at = ?
				WHERE id = ? AND test_status IN ?
				RETURNING run_seq`,
			model.TestStatusQueued, unit.ID, unit.Version, string(watermarkJSON),
			now, now, sub.ID, queueStatuses).Scan(&runSeq).Error
	})
	if err != nil {
		return nil, err
	}
	if runSeq == 0 {
		// 0 行受影响：提交已在队列中或正在评测。
		return nil, response.Conflict(response.CodeJudgeBusy, "该提交正在排队或评测中，请等待本次评测完成")
	}
	if s.waker != nil {
		s.waker.Wake()
	}
	return &JudgeRunResult{SubmissionID: submissionID, RunSeq: runSeq, TestStatus: model.TestStatusQueued}, nil
}

// JudgeResult 返回评测状态与逐项诊断；学生仅可读取本组提交。
func (s *JudgeService) JudgeResult(ctx context.Context, userID int64, staff bool, submissionID int64) (*JudgeResultDTO, error) {
	if submissionID <= 0 {
		return nil, response.BadRequest("提交 ID 不合法")
	}
	var sub model.Submission
	if err := s.db.WithContext(ctx).First(&sub, submissionID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("提交记录不存在")
		}
		return nil, err
	}
	if !staff && !isGroupMemberTx(s.db.WithContext(ctx), sub.GroupID, userID) {
		return nil, response.Forbidden("无权查看其他小组的评测结果")
	}
	results := sub.ValidationResults
	if results == nil {
		results = []judge.CheckResultItem{}
	}
	return &JudgeResultDTO{
		SubmissionID: sub.ID, ExperimentID: sub.ExperimentID, GroupID: sub.GroupID,
		UsedEvalMode: sub.UsedEvalMode, TestStatus: sub.TestStatus,
		RunSeq: sub.RunSeq, ValidRunSeq: sub.ValidRunSeq, LastError: sub.LastError,
		AutoScore: sub.AutoScore, ScoreInheritedFromID: sub.ScoreInheritedFromID,
		GradedAutoScore:   sub.GradedAutoScore,
		ValidationResults: results,
		QueuedAt:          sub.QueuedAt, StartedAt: sub.StartedAt, JudgedAt: sub.JudgedAt,
	}, nil
}

// isGroupMemberTx 判断用户是否为指定小组成员。
func isGroupMemberTx(db *gorm.DB, groupID, userID int64) bool {
	var count int64
	if err := db.Model(&model.LabGroupMember{}).
		Where("group_id = ? AND user_id = ?", groupID, userID).Count(&count).Error; err != nil {
		return false
	}
	return count > 0
}

// checkJudgeCompatibility 复核旧提交与最新规则是否兼容，不兼容时要求按新规则重新提交。
func checkJudgeCompatibility(exp *model.Experiment, unit *model.TestUnit, sub *model.Submission) error {
	reject := func(reason string) error {
		return response.New(response.CodeTestUnitIncompatible, http.StatusBadRequest,
			reason+"，请按最新评测规则重新提交")
	}
	switch exp.EvalMode {
	case model.EvalModeOnline:
		if sub.UsedEvalMode != model.EvalModeOnline {
			return reject("该提交为离线模式，而实验当前仅支持在线评测")
		}
	case model.EvalModeOffline:
		if sub.UsedEvalMode != model.EvalModeOffline {
			return reject("该提交为在线模式，而实验当前仅支持离线评测")
		}
	}
	if unit.WatermarkRule.Score > 0 && sub.WatermarkPath == "" {
		return reject("最新规则要求提交水印文件，但该提交没有水印")
	}
	if sub.UsedEvalMode == model.EvalModeOnline {
		if sub.CHAuthParamsEnc == "" {
			return reject("最新规则要求在线评测，但该提交没有 ClickHouse 凭据")
		}
		return nil
	}
	missing := make([]string, 0, len(unit.OfflineSlotsAndRules.Slots))
	for _, slot := range unit.OfflineSlotsAndRules.Slots {
		if !slot.Required {
			continue
		}
		if _, ok := sub.OfflineFiles[slot.SlotKey]; !ok {
			missing = append(missing, slot.SlotKey)
		}
	}
	if len(missing) > 0 {
		return reject("最新规则新增了必传离线 CSV 槽位：" + strings.Join(missing, "、"))
	}
	return nil
}
