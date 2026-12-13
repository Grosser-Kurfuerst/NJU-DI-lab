package service

import (
	"errors"
	"fmt"
	"math"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/model"
)

// RecomputeFinalSubmissionTx 在已持小组行锁的事务内选出唯一正式计分版本，返回胜出提交 ID。
// 已手动指定或已批阅的正式版永不被自动覆盖；重测中或重测报错时保留上一次有效评测分。
func RecomputeFinalSubmissionTx(tx *gorm.DB, experimentID, groupID int64) (int64, error) {
	// 一次查询同时完成「是否存在受保护正式版」与「取其 ID」。
	var protected model.Submission
	err := tx.Select("id").
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE AND (final_manual_selected = TRUE OR reviewed_at IS NOT NULL)",
			experimentID, groupID).
		Take(&protected).Error
	if err == nil {
		return protected.ID, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}

	var exp model.Experiment
	if err := tx.Select("id", "deadline").First(&exp, experimentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	beforeDeadline := func(q *gorm.DB) *gorm.DB {
		if exp.Deadline != nil {
			return q.Where("created_at < ?", *exp.Deadline)
		}
		return q
	}

	// 选版只需要提交 ID，避免加载完整 Submission（含 JSONB 明细）。
	var winner model.Submission
	err = beforeDeadline(tx.Select("id").Where("experiment_id = ? AND group_id = ? AND valid_run_seq IS NOT NULL",
		experimentID, groupID)).
		Order("auto_score DESC, valid_judged_at DESC, id DESC").Take(&winner).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = beforeDeadline(tx.Select("id").Where("experiment_id = ? AND group_id = ?", experimentID, groupID)).
			Order("created_at DESC, id DESC").Take(&winner).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := setFinalSubmissionTx(tx, experimentID, groupID, winner.ID); err != nil {
		return 0, err
	}
	return winner.ID, nil
}

// setFinalSubmissionTx 清除旧的正式版并把目标提交置为唯一正式版。
func setFinalSubmissionTx(tx *gorm.DB, experimentID, groupID, winnerID int64) error {
	var current model.Submission
	err := tx.Select("id").Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
		experimentID, groupID).First(&current).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err == nil && current.ID == winnerID {
		return nil
	}
	if err := tx.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", experimentID, groupID).
		Update("is_final", false).Error; err != nil {
		return err
	}
	return tx.Model(&model.Submission{}).Where("id = ?", winnerID).
		Updates(map[string]any{"is_final": true, "updated_at": time.Now()}).Error
}

// finalScoresTx 查询若干实验的已批阅正式版并折算个人最终成绩，返回 experimentID -> 分数。
// 提交事务传入 tx，提交历史传入带 Context 的连接；只读取折算需要的列，避免加载 JSONB 明细。
// 个人成绩归属完全依据 member_snapshot，不按 group_id 限定，保留批阅后调组的正确语义。
func finalScoresTx(db *gorm.DB, experimentIDs []int64, userID int64,
	scoreCaps map[int64]*float64) (map[int64]*float64, error) {
	scores := make(map[int64]*float64, len(experimentIDs))
	if len(experimentIDs) == 0 {
		return scores, nil
	}
	var finals []model.Submission
	if err := db.
		Select("id", "experiment_id", "graded_auto_score", "manual_score", "bonus_score", "member_snapshot", "reviewed_at").
		Where("experiment_id IN ? AND is_final = TRUE AND reviewed_at IS NOT NULL", experimentIDs).
		Order("id ASC").
		Find(&finals).Error; err != nil {
		return nil, err
	}
	for i := range finals {
		sub := &finals[i]
		if _, done := scores[sub.ExperimentID]; done {
			continue
		}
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

// reviewedFinalScoreTx 是单实验场景的薄包装：在提交事务内取该实验的个人最终成绩。
func reviewedFinalScoreTx(tx *gorm.DB, experimentID, userID int64, scoreCap *float64) (*float64, error) {
	scores, err := finalScoresTx(tx, []int64{experimentID}, userID,
		map[int64]*float64{experimentID: scoreCap})
	if err != nil {
		return nil, err
	}
	if score, ok := scores[experimentID]; ok {
		return score, nil
	}
	return nil, nil
}

// finalScoreForStudent 按批阅固化的成员快照折算个人最终成绩，供提交历史与成绩导出复用。
// 未批阅或该学号不在快照中返回 nil；已批阅但缺少固化字段时返回错误，
// 绝不回退实时 auto_score 或默认 0 分（重测不得改变已批阅成绩）。
func finalScoreForStudent(sub *model.Submission, userID int64, scoreCap *float64) (*float64, error) {
	if sub.ReviewedAt == nil {
		return nil, nil
	}
	var member *model.MemberSnapshot
	for i := range sub.MemberSnapshot {
		if sub.MemberSnapshot[i].UserID == userID {
			member = &sub.MemberSnapshot[i]
			break
		}
	}
	if member == nil {
		return nil, nil
	}
	if sub.GradedAutoScore == nil {
		return nil, fmt.Errorf("提交 %d 已批阅但缺少固化客观分 graded_auto_score", sub.ID)
	}
	if sub.ManualScore == nil {
		return nil, fmt.Errorf("提交 %d 已批阅但缺少人工分 manual_score", sub.ID)
	}
	raw := *sub.GradedAutoScore + *sub.ManualScore + sub.BonusScore
	if scoreCap != nil && raw > *scoreCap {
		raw = *scoreCap
	}
	score := math.Round((raw*member.Weight+member.Offset)*100) / 100
	if score < 0 {
		score = 0
	}
	return &score, nil
}
