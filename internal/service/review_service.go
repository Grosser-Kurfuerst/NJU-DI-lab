package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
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

// ConflictResolution 是助教对同一学号跨组归属的显式裁定。
type ConflictResolution struct {
	StudentID    string `json:"student_id"`
	OwnerGroupID int64  `json:"owner_group_id"`
}

// OwnershipConflict 是未裁定的跨组成绩归属冲突明细。
type OwnershipConflict struct {
	StudentID            string `json:"student_id"`
	RealName             string `json:"real_name"`
	PreviousGroupNo      int    `json:"previous_group_no"`
	PreviousGroupID      int64  `json:"previous_group_id"`
	PreviousSubmissionID int64  `json:"previous_submission_id"`
}

// ReviewInput 是保存评分请求体。
type ReviewInput struct {
	ExpectedRunSeq      int                               `json:"expected_run_seq"`
	ManualScore         float64                           `json:"manual_score"`
	BonusScore          float64                           `json:"bonus_score"`
	ReviewComment       string                            `json:"review_comment"`
	MemberAdjustments   map[string]model.MemberAdjustment `json:"member_adjustments"`
	ConflictResolutions []ConflictResolution              `json:"conflict_resolutions"`
}

// ReviewSubmissionDTO 是批阅视角的提交视图：额外带成员快照、系数微调与固化明细。
type ReviewSubmissionDTO struct {
	SubmissionDTO
	MemberSnapshot    []model.MemberSnapshot            `json:"member_snapshot"`
	MemberAdjustments map[string]model.MemberAdjustment `json:"member_adjustments"`
	GradedResults     []judge.CheckResultItem           `json:"graded_results_snapshot"`
}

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
	GroupID           int64                 `json:"group_id"`
	GroupNo           int                   `json:"group_no"`
	Name              string                `json:"name"`
	Locked            bool                  `json:"locked"`
	LatestSubmittedAt *time.Time            `json:"latest_submitted_at"`
	FinalSubmission   *ReviewSubmissionDTO  `json:"final_submission"`
	SubmissionCount   int                   `json:"submission_count"`
	ReviewStatus      string                `json:"review_status"`
	Members           []ProgressMemberDTO   `json:"members"`
	Submissions       []ReviewSubmissionDTO `json:"submissions"`
}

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

// ReviewService 负责批阅进度、手动切版与保存评分（含跨组归属冲突裁定）。
type ReviewService struct {
	db *gorm.DB
}

