package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// GroupProtector 是可组合的小组资源保护契约（M2 注入环境保护、M3 注入提交保护）。
// 调用方必须已持有组行锁。
type GroupProtector interface {
	IsGroupProtectedTx(tx *gorm.DB, groupID int64) (bool, error)
}

// NoopGroupProtector 是 M1 的空实现。
type NoopGroupProtector struct{}

// IsGroupProtectedTx 恒返回 false。
func (NoopGroupProtector) IsGroupProtectedTx(*gorm.DB, int64) (bool, error) { return false, nil }

// GroupService 负责小组生命周期、成员变更与助教干预。
type GroupService struct {
	db         *gorm.DB
	maxMembers int
	protector  GroupProtector
}

// NewGroupService 构造小组服务。
func NewGroupService(db *gorm.DB, maxMembers int, protector GroupProtector) *GroupService {
	if protector == nil {
		protector = NoopGroupProtector{}
	}
	return &GroupService{db: db, maxMembers: maxMembers, protector: protector}
}

// KafkaGroupID 返回小组统一 Kafka 消费组标识，如 group_student_01。
func KafkaGroupID(groupNo int) string {
	return fmt.Sprintf("group_student_%02d", groupNo)
}

// CreateGroup 由学生自助建组：串行分配最小可用组号并同步写入组长成员记录。
func (s *GroupService) CreateGroup(ctx context.Context, uid int64, name string) (*MyGroupDTO, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, response.BadRequest("小组名称不能为空")
	}
	if utf8.RuneCountInString(name) > 64 {
		return nil, response.BadRequest("小组名称长度不能超过 64 个字符")
	}
	var dto *MyGroupDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('lab_groups_alloc_no'))").Error; err != nil {
			return err
		}
		var existing int64
		if err := tx.Model(&model.LabGroupMember{}).Where("user_id = ?", uid).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return response.Conflict(response.CodeOwnershipConflict, "你已加入小组，不能重复建组")
		}
		groupNo, err := nextGroupNoTx(tx)
		if err != nil {
			return err
		}
		now := time.Now()
		leader := uid
		group := model.LabGroup{
			GroupNo:            groupNo,
			Name:               name,
			LeaderID:           &leader,
			ExpectedWatermarks: []string{},
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := tx.Create(&group).Error; err != nil {
			return err
		}
		if err := tx.Create(&model.LabGroupMember{
			GroupID: group.ID, UserID: uid, JoinedAt: now,
		}).Error; err != nil {
			if isUniqueViolation(err) {
				return response.Conflict(response.CodeOwnershipConflict, "你已加入其他小组，请先退出")
			}
			return err
		}
		dto, err = buildMyGroup(tx, group.ID, s.maxMembers)
		return err
	})
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// JoinGroup 由学生按 group_id 或 group_no 入组；空组首人自动成为组长。
func (s *GroupService) JoinGroup(ctx context.Context, uid int64, groupID *int64, groupNo *int) (*MyGroupDTO, error) {
	if (groupID == nil) == (groupNo == nil) {
		return nil, response.BadRequest("group_id 与 group_no 必须恰传一个")
	}
	var dto *MyGroupDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		group, err := lockGroupTx(tx, groupID, groupNo)
		if err != nil {
			return err
		}
		if group.Locked {
			return response.Conflict(response.CodeGroupLocked, "小组已锁定，无法加入")
		}
		protected, err := s.protector.IsGroupProtectedTx(tx, group.ID)
		if err != nil {
			return err
		}
		if protected {
			return response.Conflict(response.CodeGroupLocked, "小组成员暂时冻结，无法加入")
		}
		var count int64
		if err := tx.Model(&model.LabGroupMember{}).Where("group_id = ?", group.ID).Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(s.maxMembers) {
			return response.Conflict(response.CodeGroupFull, "该小组人数已达上限")
		}
		if err := tx.Create(&model.LabGroupMember{
			GroupID: group.ID, UserID: uid, JoinedAt: time.Now(),
		}).Error; err != nil {
			if isUniqueViolation(err) {
				return response.Conflict(response.CodeOwnershipConflict, "你已加入其他小组，请先退出")
			}
			return err
		}
		if group.LeaderID == nil {
			if err := tx.Model(&model.LabGroup{}).Where("id = ?", group.ID).
				Update("leader_id", uid).Error; err != nil {
				return err
			}
		}
		dto, err = buildMyGroup(tx, group.ID, s.maxMembers)
		return err
	})
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// LeaveGroup 允许未锁定小组的学生退出，并顺位交接组长或解散空组。
func (s *GroupService) LeaveGroup(ctx context.Context, uid int64) error {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", uid).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return response.NotFound("你尚未加入任何小组")
	}
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var group model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, member.GroupID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.Conflict(response.CodeOwnershipConflict, "成员归属已变更，请刷新重试")
			}
			return err
		}
		if group.Locked {
			return response.Conflict(response.CodeGroupLocked, "小组已锁定，无法退出")
		}
		protected, err := s.protector.IsGroupProtectedTx(tx, group.ID)
		if err != nil {
			return err
		}
		if protected {
			return response.Conflict(response.CodeGroupLocked, "小组成员暂时冻结，无法退出")
		}
		res := tx.Where("user_id = ? AND group_id = ?", uid, group.ID).Delete(&model.LabGroupMember{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return response.Conflict(response.CodeOwnershipConflict, "成员归属已变更，请刷新重试")
		}
		remaining, err := listMembersTx(tx, group.ID)
		if err != nil {
			return err
		}
		if len(remaining) == 0 {
			if err := tx.Delete(&model.LabGroup{}, group.ID).Error; err != nil {
				return err
			}
			return nil
		}
		if group.LeaderID != nil && *group.LeaderID == uid {
			return tx.Model(&model.LabGroup{}).Where("id = ?", group.ID).
				Update("leader_id", remaining[0].UserID).Error
		}
		return nil
	})
}

