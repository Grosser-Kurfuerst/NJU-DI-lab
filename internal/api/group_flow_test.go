package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

func seedStudents(t *testing.T, db *gorm.DB, n int) []*model.User {
	t.Helper()
	users := make([]*model.User, 0, n)
	for i := range n {
		users = append(users, seedUser(t, db, fmt.Sprintf("s%03d", i+1), fmt.Sprintf("学生%d", i+1),
			model.RoleStudent, "StudentPass1!"))
	}
	return users
}

func groupByID(t *testing.T, db *gorm.DB, id int64) *model.LabGroup {
	t.Helper()
	var g model.LabGroup
	if err := db.First(&g, id).Error; err != nil {
		t.Fatalf("读取小组 %d 失败: %v", id, err)
	}
	return &g
}

func memberCount(t *testing.T, db *gorm.DB, groupID int64) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&model.LabGroupMember{}).Where("group_id = ?", groupID).Count(&n).Error; err != nil {
		t.Fatalf("统计成员失败: %v", err)
	}
	return n
}

func appErrCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var appErr *response.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("期望业务错误，得到 %v", err)
	}
	return appErr.Code
}

func groupNo(no int) *int { return &no }

func groupIDPtr(id int64) *int64 { return &id }

func TestConcurrentCreateGroupsAllocateSequentialNumbers(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 11)

	start := make(chan struct{})
	results := make(chan error, 10)
	for i := range 10 {
		go func(uid int64, idx int) {
			<-start
			_, err := e.groupSvc.CreateGroup(ctx, uid, fmt.Sprintf("组%d", idx))
			results <- err
		}(users[i].ID, i)
	}
	close(start)
	for range 10 {
		if err := <-results; err != nil {
			t.Fatalf("并发建组失败: %v", err)
		}
	}

	var groups []model.LabGroup
	if err := e.db.Order("group_no ASC").Find(&groups).Error; err != nil {
		t.Fatal(err)
	}
	if len(groups) != 10 {
		t.Fatalf("应创建 10 个小组，实际 %d", len(groups))
	}
	var nos []int
	for _, g := range groups {
		nos = append(nos, g.GroupNo)
	}
	for i, no := range nos {
		if no != i+1 {
			t.Fatalf("组号应连续为 1..10，实际 %v", nos)
		}
	}

	// 删除第 3 组后，新组复用 group_no=3。
	var third model.LabGroup
	if err := e.db.Where("group_no = 3").First(&third).Error; err != nil {
		t.Fatal(err)
	}
	var thirdMember model.LabGroupMember
	if err := e.db.Where("group_id = ?", third.ID).First(&thirdMember).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.groupSvc.AdminMoveMember(ctx, thirdMember.UserID, nil); err != nil {
		t.Fatalf("移出第 3 组成员失败: %v", err)
	}
	if err := e.groupSvc.AdminDeleteGroup(ctx, third.ID); err != nil {
		t.Fatalf("删除空组失败: %v", err)
	}
	reused, err := e.groupSvc.CreateGroup(ctx, users[10].ID, "复用组")
	if err != nil {
		t.Fatal(err)
	}
	if reused.GroupNo != 3 {
		t.Fatalf("应复用到 group_no=3，实际 %d", reused.GroupNo)
	}
}