// NewReviewService 构造批阅服务。
func NewReviewService(db *gorm.DB) *ReviewService { return &ReviewService{db: db} }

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

	out := &ExperimentProgressDTO{
		ExperimentID: exp.ID, Title: exp.Title, EvalMode: exp.EvalMode,
		PureManual: isPureManualExperiment(&exp), AutoMaxScore: exp.AutoMaxScore,
		ManualMaxScore: exp.ManualMaxScore, ScoreCap: exp.ScoreCap, Deadline: exp.Deadline,
		Groups: make([]GroupProgressDTO, 0, len(groups)),
	}
	for i := range groups {
		group := &groups[i]
		progress := buildGroupProgress(group, byGroup[group.ID], members, userByID)
		if !matchesProgressFilter(&progress, filter) || !matchesProgressKeyword(&progress, keyword) {
			continue
		}
		out.Groups = append(out.Groups, progress)
	}
	return out, nil
}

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
	var updated model.Submission
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		sub, exp, err := lockReviewTargetTx(tx, submissionID)
		if err != nil {
			return err
		}
		if err := checkReviewableState(sub, exp, in.ExpectedRunSeq); err != nil {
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
		now := time.Now()
		if err := setFinalSubmissionTx(tx, sub.ExperimentID, sub.GroupID, sub.ID); err != nil {
			return err
		}
		patch := &model.Submission{
			FinalManualSelected: true,
			GradedAutoScore:     &gradedAuto,
			GradedRunSeq:        &gradedRunSeq,
			GradedResults:       sub.ValidationResults,
			MemberSnapshot:      members,
			MemberAdjustments:   in.MemberAdjustments,
			ManualScore:         &in.ManualScore,
			BonusScore:          in.BonusScore,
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
	if isPureManualExperiment(exp) && sub.TestStatus == model.TestStatusNotTested {
		return nil
	}
	if sub.ValidRunSeq == nil {
		return response.Conflict(response.CodeReviewStale, "该提交尚无有效评测成绩，无法批阅")
	}
	return nil
}

// checkReviewScores 校验主观分、加分与个人系数范围。
func checkReviewScores(exp *model.Experiment, in ReviewInput) error {
	if in.ManualScore < 0 || in.ManualScore > exp.ManualMaxScore {
		return response.BadRequest(fmt.Sprintf("主观分必须在 0 ~ %.2f 之间", exp.ManualMaxScore))
	}
	if in.BonusScore < 0 || in.BonusScore > 9999.99 {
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
	if isPureManualExperiment(exp) && sub.ValidRunSeq == nil {
		return 0, 0
	}
	return sub.AutoScore, *sub.ValidRunSeq
}

// currentMemberSnapshotTx 读取当前小组成员并套用个人系数微调（默认权重 1、加减分 0）。
func currentMemberSnapshotTx(tx *gorm.DB, groupID int64,
	adjustments map[string]model.MemberAdjustment) ([]model.MemberSnapshot, error) {
	var members []model.LabGroupMember
	if err := tx.Where("group_id = ?", groupID).Order("id ASC").Find(&members).Error; err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, response.BadRequest("该小组当前没有成员，无法批阅")
	}
	userIDs := make([]int64, 0, len(members))
	for i := range members {
		userIDs = append(userIDs, members[i].UserID)
	}
	var users []model.User
	if err := tx.Select("id", "student_id", "real_name").Where("id IN ?", userIDs).Find(&users).Error; err != nil {
		return nil, err
	}
	userByID := make(map[int64]model.User, len(users))
	for i := range users {
		userByID[users[i].ID] = users[i]
	}
	memberSet := make(map[int64]bool, len(members))
	for i := range members {
		memberSet[members[i].UserID] = true
	}
	for key := range adjustments {
		userID, err := parseAdjustmentUserID(key)
		if err != nil {
			return nil, err
		}
		if !memberSet[userID] {
			return nil, response.BadRequest("个人系数只能调整当前小组成员")
		}
	}
	snapshot := make([]model.MemberSnapshot, 0, len(members))
	for i := range members {
		user := userByID[members[i].UserID]
		member := model.MemberSnapshot{
			UserID: user.ID, StudentID: user.StudentID, RealName: user.RealName,
			Weight: 1, Offset: 0,
		}
		if adjustment, ok := adjustments[fmt.Sprintf("%d", user.ID)]; ok {
			member.Weight = adjustment.Weight
			member.Offset = adjustment.Offset
		}
		snapshot = append(snapshot, member)
	}
	return snapshot, nil
}

// parseAdjustmentUserID 解析 member_adjustments 的键（用户 ID 字符串）。
func parseAdjustmentUserID(key string) (int64, error) {
	var userID int64
	if _, err := fmt.Sscanf(key, "%d", &userID); err != nil || userID <= 0 {
		return 0, response.BadRequest("member_adjustments 的键必须是成员用户 ID")
	}
	return userID, nil
}

// reviewedFinal 是其他小组的当前正式已批阅提交及其组号。
type reviewedFinal struct {
	Submission model.Submission
	GroupNo    int
}

// resolveOwnershipTx 校验并裁定跨组成绩归属：返回本组应固化的成员快照。
// 未裁定的冲突返回 409 + 40911 与 details.conflicts；裁定结果在同一事务内落库。
func resolveOwnershipTx(tx *gorm.DB, experimentID, groupID int64,
	target []model.MemberSnapshot, resolutions []ConflictResolution) ([]model.MemberSnapshot, error) {
	others, err := otherReviewedFinalsTx(tx, experimentID, groupID)
	if err != nil {
		return nil, err
	}
	if len(others) == 0 {
		return target, nil
	}
	ownerByStudent := make(map[string]*reviewedFinal, len(others))
	for i := range others {
		for _, member := range others[i].Submission.MemberSnapshot {
			if _, exists := ownerByStudent[member.StudentID]; !exists {
				ownerByStudent[member.StudentID] = &others[i]
			}
		}
	}
	decision := make(map[string]int64, len(resolutions))
	for _, resolution := range resolutions {
		if resolution.StudentID == "" || resolution.OwnerGroupID <= 0 {
			return nil, response.BadRequest("conflict_resolutions 必须给出 student_id 与 owner_group_id")
		}
		decision[resolution.StudentID] = resolution.OwnerGroupID
	}

	conflicts := make([]OwnershipConflict, 0)
	kept := make([]model.MemberSnapshot, 0, len(target))
	// removed 记录需从原组正式快照中移除的学号（裁定移交本组）。
	removed := make(map[int64][]string)
	for _, member := range target {
		previous, clash := ownerByStudent[member.StudentID]
		if !clash {
			kept = append(kept, member)
			continue
		}
		owner, decided := decision[member.StudentID]
		if !decided {
			conflicts = append(conflicts, OwnershipConflict{
				StudentID: member.StudentID, RealName: member.RealName,
				PreviousGroupNo: previous.GroupNo, PreviousGroupID: previous.Submission.GroupID,
				PreviousSubmissionID: previous.Submission.ID,
			})
			continue
		}
		switch owner {
		case groupID:
			removed[previous.Submission.ID] = append(removed[previous.Submission.ID], member.StudentID)
			kept = append(kept, member)
		case previous.Submission.GroupID:
			// 保留原组归属：本组快照排除该学号。
		default:
			return nil, response.BadRequest("conflict_resolutions 的 owner_group_id 必须是本组或原归属组")
		}
	}
	if len(conflicts) > 0 {
		sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].StudentID < conflicts[j].StudentID })
		return nil, response.Conflict(response.CodeOwnershipDuplicate,
			"存在同一学生在多个小组的已批阅成绩归属，请先裁定归属").
			WithDetails(map[string]any{"conflicts": conflicts})
	}
	for submissionID, studentIDs := range removed {
		if err := removeFromSnapshotTx(tx, submissionID, studentIDs); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

// otherReviewedFinalsTx 读取同实验其他小组的当前正式已批阅提交（含组号）。
func otherReviewedFinalsTx(tx *gorm.DB, experimentID, groupID int64) ([]reviewedFinal, error) {
	var subs []model.Submission
	if err := tx.Select("id", "group_id", "member_snapshot").
		Where("experiment_id = ? AND group_id <> ? AND is_final = TRUE AND reviewed_at IS NOT NULL",
			experimentID, groupID).
		Order("id ASC").Find(&subs).Error; err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, nil
	}
	groupIDs := make([]int64, 0, len(subs))
	for i := range subs {
		groupIDs = append(groupIDs, subs[i].GroupID)
	}
	var groups []model.LabGroup
	if err := tx.Select("id", "group_no").Where("id IN ?", groupIDs).Find(&groups).Error; err != nil {
		return nil, err
	}
	noByID := make(map[int64]int, len(groups))
	for i := range groups {
		noByID[groups[i].ID] = groups[i].GroupNo
	}
	out := make([]reviewedFinal, 0, len(subs))
	for i := range subs {
		out = append(out, reviewedFinal{Submission: subs[i], GroupNo: noByID[subs[i].GroupID]})
	}
	return out, nil
}