// GetMyGroupByUser 返回学生的当前小组视图；未入组返回 nil。
func (s *GroupService) GetMyGroupByUser(ctx context.Context, uid int64) (*MyGroupDTO, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", uid).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return buildMyGroup(s.db.WithContext(ctx), member.GroupID, s.maxMembers)
}

// ListGroups 返回脱敏的开放/全部小组列表。
func (s *GroupService) ListGroups(ctx context.Context, onlyOpen bool) ([]PublicGroupDTO, error) {
	var rows []struct {
		ID          int64
		GroupNo     int
		Name        string
		LeaderID    *int64
		Locked      bool
		MemberCount int
		LeaderName  *string
	}
	q := s.db.WithContext(ctx).Table("lab_groups g").
		Select("g.id, g.group_no, g.name, g.leader_id, g.locked, COUNT(m.id) AS member_count, u.real_name AS leader_name").
		Joins("LEFT JOIN lab_group_members m ON m.group_id = g.id").
		Joins("LEFT JOIN users u ON u.id = g.leader_id").
		Group("g.id, g.group_no, g.name, g.leader_id, g.locked, u.real_name").
		Order("g.group_no ASC")
	if onlyOpen {
		q = q.Where("g.locked = FALSE").Having("COUNT(m.id) < ?", s.maxMembers)
	}
	if err := q.Scan(&rows).Error; err != nil {
		return nil, err
	}
	items := make([]PublicGroupDTO, 0, len(rows))
	for _, r := range rows {
		dto := PublicGroupDTO{
			ID: r.ID, GroupNo: r.GroupNo, Name: r.Name, LeaderID: r.LeaderID,
			MemberCount: r.MemberCount, MaxMembers: s.maxMembers, Locked: r.Locked,
		}
		if r.LeaderName != nil {
			dto.LeaderName = *r.LeaderName
		}
		items = append(items, dto)
	}
	return items, nil
}