func TestConcurrentJoinLastSlotAndDuplicateMembership(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 6)

	group, err := e.groupSvc.AdminCreateGroup(ctx, "满员测试", []int64{users[0].ID, users[1].ID, users[2].ID})
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, u := range users[3:5] {
		go func(uid int64) {
			<-start
			_, joinErr := e.groupSvc.JoinGroup(ctx, uid, groupIDPtr(group.ID), nil)
			results <- joinErr
		}(u.ID)
	}
	close(start)
	var errs []error
	for range 2 {
		errs = append(errs, <-results)
	}
	success, full := 0, 0
	for _, err := range errs {
		switch appErrCode(t, err) {
		case 0:
			success++
		case response.CodeGroupFull:
			full++
		}
	}
	if success != 1 || full != 1 {
		t.Fatalf("抢最后 1 个名额应 1 成功 1 满员，得到 %v", errs)
	}
	if n := memberCount(t, e.db, group.ID); n != 4 {
		t.Fatalf("小组成员应为 4，实际 %d", n)
	}

	// 同一用户并发加入两个不同小组，仅一次成功。
	groupB, err := e.groupSvc.AdminCreateGroup(ctx, "B组", nil)
	if err != nil {
		t.Fatal(err)
	}
	groupC, err := e.groupSvc.AdminCreateGroup(ctx, "C组", nil)
	if err != nil {
		t.Fatal(err)
	}
	start = make(chan struct{})
	results = make(chan error, 2)
	for _, gid := range []int64{groupB.ID, groupC.ID} {
		go func(id int64) {
			<-start
			_, joinErr := e.groupSvc.JoinGroup(ctx, users[5].ID, groupIDPtr(id), nil)
			results <- joinErr
		}(gid)
	}
	close(start)
	success, conflict := 0, 0
	for range 2 {
		switch appErrCode(t, <-results) {
		case 0:
			success++
		case response.CodeOwnershipConflict:
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("同一用户并发入两组应 1 成功 1 冲突，得到 success=%d conflict=%d", success, conflict)
	}
	var memberships int64
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", users[5].ID).Count(&memberships).Error; err != nil {
		t.Fatal(err)
	}
	if memberships != 1 {
		t.Fatalf("同一用户只应有一条归属，实际 %d", memberships)
	}
}

func TestLeaveVersusAdminMoveKeepsLeaderInvariant(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 3)
	leader, member := users[0], users[1]

	source, err := e.groupSvc.AdminCreateGroup(ctx, "原组", []int64{leader.ID, member.ID})
	if err != nil {
		t.Fatal(err)
	}
	target, err := e.groupSvc.AdminCreateGroup(ctx, "目标组", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 用外部行锁让两个操作真正交叉：双方都完成预读并阻塞在临界区后放行。
	gate := e.db.Begin()
	if gate.Error != nil {
		t.Fatal(gate.Error)
	}
	if err := gate.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("user_id = ?", member.ID).First(&model.LabGroupMember{}).Error; err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		results <- e.groupSvc.LeaveGroup(ctx, member.ID)
	}()
	go func() {
		<-start
		results <- e.groupSvc.AdminMoveMember(ctx, member.ID, groupIDPtr(target.ID))
	}()
	close(start)
	if err := waitForLockWaiters(ctx, e.db, 2); err != nil {
		t.Fatal(err)
	}
	if err := gate.Commit().Error; err != nil {
		t.Fatal(err)
	}

	success, conflict := 0, 0
	for range 2 {
		switch appErrCode(t, <-results) {
		case 0:
			success++
		case response.CodeOwnershipConflict:
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("退组与调人并发应仅一方成功、另一方 40903，得到 success=%d conflict=%d", success, conflict)
	}

	src := groupByID(t, e.db, source.ID)
	if src.LeaderID == nil || *src.LeaderID != leader.ID {
		t.Fatalf("原组组长应保持为原组长，实际 %v", src.LeaderID)
	}
	var membership model.LabGroupMember
	memErr := e.db.Where("user_id = ?", member.ID).First(&membership).Error
	if memErr == nil && membership.GroupID != target.ID {
		t.Fatalf("调人成功后归属应在目标组，实际 %+v", membership)
	}
	if memErr != nil && !errors.Is(memErr, gorm.ErrRecordNotFound) {
		t.Fatal(memErr)
	}
}