// removeFromSnapshotTx 从指定提交的成员快照中移除学号（裁定移交本组）。
func removeFromSnapshotTx(tx *gorm.DB, submissionID int64, studentIDs []string) error {
	var sub model.Submission
	if err := tx.Select("id", "member_snapshot").First(&sub, submissionID).Error; err != nil {
		return err
	}
	drop := make(map[string]bool, len(studentIDs))
	for _, studentID := range studentIDs {
		drop[studentID] = true
	}
	kept := make([]model.MemberSnapshot, 0, len(sub.MemberSnapshot))
	for _, member := range sub.MemberSnapshot {
		if !drop[member.StudentID] {
			kept = append(kept, member)
		}
	}
	return tx.Model(&model.Submission{}).Where("id = ?", submissionID).
		Select("member_snapshot", "updated_at").
		Updates(&model.Submission{MemberSnapshot: kept, UpdatedAt: time.Now()}).Error
}

// buildGroupProgress 汇总单个小组的提交历史、正式版与成员系数。
func buildGroupProgress(group *model.LabGroup, submissions []model.Submission,
	members []model.LabGroupMember, userByID map[int64]model.User) GroupProgressDTO {
	progress := GroupProgressDTO{
		GroupID: group.ID, GroupNo: group.GroupNo, Name: group.Name, Locked: group.Locked,
		SubmissionCount: len(submissions), ReviewStatus: ReviewStatusNotSubmitted,
		Members: make([]ProgressMemberDTO, 0), Submissions: make([]ReviewSubmissionDTO, 0, len(submissions)),
	}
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
	for i := range members {
		if members[i].GroupID != group.ID {
			continue
		}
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
	return progress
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