// AdminCreateGroup 由助教/管理员强制建组，支持空组或带初始成员。
func (s *GroupService) AdminCreateGroup(ctx context.Context, name string, memberIDs []int64) (*AdminGroupDTO, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, response.BadRequest("小组名称不能为空")
	}
	if utf8.RuneCountInString(name) > 64 {
		return nil, response.BadRequest("小组名称长度不能超过 64 个字符")
	}
	for _, id := range memberIDs {
		if id <= 0 {
			return nil, response.BadRequest("member_user_ids 含非法用户 ID").
				WithDetails(map[string]any{"conflicts": []int64{id}})
		}
	}
	ids := dedupeInt64(memberIDs)
	if len(ids) > s.maxMembers {
		return nil, response.BadRequest("初始成员数超过小组上限")
	}
	var dto *AdminGroupDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(ids) > 0 {
			if err := validateStudentsWithoutGroupTx(tx, ids); err != nil {
				return err
			}
		}
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('lab_groups_alloc_no'))").Error; err != nil {
			return err
		}
		groupNo, err := nextGroupNoTx(tx)
		if err != nil {
			return err
		}
		var leader *int64
		if len(ids) > 0 {
			first := ids[0]
			leader = &first
		}
		now := time.Now()
		group := model.LabGroup{
			GroupNo:            groupNo,
			Name:               name,
			LeaderID:           leader,
			ExpectedWatermarks: []string{},
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := tx.Create(&group).Error; err != nil {
			return err
		}
		for _, uid := range ids {
			if err := tx.Create(&model.LabGroupMember{
				GroupID: group.ID, UserID: uid, JoinedAt: now,
			}).Error; err != nil {
				if isUniqueViolation(err) {
					return response.Conflict(response.CodeOwnershipConflict, "部分学生已归属其他小组").
						WithDetails(map[string]any{"conflicts": []int64{uid}})
				}
				return err
			}
		}
		dto, err = buildAdminGroup(tx, group.ID, s.maxMembers)
		return err
	})
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// AdminListGroups 返回全班小组总览，可选未分组学生候选。
func (s *GroupService) AdminListGroups(ctx context.Context, keyword string, locked *bool, includeCandidates bool) (*AdminGroupListDTO, error) {
	q := s.db.WithContext(ctx).Model(&model.LabGroup{})
	if kw := strings.TrimSpace(keyword); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("(name ILIKE ? OR CAST(group_no AS TEXT) ILIKE ?)", like, like)
	}
	if locked != nil {
		q = q.Where("locked = ?", *locked)
	}
	var groups []model.LabGroup
	if err := q.Order("group_no ASC").Find(&groups).Error; err != nil {
		return nil, err
	}
	items, err := buildAdminGroups(s.db.WithContext(ctx), groups, s.maxMembers)
	if err != nil {
		return nil, err
	}
	result := &AdminGroupListDTO{Groups: items}
	if includeCandidates {
		candidates, err := s.listCandidates(ctx)
		if err != nil {
			return nil, err
		}
		result.Candidates = candidates
	}
	return result, nil
}