func TestEmptyGroupDeleteVersusJoin(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 1)
	group, err := e.groupSvc.AdminCreateGroup(ctx, "空组", nil)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	type result struct {
		op  string
		err error
	}
	results := make(chan result, 2)
	go func() {
		<-start
		results <- result{"delete", e.groupSvc.AdminDeleteGroup(ctx, group.ID)}
	}()
	go func() {
		<-start
		_, joinErr := e.groupSvc.JoinGroup(ctx, users[0].ID, groupIDPtr(group.ID), nil)
		results <- result{"join", joinErr}
	}()
	close(start)
	var deleteErr, joinErr error
	for range 2 {
		r := <-results
		if r.op == "delete" {
			deleteErr = r.err
		} else {
			joinErr = r.err
		}
	}

	var remaining int64
	e.db.Model(&model.LabGroup{}).Where("id = ?", group.ID).Count(&remaining)
	if remaining == 1 {
		if appErrCode(t, deleteErr) != response.CodeGroupNotEmpty || joinErr != nil {
			t.Fatalf("小组存在时应加入成功且删除被拒，得到 %v / %v", deleteErr, joinErr)
		}
		if n := memberCount(t, e.db, group.ID); n != 1 {
			t.Fatalf("小组应恰有 1 名成员，实际 %d", n)
		}
		return
	}
	if appErrCode(t, joinErr) != response.CodeNotFound {
		t.Fatalf("小组被删除后加入应 404，得到 %v", joinErr)
	}
	var memberships int64
	e.db.Model(&model.LabGroupMember{}).Where("group_id = ?", group.ID).Count(&memberships)
	if memberships != 0 {
		t.Fatalf("小组删除后不应残留成员，实际 %d", memberships)
	}
}

