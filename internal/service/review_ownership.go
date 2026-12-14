package service

import (
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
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
		// 复用 otherReviewedFinalsTx 已加载的快照，避免重复查询同一提交。
		var previous *reviewedFinal
		for i := range others {
			if others[i].Submission.ID == submissionID {
				previous = &others[i]
				break
			}
		}
		if previous == nil {
			return nil, fmt.Errorf("归属原组提交 %d 不存在", submissionID)
		}
		if err := removeFromSnapshotTx(tx, previous.Submission, studentIDs); err != nil {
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

// removeFromSnapshotTx 从已加载的原组提交快照中移除学号（裁定移交本组）。
func removeFromSnapshotTx(tx *gorm.DB, sub model.Submission, studentIDs []string) error {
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
	return tx.Model(&model.Submission{}).Where("id = ?", sub.ID).
		Select("member_snapshot", "updated_at").
		Updates(&model.Submission{MemberSnapshot: kept, UpdatedAt: time.Now()}).Error
}