// AdminMoveMember 将学生移入/移出小组，可越过锁定但受目标容量限制。
func (s *GroupService) AdminMoveMember(ctx context.Context, userID int64, targetGroupID *int64) error {
	var expected model.LabGroupMember
	expectedErr := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&expected).Error
	expectedExists := expectedErr == nil
	if expectedErr != nil && !errors.Is(expectedErr, gorm.ErrRecordNotFound) {
		return expectedErr
	}
	var expectedSource *int64
	if expectedExists {
		expectedSource = new(int64)
		*expectedSource = expected.GroupID
	}

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user model.User
		err := tx.First(&user, userID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("学生不存在")
		}
		if err != nil {
			return err
		}
		if user.Role != model.RoleStudent {
			return response.BadRequest("仅能对 STUDENT 角色进行编组")
		}

		// 统一按 ID 升序锁组，避免与退组/入组交叉时死锁。
		lockIDs := make([]int64, 0, 2)
		if targetGroupID != nil {
			lockIDs = append(lockIDs, *targetGroupID)
		}
		if expectedSource != nil {
			lockIDs = append(lockIDs, *expectedSource)
		}
		lockIDs = dedupeInt64(lockIDs)
		sort.Slice(lockIDs, func(i, j int) bool { return lockIDs[i] < lockIDs[j] })
		var lockedGroups []model.LabGroup
		if len(lockIDs) > 0 {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id IN ?", lockIDs).Order("id ASC").Find(&lockedGroups).Error; err != nil {
				return err
			}
		}
		var target *model.LabGroup
		if targetGroupID != nil {
			for i := range lockedGroups {
				if lockedGroups[i].ID == *targetGroupID {
					target = &lockedGroups[i]
				}
			}
			if target == nil {
				return response.NotFound("目标小组不存在")
			}
		}

		// 加锁后复核成员归属仍等于事务开始前的预期值。
		var member model.LabGroupMember
		memberErr := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("user_id = ?", userID).First(&member).Error
		hasMembership := true
		if errors.Is(memberErr, gorm.ErrRecordNotFound) {
			hasMembership = false
		} else if memberErr != nil {
			return memberErr
		}
		var sourceID *int64
		if hasMembership {
			sourceID = new(int64)
			*sourceID = member.GroupID
		}
		if !sameGroupID(sourceID, expectedSource) {
			return response.Conflict(response.CodeOwnershipConflict, "成员归属已变更，请刷新重试")
		}

		if targetGroupID == nil {
			if sourceID == nil {
				return response.NotFound("该学生不在任何小组")
			}
			return s.removeMembershipTx(tx, *sourceID, userID)
		}
		if sourceID != nil && *sourceID == *targetGroupID {
			return nil
		}
		var count int64
		if err := tx.Model(&model.LabGroupMember{}).Where("group_id = ?", target.ID).Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(s.maxMembers) {
			return response.Conflict(response.CodeGroupFull, "目标小组人数已达上限")
		}
		if sourceID != nil {
			if err := s.removeMembershipTx(tx, *sourceID, userID); err != nil {
				return err
			}
		}
		if err := tx.Create(&model.LabGroupMember{
			GroupID: target.ID, UserID: userID, JoinedAt: time.Now(),
		}).Error; err != nil {
			if isUniqueViolation(err) {
				return response.Conflict(response.CodeOwnershipConflict, "该学生已归属其他小组")
			}
			return err
		}
		if target.LeaderID == nil {
			return tx.Model(&model.LabGroup{}).Where("id = ?", target.ID).
				Update("leader_id", userID).Error
		}
		return nil
	})
}

// AdminSetLock 手动锁定/解锁小组；解锁需尊重后续阶段资源保护。
func (s *GroupService) AdminSetLock(ctx context.Context, groupID int64, locked bool) (*AdminGroupDTO, error) {
	var dto *AdminGroupDTO
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var group model.LabGroup
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, groupID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("小组不存在")
		}
		if err != nil {
			return err
		}
		if !locked && group.Locked {
			protected, err := s.protector.IsGroupProtectedTx(tx, groupID)
			if err != nil {
				return err
			}
			if protected {
				return response.Conflict(response.CodeGroupLocked, "小组存在受保护的历史资源，无法解锁")
			}
		}
		if err := tx.Model(&model.LabGroup{}).Where("id = ?", groupID).
			Updates(map[string]any{"locked": locked, "updated_at": time.Now()}).Error; err != nil {
			return err
		}
		dto, err = buildAdminGroup(tx, groupID, s.maxMembers)
		return err
	})
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// AdminDeleteGroup 仅允许删除未锁定且无成员的小组。
func (s *GroupService) AdminDeleteGroup(ctx context.Context, groupID int64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var group model.LabGroup
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, groupID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("小组不存在")
		}
		if err != nil {
			return err
		}
		if group.Locked {
			return response.Conflict(response.CodeGroupNotEmpty, "小组已锁定，无法删除")
		}
		var count int64
		if err := tx.Model(&model.LabGroupMember{}).Where("group_id = ?", groupID).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return response.Conflict(response.CodeGroupNotEmpty, "小组仍有成员，无法删除")
		}
		protected, err := s.protector.IsGroupProtectedTx(tx, groupID)
		if err != nil {
			return err
		}
		if protected {
			return response.Conflict(response.CodeGroupNotEmpty, "小组存在受保护的历史资源，无法删除")
		}
		return tx.Delete(&model.LabGroup{}, groupID).Error
	})
}