func TestAdminEmptyGroupFirstJoinBecomesLeader(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 1)
	group, err := e.groupSvc.AdminCreateGroup(ctx, "空组", nil)
	if err != nil {
		t.Fatal(err)
	}
	if group.LeaderID != nil {
		t.Fatalf("空组 leader_id 应为 nil，实际 %v", group.LeaderID)
	}
	joined, err := e.groupSvc.JoinGroup(ctx, users[0].ID, groupIDPtr(group.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	if joined.LeaderID == nil || *joined.LeaderID != users[0].ID {
		t.Fatalf("首个加入者应成为组长，实际 %v", joined.LeaderID)
	}
	var stored model.LabGroup
	if err := e.db.First(&stored, group.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.LeaderID == nil || *stored.LeaderID != users[0].ID {
		t.Fatalf("数据库中组长应为首个加入者，实际 %v", stored.LeaderID)
	}
}

func TestMoveMemberIntoFullGroupRejected(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 5)
	full, err := e.groupSvc.AdminCreateGroup(ctx, "满员组",
		[]int64{users[0].ID, users[1].ID, users[2].ID, users[3].ID})
	if err != nil {
		t.Fatal(err)
	}
	err = e.groupSvc.AdminMoveMember(ctx, users[4].ID, groupIDPtr(full.ID))
	if code := appErrCode(t, err); code != response.CodeGroupFull {
		t.Fatalf("调入满员组应 40901，得到 %d (%v)", code, err)
	}
}

func TestLeaveLockedGroupAndLeaderTransfer(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 3)
	leader, member := users[0], users[1]
	group, err := e.groupSvc.AdminCreateGroup(ctx, "组", []int64{leader.ID, member.ID})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.groupSvc.AdminSetLock(ctx, group.ID, true); err != nil {
		t.Fatal(err)
	}
	if code := appErrCode(t, e.groupSvc.LeaveGroup(ctx, member.ID)); code != response.CodeGroupLocked {
		t.Fatalf("锁定组退组应 40902，得到 %d", code)
	}
	if _, err := e.groupSvc.AdminSetLock(ctx, group.ID, false); err != nil {
		t.Fatal(err)
	}

	// 组长退出后顺位交接给最早加入的剩余成员。
	if err := e.groupSvc.LeaveGroup(ctx, leader.ID); err != nil {
		t.Fatal(err)
	}
	updated := groupByID(t, e.db, group.ID)
	if updated.LeaderID == nil || *updated.LeaderID != member.ID {
		t.Fatalf("组长应交接到 %d，实际 %v", member.ID, updated.LeaderID)
	}

	// 最后一人退出解散空组。
	if err := e.groupSvc.LeaveGroup(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	var count int64
	e.db.Model(&model.LabGroup{}).Where("id = ?", group.ID).Count(&count)
	if count != 0 {
		t.Fatal("空组应被解散")
	}
}

func TestStudentResponsesOmitWatermarks(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	admin := seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	students := seedStudents(t, e.db, 3)
	group, err := e.groupSvc.AdminCreateGroup(ctx, "水印组", []int64{students[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.groupSvc.ImportWatermarks(ctx, []service.WatermarkEntry{
		{GroupNo: group.GroupNo, Watermarks: []string{"secret-one", "secret-two"}},
	}); err != nil {
		t.Fatal(err)
	}
	_ = admin

	token := e.login(t, students[0].StudentID, "StudentPass1!")
	checks := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/user/me", nil},
		{http.MethodGet, "/api/groups", nil},
		{http.MethodGet, "/api/groups/my", nil},
		{http.MethodGet, "/api/admin/groups", nil},
	}
	for _, chk := range checks {
		rec, resp := e.do(t, chk.method, chk.path, token, chk.body)
		if chk.path == "/api/admin/groups" {
			if rec.Code != http.StatusForbidden {
				t.Fatalf("学生访问管理接口应 403，得到 %d", rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s 应 200，得到 %d", chk.method, chk.path, rec.Code)
		}
		if chk.path == "/api/user/me" {
			var me struct {
				Group *service.MyGroupDTO `json:"group"`
			}
			decodeData(t, resp, &me)
			if me.Group == nil || me.Group.ID != group.ID {
				t.Fatalf("/api/user/me 应返回当前小组，得到 %+v", me.Group)
			}
		}
		if strings.Contains(rec.Body.String(), "expected_watermarks") ||
			strings.Contains(rec.Body.String(), "secret-one") {
			t.Fatalf("%s %s 泄露水印: %s", chk.method, chk.path, rec.Body.String())
		}
	}

	// 新学生建组响应同样不得包含水印。
	other := e.login(t, students[1].StudentID, "StudentPass1!")
	rec, resp := e.do(t, http.MethodPost, "/api/groups/create", other, map[string]string{"name": "新组"})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("学生建组失败: %d/%d", rec.Code, resp.Code)
	}
	if strings.Contains(rec.Body.String(), "expected_watermarks") ||
		strings.Contains(rec.Body.String(), "secret-one") {
		t.Fatal("建组响应泄露水印字段")
	}
	rec, _ = e.do(t, http.MethodPost, "/api/groups/join", e.login(t, students[2].StudentID, "StudentPass1!"),
		map[string]int{"group_no": group.GroupNo})
	if rec.Code != http.StatusOK {
		t.Fatalf("学生按组号入组失败: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "expected_watermarks") ||
		strings.Contains(rec.Body.String(), "secret-one") {
		t.Fatal("入组响应泄露水印字段")
	}
}

func TestTAGroupManagementWorkflow(t *testing.T) {
	e := newTestEnv(t)
	admin := seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	ta := seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	students := seedStudents(t, e.db, 3)
	_ = admin

	taToken := e.login(t, ta.StudentID, "TaPass123!")

	rec, resp := e.do(t, http.MethodGet, "/api/admin/groups?include_candidates=true", taToken, nil)
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("TA 查询小组失败: %d/%d", rec.Code, resp.Code)
	}
	var listing service.AdminGroupListDTO
	decodeData(t, resp, &listing)
	if len(listing.Groups) != 0 {
		t.Fatalf("初始不应有小组，实际 %+v", listing.Groups)
	}
	if len(listing.Candidates) != 3 {
		t.Fatalf("候选学生应为 3 人，实际 %+v", listing.Candidates)
	}

	rec, resp = e.do(t, http.MethodPost, "/api/admin/groups", taToken, map[string]any{
		"name": "助教建组", "member_user_ids": []int64{students[0].ID},
	})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("TA 建组失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var created service.AdminGroupDTO
	decodeData(t, resp, &created)
	if created.LeaderID == nil || *created.LeaderID != students[0].ID {
		t.Fatalf("首位成员应成为组长: %+v", created)
	}

	if rec, resp := e.do(t, http.MethodPost, "/api/admin/groups/move-member", taToken, map[string]any{
		"user_id": students[1].ID, "target_group_id": created.ID,
	}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("TA 调人失败: %d/%d", rec.Code, resp.Code)
	}

	if rec, resp := e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/groups/%d/lock", created.ID), taToken,
		map[string]bool{"locked": true}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("TA 锁组失败: %d/%d", rec.Code, resp.Code)
	}
	// 调人允许越过锁定态。
	if rec, resp := e.do(t, http.MethodPost, "/api/admin/groups/move-member", taToken, map[string]any{
		"user_id": students[2].ID, "target_group_id": created.ID,
	}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("跨锁定组调人失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, resp := e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/groups/%d/lock", created.ID), taToken,
		map[string]bool{"locked": false}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("TA 解锁失败: %d/%d", rec.Code, resp.Code)
	}

	// JSON 水印导入。
	rec, resp = e.do(t, http.MethodPost, "/api/admin/groups/watermarks/import", taToken, []service.WatermarkEntry{
		{GroupNo: created.GroupNo, Watermarks: []string{"wm-1", "wm-2"}},
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("JSON 水印导入失败: %d/%d", rec.Code, resp.Code)
	}
	rec, resp = e.do(t, http.MethodGet, "/api/admin/groups", taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("查询小组失败: %d", rec.Code)
	}
	var after service.AdminGroupListDTO
	decodeData(t, resp, &after)
	if len(after.Groups) != 1 || len(after.Groups[0].ExpectedWatermarks) != 2 {
		t.Fatalf("水印导入未生效: %+v", after.Groups)
	}

	// CSV 水印导入（multipart）。
	csv := fmt.Sprintf("group_no,watermark\n%d,wm-3\n%d,wm-3\n", created.GroupNo, created.GroupNo)
	rec, resp = e.upload(t, "/api/admin/groups/watermarks/import", taToken, "watermarks.csv", []byte(csv))
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("CSV 水印导入失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	rec, resp = e.do(t, http.MethodGet, "/api/admin/groups", taToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("CSV 导入后查询小组失败: %d", rec.Code)
	}
	var csvAfter service.AdminGroupListDTO
	decodeData(t, resp, &csvAfter)
	if len(csvAfter.Groups) != 1 || len(csvAfter.Groups[0].ExpectedWatermarks) != 1 ||
		csvAfter.Groups[0].ExpectedWatermarks[0] != "wm-3" {
		t.Fatalf("CSV 水印未按组聚合去重覆盖: %+v", csvAfter.Groups)
	}

	// TA 不能自助建组，学生不能访问管理接口。
	if rec, resp := e.do(t, http.MethodPost, "/api/groups/create", taToken, map[string]string{"name": "x"}); rec.Code != http.StatusForbidden || resp.Code != 40301 {
		t.Fatalf("TA 自助建组应 403/40301，得到 %d/%d", rec.Code, resp.Code)
	}
	studentToken := e.login(t, students[0].StudentID, "StudentPass1!")
	if rec, _ := e.do(t, http.MethodGet, "/api/admin/groups", studentToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("学生访问管理小组应 403，得到 %d", rec.Code)
	}
}

func TestMissingWatermarkGroupReportsDetails(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	err := e.groupSvc.ImportWatermarks(ctx, []service.WatermarkEntry{
		{GroupNo: 99, Watermarks: []string{"x"}},
	})
	var appErr *response.AppError
	if !errors.As(err, &appErr) || appErr.Code != response.CodeImportRows {
		t.Fatalf("缺失小组应返回 40004，得到 %v", err)
	}
	raw, err := json.Marshal(appErr.Details)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "missing_group_nos") || !strings.Contains(string(raw), "99") {
		t.Fatalf("details 应包含 missing_group_nos，得到 %s", raw)
	}
}

func TestOnlyOpenGroupFiltering(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 5)
	open, err := e.groupSvc.AdminCreateGroup(ctx, "开放", []int64{users[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	full, err := e.groupSvc.AdminCreateGroup(ctx, "满员",
		[]int64{users[1].ID, users[2].ID, users[3].ID, users[4].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.groupSvc.AdminSetLock(ctx, open.ID, true); err != nil {
		t.Fatal(err)
	}
	items, err := e.groupSvc.ListGroups(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == open.ID || item.ID == full.ID {
			t.Fatalf("only_open 不应包含锁定或满员小组: %+v", item)
		}
	}

	// 未锁定且未满员的小组应出现。
	extra := seedUser(t, e.db, "s100", "额外学生", model.RoleStudent, "StudentPass1!")
	another, err := e.groupSvc.AdminCreateGroup(ctx, "可加入", []int64{extra.ID})
	if err != nil {
		t.Fatal(err)
	}
	items, err = e.groupSvc.ListGroups(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if item.ID == another.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("only_open 应包含未锁定且未满员的小组")
	}
}

type staticProtector struct {
	protected map[int64]bool
}

func (p staticProtector) IsGroupProtectedTx(_ *gorm.DB, groupID int64) (bool, error) {
	return p.protected[groupID], nil
}

func TestGroupProtectorAllowsAdminMoveWhileBlockingUnlockAndDelete(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	users := seedStudents(t, e.db, 3)

	g1, err := e.groupSvc.AdminCreateGroup(ctx, "受保护组", []int64{users[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	g2, err := e.groupSvc.AdminCreateGroup(ctx, "目标组", []int64{users[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.groupSvc.AdminSetLock(ctx, g1.ID, true); err != nil {
		t.Fatal(err)
	}

	protectedSvc := service.NewGroupService(e.db, 4, staticProtector{protected: map[int64]bool{g1.ID: true}})

	if _, err := protectedSvc.AdminSetLock(ctx, g1.ID, false); err == nil {
		t.Fatal("受保护小组应禁止解锁")
	}
	if err := protectedSvc.LeaveGroup(ctx, users[0].ID); err == nil {
		t.Fatal("受保护小组应禁止学生退组")
	}
	if _, err := protectedSvc.JoinGroup(ctx, users[2].ID, &g1.ID, nil); err == nil {
		t.Fatal("受保护小组应禁止学生入组")
	}

	// 助教调人必须允许越过历史资源保护，以支撑 M3 批后调组。
	if err := protectedSvc.AdminMoveMember(ctx, users[0].ID, &g2.ID); err != nil {
		t.Fatalf("受保护小组应允许助教调人，得到错误: %v", err)
	}

	// 成员移空后，即便手动置 unlocked，受保护空组仍不可被删除。
	if err := e.db.Model(&model.LabGroup{}).Where("id = ?", g1.ID).Update("locked", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := protectedSvc.AdminDeleteGroup(ctx, g1.ID); err == nil {
		t.Fatal("受保护空组应禁止删除")
	}
}

func waitForLockWaiters(ctx context.Context, db *gorm.DB, want int64) error {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var count int64
		err := db.WithContext(ctx).Raw(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE state = 'active' AND wait_event_type = 'Lock' AND datname = current_database()`).
			Scan(&count).Error
		if err != nil {
			return err
		}
		if count >= want {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("等待 %d 个锁等待会话超时", want)
}
