package service

import (
	"errors"
	"fmt"
	"math"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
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
	if err := tx.Select("id", "deadline", "auto_max_score", "test_unit_id").First(&exp, experimentID).Error; err != nil {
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
	if isPureManualExperiment(&exp) {
		// 纯人工实验不按历史自动评测有效分排序，直接取最近一次提交（已批阅/手动指定版已在上面保护）。
		err = beforeDeadline(tx.Select("id").Where("experiment_id = ? AND group_id = ?", experimentID, groupID)).
			Order("created_at DESC, id DESC").Take(&winner).Error
	} else {
		err = beforeDeadline(tx.Select("id").Where("experiment_id = ? AND group_id = ? AND valid_run_seq IS NOT NULL",
			experimentID, groupID)).
			Order("auto_score DESC, valid_judged_at DESC, id DESC").Take(&winner).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			err = beforeDeadline(tx.Select("id").Where("experiment_id = ? AND group_id = ?", experimentID, groupID)).
				Order("created_at DESC, id DESC").Take(&winner).Error
		}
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

// experimentScoringMeta 是折算成绩所需的实验级只读参数。
type experimentScoringMeta struct {
	ScoreCap   *float64
	PureManual bool
}

// groupExpKey 是「实验 + 小组」组合键。
type groupExpKey struct {
	ExperimentID int64
	GroupID      int64
}

// objectiveScore 是某次客观分及其来源提交 ID（表达组最高候选 best 或最终生效分 effective）。
type objectiveScore struct {
	SubmissionID int64
	Score        float64
}

// bestObjectiveScoresTx 批量查询各小组截止前所有提交中的最高有效客观分及来源。
// 纯人工实验不参与取最高；不加行锁以支持只读事务，必须使用传入的 db/tx。
// 调用方必须用 value, ok 区分有效 0 分与不存在。
func bestObjectiveScoresTx(db *gorm.DB, experimentIDs []int64,
	metas map[int64]experimentScoringMeta) (map[groupExpKey]objectiveScore, error) {
	scores := make(map[groupExpKey]objectiveScore, len(experimentIDs))
	candidates := make([]int64, 0, len(experimentIDs))
	for _, id := range experimentIDs {
		if metas[id].PureManual {
			continue
		}
		candidates = append(candidates, id)
	}
	if len(candidates) == 0 {
		return scores, nil
	}
	// 使用局部扫描结构接收 auto_score，避免列名与 objectiveScore.Score 不匹配。
	var rows []struct {
		ExperimentID int64
		GroupID      int64
		SubmissionID int64
		AutoScore    float64
	}
	if err := db.Table("submissions AS s").
		Select("DISTINCT ON (s.experiment_id, s.group_id) s.experiment_id, s.group_id, s.id AS submission_id, s.auto_score").
		Joins("JOIN experiments e ON e.id = s.experiment_id").
		Where("s.experiment_id IN ? AND s.valid_run_seq IS NOT NULL", candidates).
		Where("(e.deadline IS NULL OR s.created_at < e.deadline)").
		Order("s.experiment_id, s.group_id, s.auto_score DESC, s.valid_judged_at DESC NULLS LAST, s.id DESC").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		row := rows[i]
		scores[groupExpKey{ExperimentID: row.ExperimentID, GroupID: row.GroupID}] = objectiveScore{
			SubmissionID: row.SubmissionID, Score: row.AutoScore,
		}
	}
	return scores, nil
}

// pickBestObjective 在已加载的提交切片中按与 SQL 相同的排序规则选出最高有效客观分：
// 分数优先，其次非空 valid_judged_at 优于空值、较新者胜，最后取较大提交 ID（不引入近似排序）。
func pickBestObjective(submissions []model.Submission, deadline *time.Time) *objectiveScore {
	var best *objectiveScore
	var bestJudged *time.Time
	for i := range submissions {
		sub := &submissions[i]
		if sub.ValidRunSeq == nil {
			continue
		}
		if deadline != nil && !sub.CreatedAt.Before(*deadline) {
			continue
		}
		if best != nil {
			if sub.AutoScore < best.Score {
				continue
			}
			if sub.AutoScore == best.Score {
				// 同分：非空 valid_judged_at 优先，较新优先，仍相同取较大提交 ID。
				if bestJudged != nil && sub.ValidJudgedAt == nil {
					continue
				}
				if bestJudged != nil && sub.ValidJudgedAt != nil {
					if sub.ValidJudgedAt.Before(*bestJudged) {
						continue
					}
					if sub.ValidJudgedAt.Equal(*bestJudged) && sub.ID <= best.SubmissionID {
						continue
					}
				} else if bestJudged == nil && sub.ValidJudgedAt == nil && sub.ID <= best.SubmissionID {
					continue
				}
			}
		}
		best = &objectiveScore{SubmissionID: sub.ID, Score: sub.AutoScore}
		bestJudged = sub.ValidJudgedAt
	}
	return best
}

// effectiveObjectiveScore 计算已批阅正式版的生效客观分与来源：
// 取组最高候选与该版批阅快照 graded_auto_score 的较大值；纯人工实验忽略组最高候选。
func effectiveObjectiveScore(sub *model.Submission, best *objectiveScore, pureManual bool) (objectiveScore, error) {
	if sub.GradedAutoScore == nil {
		return objectiveScore{}, fmt.Errorf("提交 %d 已批阅但缺少固化客观分 graded_auto_score", sub.ID)
	}
	out := objectiveScore{Score: *sub.GradedAutoScore, SubmissionID: sub.ID}
	// 容差仅用于生效分与批阅快照的边界比较：同分保留被批阅提交作为来源，避免无意义的来源漂移。
	if !pureManual && best != nil && best.Score > out.Score+judge.ScoreEpsilon {
		out.Score = best.Score
		out.SubmissionID = best.SubmissionID
	}
	return out, nil
}

// unreviewedObjectiveScore 计算未批阅正式版的展示客观分与来源（进度与导出共用）。
func unreviewedObjectiveScore(final *model.Submission, best *objectiveScore, pureManual bool) *objectiveScore {
	if final == nil {
		return nil
	}
	if pureManual {
		return &objectiveScore{Score: 0, SubmissionID: final.ID}
	}
	if final.ValidRunSeq == nil {
		return nil
	}
	out := objectiveScore{Score: final.AutoScore, SubmissionID: final.ID}
	if best != nil && best.Score > out.Score+judge.ScoreEpsilon {
		out.Score = best.Score
		out.SubmissionID = best.SubmissionID
	}
	return &out
}

// studentGrade 是学生在某实验的已批阅成绩归属：命中快照的提交、折算后的个人分数与生效客观分。
type studentGrade struct {
	Submission *model.Submission
	Score      *float64
	Objective  objectiveScore
}

// reviewedGradesTx 按 member_snapshot 查找若干实验中归属该学生的已批阅正式版并折算个人成绩。
// 个人成绩归属完全依据快照，不按当前 group_id 限定，保留批阅后调组/移出小组的正确语义。
// 生效客观分取「已批阅正式版所属小组截止前各版最高有效客观分」与「该版批阅时客观分」较大值。
// 提交事务传入 tx，查询入口传入只读事务；只读折算需要的列，避免加载 JSONB 明细。
func reviewedGradesTx(db *gorm.DB, experimentIDs []int64, userID int64,
	metas map[int64]experimentScoringMeta) (map[int64]studentGrade, error) {
	grades := make(map[int64]studentGrade, len(experimentIDs))
	if len(experimentIDs) == 0 {
		return grades, nil
	}
	var finals []model.Submission
	if err := db.
		Select("id", "experiment_id", "group_id", "graded_auto_score", "manual_score", "bonus_score",
			"member_snapshot", "review_comment", "reviewed_at").
		Where("experiment_id IN ? AND is_final = TRUE AND reviewed_at IS NOT NULL", experimentIDs).
		Order("id ASC").
		Find(&finals).Error; err != nil {
		return nil, err
	}
	if len(finals) == 0 {
		return grades, nil
	}
	// 仅收集命中该学生快照且非纯人工的实验，避免为无关组或纯人工实验查询最高客观分。
	bestIDs := make([]int64, 0, len(finals))
	seenBest := make(map[int64]bool, len(finals))
	for i := range finals {
		sub := &finals[i]
		if seenBest[sub.ExperimentID] || metas[sub.ExperimentID].PureManual {
			continue
		}
		matched := false
		for j := range sub.MemberSnapshot {
			if sub.MemberSnapshot[j].UserID == userID {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		seenBest[sub.ExperimentID] = true
		bestIDs = append(bestIDs, sub.ExperimentID)
	}
	bestScores, err := bestObjectiveScoresTx(db, bestIDs, metas)
	if err != nil {
		return nil, err
	}
	for i := range finals {
		sub := &finals[i]
		if _, done := grades[sub.ExperimentID]; done {
			continue
		}
		var bestPtr *objectiveScore
		if best, ok := bestScores[groupExpKey{ExperimentID: sub.ExperimentID, GroupID: sub.GroupID}]; ok {
			bestPtr = &best
		}
		score, obj, err := finalScoreForStudent(sub, userID, bestPtr, metas[sub.ExperimentID].PureManual,
			metas[sub.ExperimentID].ScoreCap)
		if err != nil {
			return nil, err
		}
		if score != nil && obj != nil {
			grades[sub.ExperimentID] = studentGrade{Submission: sub, Score: score, Objective: *obj}
		}
	}
	return grades, nil
}

// finalScoresTx 是 reviewedGradesTx 的分数视图，供提交响应与提交历史复用。
func finalScoresTx(db *gorm.DB, experimentIDs []int64, userID int64,
	metas map[int64]experimentScoringMeta) (map[int64]*float64, error) {
	grades, err := reviewedGradesTx(db, experimentIDs, userID, metas)
	if err != nil {
		return nil, err
	}
	scores := make(map[int64]*float64, len(grades))
	for experimentID, grade := range grades {
		scores[experimentID] = grade.Score
	}
	return scores, nil
}

// reviewedFinalScoreTx 是单实验场景的薄包装：在提交事务内取该实验的个人最终成绩。
func reviewedFinalScoreTx(tx *gorm.DB, experimentID, userID int64,
	meta experimentScoringMeta) (*float64, error) {
	scores, err := finalScoresTx(tx, []int64{experimentID}, userID,
		map[int64]experimentScoringMeta{experimentID: meta})
	if err != nil {
		return nil, err
	}
	if score, ok := scores[experimentID]; ok {
		return score, nil
	}
	return nil, nil
}

// finalScoreForStudent 按批阅固化的成员快照折算个人最终成绩，供提交历史与成绩导出复用。
// 未批阅或该学号不在快照中返回 nil, nil, nil；已批阅但缺少固化字段时返回错误，
// 绝不回退实时 auto_score 或默认 0 分。生效客观分由 effectiveObjectiveScore 统一判定。
func finalScoreForStudent(sub *model.Submission, userID int64,
	best *objectiveScore, pureManual bool, scoreCap *float64) (*float64, *objectiveScore, error) {
	if sub.ReviewedAt == nil {
		return nil, nil, nil
	}
	var member *model.MemberSnapshot
	for i := range sub.MemberSnapshot {
		if sub.MemberSnapshot[i].UserID == userID {
			member = &sub.MemberSnapshot[i]
			break
		}
	}
	if member == nil {
		return nil, nil, nil
	}
	obj, err := effectiveObjectiveScore(sub, best, pureManual)
	if err != nil {
		return nil, nil, err
	}
	if sub.ManualScore == nil {
		return nil, nil, fmt.Errorf("提交 %d 已批阅但缺少人工分 manual_score", sub.ID)
	}
	raw := obj.Score + *sub.ManualScore + sub.BonusScore
	if scoreCap != nil && raw > *scoreCap {
		raw = *scoreCap
	}
	score := math.Round((raw*member.Weight+member.Offset)*100) / 100
	if score < 0 {
		score = 0
	}
	return &score, &obj, nil
}