// ImportWatermarks 按 group_no 聚合去重并覆盖各组预期 Kafka 水印。
func (s *GroupService) ImportWatermarks(ctx context.Context, entries []WatermarkEntry) error {
	aggregated := make(map[int][]string)
	seen := make(map[int]map[string]bool)
	for _, e := range entries {
		if e.GroupNo <= 0 {
			return response.BadRequest("group_no 必须为正整数")
		}
		if seen[e.GroupNo] == nil {
			seen[e.GroupNo] = make(map[string]bool)
		}
		for _, wm := range e.Watermarks {
			wm = strings.TrimSpace(wm)
			if wm == "" || seen[e.GroupNo][wm] {
				continue
			}
			seen[e.GroupNo][wm] = true
			aggregated[e.GroupNo] = append(aggregated[e.GroupNo], wm)
		}
	}
	if len(aggregated) == 0 {
		return response.BadRequest("没有可导入的水印数据")
	}
	groupNos := make([]int, 0, len(aggregated))
	for no := range aggregated {
		groupNos = append(groupNos, no)
	}
	sort.Ints(groupNos)

	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var groups []model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("group_no IN ?", groupNos).Order("group_no ASC").Find(&groups).Error; err != nil {
			return err
		}
		found := make(map[int]int64, len(groups))
		for _, g := range groups {
			found[g.GroupNo] = g.ID
		}
		var missing []int
		for _, no := range groupNos {
			if _, ok := found[no]; !ok {
				missing = append(missing, no)
			}
		}
		if len(missing) > 0 {
			return response.New(response.CodeImportRows, http.StatusBadRequest, "部分小组不存在").
				WithDetails(map[string]any{"missing_group_nos": missing})
		}
		for _, no := range groupNos {
			body, err := json.Marshal(aggregated[no])
			if err != nil {
				return err
			}
			if err := tx.Exec("UPDATE lab_groups SET expected_watermarks = ?::jsonb, updated_at = NOW() WHERE id = ?",
				string(body), found[no]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// LockGroupTx 将小组置为锁定态，供 M2/M3 在已持组锁的事务内复用。
func LockGroupTx(tx *gorm.DB, groupID int64) error {
	return tx.Model(&model.LabGroup{}).Where("id = ?", groupID).
		Updates(map[string]any{"locked": true, "updated_at": time.Now()}).Error
}

func nextGroupNoTx(tx *gorm.DB) (int, error) {
	var groupNo int
	err := tx.Raw(`SELECT COALESCE(MIN(s.n), 1)
		FROM generate_series(1, (SELECT COALESCE(MAX(group_no), 0) + 1 FROM lab_groups)) AS s(n)
		WHERE NOT EXISTS (SELECT 1 FROM lab_groups g WHERE g.group_no = s.n)`).Scan(&groupNo).Error
	return groupNo, err
}

func lockGroupTx(tx *gorm.DB, groupID *int64, groupNo *int) (*model.LabGroup, error) {
	q := tx.Clauses(clause.Locking{Strength: "UPDATE"})
	if groupID != nil {
		q = q.Where("id = ?", *groupID)
	} else {
		q = q.Where("group_no = ?", *groupNo)
	}
	var group model.LabGroup
	err := q.First(&group).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("小组不存在")
	}
	if err != nil {
		return nil, err
	}
	return &group, nil
}

type memberRow struct {
	UserID    int64
	StudentID string
	RealName  string
	Username  string
	JoinedAt  time.Time
}

func listMembersTx(tx *gorm.DB, groupID int64) ([]memberRow, error) {
	var rows []memberRow
	err := tx.Table("lab_group_members m").
		Select("m.user_id, u.student_id, u.real_name, u.username, m.joined_at").
		Joins("JOIN users u ON u.id = m.user_id").
		Where("m.group_id = ?", groupID).
		Order("m.joined_at ASC, m.id ASC").
		Scan(&rows).Error
	return rows, err
}

func buildMyGroup(db *gorm.DB, groupID int64, maxMembers int) (*MyGroupDTO, error) {
	var group model.LabGroup
	err := db.First(&group, groupID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("小组不存在")
	}
	if err != nil {
		return nil, err
	}
	rows, err := listMembersTx(db, groupID)
	if err != nil {
		return nil, err
	}
	members := make([]MyGroupMemberDTO, 0, len(rows))
	for _, r := range rows {
		members = append(members, MyGroupMemberDTO{
			UserID: r.UserID, StudentID: r.StudentID, RealName: r.RealName,
			Username: r.Username, JoinedAt: r.JoinedAt,
			IsLeader: group.LeaderID != nil && *group.LeaderID == r.UserID,
		})
	}
	return &MyGroupDTO{
		ID: group.ID, GroupNo: group.GroupNo, Name: group.Name, LeaderID: group.LeaderID,
		Locked: group.Locked, KafkaGroupID: KafkaGroupID(group.GroupNo),
		MaxMembers: maxMembers, Members: members,
	}, nil
}

func buildAdminGroup(db *gorm.DB, groupID int64, maxMembers int) (*AdminGroupDTO, error) {
	var group model.LabGroup
	err := db.First(&group, groupID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("小组不存在")
	}
	if err != nil {
		return nil, err
	}
	groups, err := buildAdminGroups(db, []model.LabGroup{group}, maxMembers)
	if err != nil {
		return nil, err
	}
	return &groups[0], nil
}

func buildAdminGroups(db *gorm.DB, groups []model.LabGroup, maxMembers int) ([]AdminGroupDTO, error) {
	if len(groups) == 0 {
		return []AdminGroupDTO{}, nil
	}
	ids := make([]int64, 0, len(groups))
	for _, g := range groups {
		ids = append(ids, g.ID)
	}
	var rows []struct {
		GroupID   int64
		UserID    int64
		StudentID string
		RealName  string
		Username  string
		JoinedAt  time.Time
	}
	if err := db.Table("lab_group_members m").
		Select("m.group_id, m.user_id, u.student_id, u.real_name, u.username, m.joined_at").
		Joins("JOIN users u ON u.id = m.user_id").
		Where("m.group_id IN ?", ids).
		Order("m.joined_at ASC, m.id ASC").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	membersByGroup := make(map[int64][]MyGroupMemberDTO)
	for _, r := range rows {
		membersByGroup[r.GroupID] = append(membersByGroup[r.GroupID], MyGroupMemberDTO{
			UserID: r.UserID, StudentID: r.StudentID, RealName: r.RealName,
			Username: r.Username, JoinedAt: r.JoinedAt,
		})
	}
	leaderNames := make(map[int64]string)
	var leaderIDs []int64
	for _, g := range groups {
		if g.LeaderID != nil {
			leaderIDs = append(leaderIDs, *g.LeaderID)
		}
	}
	if len(leaderIDs) > 0 {
		var leaders []struct {
			ID       int64
			RealName string
		}
		if err := db.Table("users").Select("id, real_name").Where("id IN ?", leaderIDs).Scan(&leaders).Error; err != nil {
			return nil, err
		}
		for _, l := range leaders {
			leaderNames[l.ID] = l.RealName
		}
	}

	items := make([]AdminGroupDTO, 0, len(groups))
	for _, g := range groups {
		members := membersByGroup[g.ID]
		if members == nil {
			members = []MyGroupMemberDTO{}
		}
		for i := range members {
			if g.LeaderID != nil && members[i].UserID == *g.LeaderID {
				members[i].IsLeader = true
			}
		}
		dto := AdminGroupDTO{
			ID: g.ID, GroupNo: g.GroupNo, Name: g.Name, LeaderID: g.LeaderID,
			MemberCount: len(members), MaxMembers: maxMembers, Locked: g.Locked,
			ExpectedWatermarks: g.ExpectedWatermarks, Members: members,
		}
		if dto.ExpectedWatermarks == nil {
			dto.ExpectedWatermarks = []string{}
		}
		if g.LeaderID != nil {
			dto.LeaderName = leaderNames[*g.LeaderID]
		}
		items = append(items, dto)
	}
	return items, nil
}

func (s *GroupService) listCandidates(ctx context.Context) ([]StudentCandidateDTO, error) {
	var rows []struct {
		UserID    int64
		StudentID string
		RealName  string
		GroupID   *int64
		GroupNo   *int
	}
	err := s.db.WithContext(ctx).Table("users u").
		Select("u.id AS user_id, u.student_id, u.real_name, m.group_id, g.group_no").
		Joins("LEFT JOIN lab_group_members m ON m.user_id = u.id").
		Joins("LEFT JOIN lab_groups g ON g.id = m.group_id").
		Where("u.role = ?", model.RoleStudent).
		Order("u.id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	items := make([]StudentCandidateDTO, 0, len(rows))
	for _, r := range rows {
		items = append(items, StudentCandidateDTO{
			UserID: r.UserID, StudentID: r.StudentID, RealName: r.RealName,
			GroupID: r.GroupID, GroupNo: r.GroupNo,
		})
	}
	return items, nil
}

// removeMembershipTx 在已锁定相关组行的事务内移除成员并维护组长不变量。
func (s *GroupService) removeMembershipTx(tx *gorm.DB, groupID, userID int64) error {
	var group model.LabGroup
	if err := tx.First(&group, groupID).Error; err != nil {
		return err
	}
	protected, err := s.protector.IsGroupProtectedTx(tx, groupID)
	if err != nil {
		return err
	}
	if protected {
		return response.Conflict(response.CodeGroupLocked, "小组存在受保护的历史资源，无法调整成员")
	}
	res := tx.Where("user_id = ? AND group_id = ?", userID, groupID).Delete(&model.LabGroupMember{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return response.Conflict(response.CodeOwnershipConflict, "成员归属已变更，请刷新重试")
	}
	remaining, err := listMembersTx(tx, groupID)
	if err != nil {
		return err
	}
	if group.LeaderID != nil && *group.LeaderID == userID {
		if len(remaining) == 0 {
			return tx.Model(&model.LabGroup{}).Where("id = ?", groupID).
				Update("leader_id", nil).Error
		}
		return tx.Model(&model.LabGroup{}).Where("id = ?", groupID).
			Update("leader_id", remaining[0].UserID).Error
	}
	return nil
}

func validateStudentsWithoutGroupTx(tx *gorm.DB, ids []int64) error {
	var users []model.User
	if err := tx.Where("id IN ?", ids).Find(&users).Error; err != nil {
		return err
	}
	found := make(map[int64]bool, len(users))
	for _, u := range users {
		if u.Role != model.RoleStudent {
			return response.BadRequest(fmt.Sprintf("用户 %d 不是学生", u.ID)).
				WithDetails(map[string]any{"conflicts": []int64{u.ID}})
		}
		found[u.ID] = true
	}
	var missing []int64
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return response.BadRequest("部分用户不存在").
			WithDetails(map[string]any{"conflicts": missing})
	}
	var members []model.LabGroupMember
	if err := tx.Where("user_id IN ?", ids).Find(&members).Error; err != nil {
		return err
	}
	if len(members) > 0 {
		conflicts := make([]int64, 0, len(members))
		for _, m := range members {
			conflicts = append(conflicts, m.UserID)
		}
		return response.Conflict(response.CodeOwnershipConflict, "部分学生已归属其他小组").
			WithDetails(map[string]any{"conflicts": conflicts})
	}
	return nil
}

func dedupeInt64(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func sameGroupID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
