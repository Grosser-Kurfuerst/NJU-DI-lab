package service

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// gradeEnv 在批阅夹具之上装配成绩导出服务。
type gradeEnv struct {
	*reviewEnv
	grades *GradeExportService
}

// newGradeEnv 构造成绩导出夹具。
func newGradeEnv(t *testing.T) *gradeEnv {
	t.Helper()
	base := newReviewEnv(t)
	return &gradeEnv{reviewEnv: base, grades: NewGradeExportService(base.db)}
}

// rosterStudent 是一名名册学生及其小组。
type rosterStudent struct {
	studentID string
	realName  string
	userID    int64
	groupID   int64
}

// seedRosterStudent 创建名册条目、账号、小组与成员关系（小组预期水印统一为 wm-a）。
func (e *gradeEnv) seedRosterStudent(t *testing.T, studentID, realName string, groupNo int) rosterStudent {
	t.Helper()
	now := time.Now()
	if err := e.db.Create(&model.CourseRoster{
		StudentID: studentID, RealName: realName, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("创建名册失败: %v", err)
	}
	user := model.User{
		StudentID: studentID, RealName: realName, Username: realName, PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := e.db.Create(&user).Error; err != nil {
		t.Fatalf("创建账号失败: %v", err)
	}
	group := model.LabGroup{GroupNo: groupNo, Name: fmt.Sprintf("第%d组", groupNo),
		ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&group).Error; err != nil {
		t.Fatalf("创建小组失败: %v", err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: group.ID, UserID: user.ID}).Error; err != nil {
		t.Fatalf("加入小组失败: %v", err)
	}
	return rosterStudent{studentID: studentID, realName: realName, userID: user.ID, groupID: group.ID}
}

// seedRosterOnly 只创建名册条目（未注册学生）。
func (e *gradeEnv) seedRosterOnly(t *testing.T, studentID, realName string) {
	t.Helper()
	now := time.Now()
	if err := e.db.Create(&model.CourseRoster{
		StudentID: studentID, RealName: realName, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("创建名册失败: %v", err)
	}
}

// submitFor 为指定小组完成一次离线提交。
func (e *gradeEnv) submitFor(t *testing.T, experimentID int64, student rosterStudent, csv string) int64 {
	t.Helper()
	up := e.upload(t)
	e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
	saved, err := e.store.SaveTemp(strings.NewReader(csv), 1<<20, ".csv", nil)
	if err != nil {
		t.Fatalf("写入 CSV 失败: %v", err)
	}
	up.OfflineCSV["tables_summary"] = saved
	dto, err := e.subs.Submit(e.ctx, student.userID, experimentID, student.groupID, up)
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	return dto.ID
}

// submitPureManualFor 为纯人工实验完成一次仅含报告与源码的提交。
func (e *gradeEnv) submitPureManualFor(t *testing.T, experimentID int64, student rosterStudent) int64 {
	t.Helper()
	up := e.upload(t)
	up.UsedEvalMode = ""
	up.Watermark = nil
	up.OfflineCSV = map[string]*filestore.Saved{}
	up.OfflineCSVName = map[string]string{}
	dto, err := e.subs.Submit(e.ctx, student.userID, experimentID, student.groupID, up)
	if err != nil {
		t.Fatalf("纯人工提交失败: %v", err)
	}
	return dto.ID
}

// judgeFor 触发评测并同步执行完成。
func (e *gradeEnv) judgeFor(t *testing.T, submissionID int64) {
	t.Helper()
	if _, err := e.svc.RunJudge(e.ctx, e.userID, true, submissionID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	e.runAll(t)
}

// rowByStudentID 按学号索引导出行。
func rowByStudentID(t *testing.T, data *GradeExportDTO) map[string]GradeRowDTO {
	t.Helper()
	out := make(map[string]GradeRowDTO, len(data.Rows))
	for _, row := range data.Rows {
		out[row.StudentID] = row
	}
	return out
}

// TestGradeExportCoversRosterStatuses 验证名册全状态、封顶公式与学生端三方一致。
func TestGradeExportCoversRosterStatuses(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)

	e.seedRosterOnly(t, "R001", "未注册同学")
	noGroup := e.seedRosterStudent(t, "R002", "未入组同学", 2)
	if err := e.db.Where("user_id = ?", noGroup.userID).Delete(&model.LabGroupMember{}).Error; err != nil {
		t.Fatal(err)
	}
	noSubmission := e.seedRosterStudent(t, "R003", "未提交同学", 3)
	notTested := e.seedRosterStudent(t, "R004", "未测试同学", 4)
	e.submitFor(t, exp.ID, notTested, tenTablesCSV())
	systemError := e.seedRosterStudent(t, "R005", "系统异常同学", 5)
	systemSub := e.submitFor(t, exp.ID, systemError, tenTablesCSV())
	if _, err := e.svc.RunJudge(e.ctx, e.userID, true, systemSub); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := e.queue.claimOne(e.ctx)
	if err != nil || !ok {
		t.Fatalf("领取失败: %v/%v", ok, err)
	}
	if err := e.queue.WriteOutcome(e.ctx, judgeOutcomeSystemError(claimed)); err != nil {
		t.Fatal(err)
	}
	pending := e.seedRosterStudent(t, "R006", "未批阅同学", 6)
	e.judgeFor(t, e.submitFor(t, exp.ID, pending, tenTablesCSV()))

	zero := e.seedRosterStudent(t, "R007", "已批零分同学", 7)
	e.setGroupWatermarks(t, zero.groupID, nil)
	zeroSub := e.submitFor(t, exp.ID, zero, "table_name,row_count\nonly_one,1\n")
	e.judgeFor(t, zeroSub)
	if _, err := e.review.Review(e.ctx, e.staffID(), zeroSub, reviewInput(1, 0, 0)); err != nil {
		t.Fatalf("零分批阅失败: %v", err)
	}

	adjusted := e.seedRosterStudent(t, "R008", "系数微调同学", 8)
	adjustedSub := e.submitFor(t, exp.ID, adjusted, tenTablesCSV())
	e.judgeFor(t, adjustedSub)
	if _, err := e.review.Review(e.ctx, e.staffID(), adjustedSub, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(5), ReviewComment: "表现良好",
		MemberAdjustments: map[string]model.MemberAdjustment{
			fmt.Sprintf("%d", adjusted.userID): {Weight: 0.8, Offset: -2},
		},
	}); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}

	// 多版本最高分：先低分后高分，正式版取高分并批阅。
	multi := e.seedRosterStudent(t, "R009", "多版本同学", 9)
	e.judgeFor(t, e.submitFor(t, exp.ID, multi, "table_name,row_count\nonly_one,1\n"))
	multiHigh := e.submitFor(t, exp.ID, multi, tenTablesCSV())
	e.judgeFor(t, multiHigh)
	if _, err := e.review.Review(e.ctx, e.staffID(), multiHigh, reviewInput(1, 20, 0)); err != nil {
		t.Fatalf("多版本批阅失败: %v", err)
	}

	data, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	rows := rowByStudentID(t, data)
	if len(rows) != 9 {
		t.Fatalf("应覆盖 9 条名册记录，实际 %d", len(rows))
	}
	expectStatus := map[string]string{
		"R001": GradeStatusUnregistered, "R002": GradeStatusNoGroup, "R003": GradeStatusNoSubmission,
		"R004": GradeStatusNotTested, "R005": GradeStatusSystemError, "R006": GradeStatusPending,
		"R007": GradeStatusReviewed, "R008": GradeStatusReviewed, "R009": GradeStatusReviewed,
	}
	for studentID, want := range expectStatus {
		if rows[studentID].Status != want {
			t.Fatalf("学号 %s 状态应为 %s，实际 %s", studentID, want, rows[studentID].Status)
		}
	}
	if rows["R001"].GroupNo != nil || rows["R001"].FinalScore != nil {
		t.Fatalf("未注册行不应有小组与成绩: %+v", rows["R001"])
	}
	if rows["R003"].AutoScore != nil || rows["R004"].AutoScore != nil || rows["R005"].AutoScore != nil {
		t.Fatal("未提交/未测试/系统异常不应输出客观分")
	}
	if rows["R006"].AutoScore == nil || *rows["R006"].AutoScore != 30 || rows["R006"].FinalScore != nil {
		t.Fatalf("未批阅应输出实时分且最终成绩留空: %+v", rows["R006"])
	}
	if rows["R007"].FinalScore == nil || *rows["R007"].FinalScore != 0 {
		t.Fatalf("已批零分应为 0 而非空: %+v", rows["R007"])
	}
	// (30+10+5)*0.8-2 = 34
	if rows["R008"].FinalScore == nil || *rows["R008"].FinalScore != 34 ||
		rows["R008"].Weight == nil || *rows["R008"].Weight != 0.8 {
		t.Fatalf("系数微调行不正确: %+v", rows["R008"])
	}
	if rows["R009"].FinalScore == nil || *rows["R009"].FinalScore != 50 ||
		rows["R009"].SubmissionID == nil || *rows["R009"].SubmissionID != multiHigh {
		t.Fatalf("多版本应取高分正式版 30+20=50: %+v", rows["R009"])
	}
	if rows[noSubmission.studentID].Status != GradeStatusNoSubmission {
		t.Fatalf("零提交小组应为未提交: %+v", rows[noSubmission.studentID])
	}

	// 三方一致：导出行、CSV、XLSX 与学生端个人成绩逐人核对。
	assertThreeWayConsistent(t, e, exp.ID, data, []rosterStudent{zero, adjusted, multi})

	// score_cap 非空时按封顶后再折算：min(45,40)*0.8-2 = 30
	cap := 40.0
	if err := e.db.Model(&model.Experiment{}).Where("id = ?", exp.ID).
		Update("score_cap", cap).Error; err != nil {
		t.Fatal(err)
	}
	capped, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatal(err)
	}
	cappedRows := rowByStudentID(t, capped)
	if cappedRows["R008"].FinalScore == nil || *cappedRows["R008"].FinalScore != 30 {
		t.Fatalf("封顶后应为 30，实际 %+v", cappedRows["R008"])
	}
	assertThreeWayConsistent(t, e, exp.ID, capped, []rosterStudent{zero, adjusted, multi})
}

// assertThreeWayConsistent 校验 CSV、XLSX 与学生端个人最终成绩逐人一致。
func assertThreeWayConsistent(t *testing.T, e *gradeEnv, experimentID int64,
	data *GradeExportDTO, students []rosterStudent) {
	t.Helper()
	csvBody, _, contentType, err := e.grades.Export(e.ctx, experimentID, GradeFormatCSV)
	if err != nil {
		t.Fatalf("导出 CSV 失败: %v", err)
	}
	if contentType != "text/csv; charset=utf-8" {
		t.Fatalf("CSV Content-Type 不正确: %s", contentType)
	}
	if !bytes.HasPrefix(csvBody, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("CSV 必须带 UTF-8 BOM")
	}
	reader := csv.NewReader(bytes.NewReader(csvBody[3:]))
	records, err := reader.ReadAll()
	if err != nil {
		t.Fatalf("解析 CSV 失败: %v", err)
	}
	if len(records) != len(data.Rows)+1 {
		t.Fatalf("CSV 行数应为表头 + %d 行，实际 %d", len(data.Rows), len(records))
	}
	csvByStudent := make(map[string][]string, len(records)-1)
	for _, record := range records[1:] {
		csvByStudent[record[0]] = record
	}

	xlsxBody, _, xlsxType, err := e.grades.Export(e.ctx, experimentID, GradeFormatXLSX)
	if err != nil {
		t.Fatalf("导出 XLSX 失败: %v", err)
	}
	if !strings.Contains(xlsxType, "spreadsheetml") {
		t.Fatalf("XLSX Content-Type 不正确: %s", xlsxType)
	}
	file, err := excelize.OpenReader(bytes.NewReader(xlsxBody))
	if err != nil {
		t.Fatalf("打开 XLSX 失败: %v", err)
	}
	defer func() { _ = file.Close() }()
	xlsxRows, err := file.GetRows(file.GetSheetName(0))
	if err != nil {
		t.Fatalf("读取 XLSX 失败: %v", err)
	}
	if len(xlsxRows) != len(records) {
		t.Fatalf("XLSX 行数应与 CSV 一致: %d vs %d", len(xlsxRows), len(records))
	}
	xlsxByStudent := make(map[string][]string, len(xlsxRows)-1)
	for _, row := range xlsxRows[1:] {
		xlsxByStudent[row[0]] = row
	}

	for i := range data.Rows {
		row := &data.Rows[i]
		want := gradeRowValues(row)
		if got := csvByStudent[row.StudentID]; !equalCells(got, want) {
			t.Fatalf("CSV 与导出行不一致（%s）: %v vs %v", row.StudentID, got, want)
		}
		if got := xlsxByStudent[row.StudentID]; !equalCells(got, want) {
			t.Fatalf("XLSX 与导出行不一致（%s）: %v vs %v", row.StudentID, got, want)
		}
	}
	progress, err := e.review.Progress(e.ctx, experimentID, "", "")
	if err != nil {
		t.Fatalf("读取批阅进度失败: %v", err)
	}
	progressByGroup := make(map[int64]GroupProgressDTO, len(progress.Groups))
	for _, group := range progress.Groups {
		progressByGroup[group.GroupID] = group
	}
	for _, student := range students {
		items, err := e.subs.GroupSubmissions(e.ctx, student.userID, &experimentID)
		if err != nil {
			t.Fatalf("读取学生端历史失败: %v", err)
		}
		if len(items) == 0 {
			t.Fatalf("学生 %s 应有提交历史", student.studentID)
		}
		row := rowByStudentID(t, data)[student.studentID]
		for _, item := range items {
			if !sameScore(item.MyFinalScore, row.FinalScore) {
				t.Fatalf("学生端与导出成绩不一致（%s）: %v vs %v",
					student.studentID, item.MyFinalScore, row.FinalScore)
			}
		}
		// MyGrades 与导出的最终分、生效客观分、来源与批阅时客观分逐项一致。
		grades, err := e.subs.MyGrades(e.ctx, student.userID, &experimentID)
		if err != nil {
			t.Fatalf("读取学生个人成绩失败: %v", err)
		}
		if row.Status == GradeStatusReviewed {
			if len(grades) != 1 {
				t.Fatalf("已批阅学生 %s 应有 1 条个人成绩: %+v", student.studentID, grades)
			}
			grade := grades[0]
			if !sameScore(grade.FinalScore, row.FinalScore) || !sameScore(grade.AutoScore, row.AutoScore) ||
				!sameInt64Ptr(grade.AutoSourceSubmissionID, row.AutoSourceSubmissionID) ||
				!sameScore(grade.GradedAutoScore, row.GradedAutoScore) {
				t.Fatalf("个人成绩与导出一致性不满足（%s）: %+v vs %+v", student.studentID, grade, row)
			}
		} else if len(grades) != 0 {
			t.Fatalf("未批阅学生 %s 不应有个人成绩: %+v", student.studentID, grades)
		}
		// 所属小组进度与导出的生效客观分、来源、批阅时客观分一致（同一正式版时）。
		ownerGroupID := student.groupID
		if len(grades) == 1 {
			ownerGroupID = grades[0].GroupID
		}
		group, ok := progressByGroup[ownerGroupID]
		if !ok {
			t.Fatalf("进度总览缺少小组 %d", ownerGroupID)
		}
		if group.FinalSubmission == nil || row.SubmissionID == nil ||
			group.FinalSubmission.ID != *row.SubmissionID {
			continue
		}
		if !sameScore(group.EffectiveAutoScore, row.AutoScore) ||
			!sameInt64Ptr(group.EffectiveAutoSourceID, row.AutoSourceSubmissionID) ||
			!sameScore(group.FinalSubmission.GradedAutoScore, row.GradedAutoScore) {
			t.Fatalf("进度页生效客观分与导出不一致（%s）: %+v vs %+v", student.studentID, group, row)
		}
	}
}

// equalCells 比较单元格文本（XLSX 空单元格可能被省略）。
func equalCells(got, want []string) bool {
	for i := range want {
		gotValue := ""
		if i < len(got) {
			gotValue = got[i]
		}
		if gotValue != want[i] {
			return false
		}
	}
	return true
}

// sameScore 比较可空分值。
func sameScore(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// TestGradeExportOwnershipAfterMove 验证批后调组并裁定保留原组时导出仍归原组成绩。
func TestGradeExportOwnershipAfterMove(t *testing.T) {
	s := setupOwnershipConflict(t)
	e := &gradeEnv{reviewEnv: s.env, grades: NewGradeExportService(s.env.db)}
	// 名册补入该学生，便于按名册核对。
	e.seedRosterOnly(t, s.studentID, "张三")
	if _, err := e.review.SetFinal(e.ctx, s.groupAFirstSub, []ConflictResolution{
		{StudentID: s.studentID, OwnerGroupID: s.groupB},
	}); err != nil {
		t.Fatalf("裁定保留原组失败: %v", err)
	}

	data, err := e.grades.Rows(e.ctx, s.experimentID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	row := rowByStudentID(t, data)[s.studentID]
	if row.Status != GradeStatusReviewed || row.FinalScore == nil || *row.FinalScore != 50 {
		t.Fatalf("应归 B 组已批阅成绩 50: %+v", row)
	}
	if row.SubmissionID == nil || *row.SubmissionID != s.groupBSub {
		t.Fatalf("归属提交应为 B 组: %+v", row)
	}
	items, err := e.subs.GroupSubmissions(e.ctx, s.studentUser, &s.experimentID)
	if err != nil || len(items) == 0 {
		t.Fatalf("学生端应有历史: %v %+v", err, items)
	}
	for _, item := range items {
		if !sameScore(item.MyFinalScore, row.FinalScore) {
			t.Fatalf("学生端与导出应一致: %v vs %v", item.MyFinalScore, row.FinalScore)
		}
	}
}

// TestGradeExportRejectsDuplicateOwnership 验证导出前复核双归属并返回 40911。
func TestGradeExportRejectsDuplicateOwnership(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	student := e.seedRosterStudent(t, "R101", "双归属同学", 2)
	firstSub := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, firstSub)
	if _, err := e.review.Review(e.ctx, e.staffID(), firstSub, reviewInput(1, 10, 0)); err != nil {
		t.Fatal(err)
	}
	// 人为制造第二组也已批阅且含同一学号（模拟历史脏数据）。
	other := e.seedRosterStudent(t, "R102", "另一同学", 3)
	otherSub := e.submitFor(t, exp.ID, other, tenTablesCSV())
	e.judgeFor(t, otherSub)
	if _, err := e.review.Review(e.ctx, e.staffID(), otherSub, reviewInput(1, 10, 0)); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec(
		"UPDATE submissions SET member_snapshot = (member_snapshot || ?::jsonb) WHERE id = ?",
		fmt.Sprintf(`[{"user_id":%d,"student_id":%q,"real_name":"双归属同学","weight":1,"offset":0}]`,
			student.userID, student.studentID), otherSub).Error; err != nil {
		t.Fatal(err)
	}

	_, err := e.grades.Rows(e.ctx, exp.ID)
	appErr := asAppError(t, err, response.CodeOwnershipDuplicate)
	details, ok := appErr.Details.(map[string]any)
	if !ok {
		t.Fatalf("应带冲突明细: %+v", appErr.Details)
	}
	conflicts, ok := details["conflicts"].([]OwnershipConflict)
	if !ok || len(conflicts) != 2 {
		t.Fatalf("应列出两个小组的归属: %+v", details["conflicts"])
	}
	if _, _, _, err := e.grades.Export(e.ctx, exp.ID, GradeFormatCSV); err == nil {
		t.Fatal("双归属时导出必须中断")
	}
}

// TestGradeExportFormatValidation 校验非法格式与不存在实验。
func TestGradeExportFormatValidation(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	if _, _, _, err := e.grades.Export(e.ctx, exp.ID, "pdf"); err == nil {
		t.Fatal("非法格式应报错")
	}
	if _, err := e.grades.Rows(e.ctx, 999999); err == nil {
		t.Fatal("不存在实验应报错")
	}
	body, name, _, err := e.grades.Export(e.ctx, exp.ID, "")
	if err != nil || len(body) == 0 || !strings.HasSuffix(name, ".csv") {
		t.Fatalf("缺省格式应为 CSV: %v %q", err, name)
	}
}

// TestGradeExportPureManualStatuses 验证纯人工实验已提交未批阅归「未批阅」并输出实时客观分。
func TestGradeExportPureManualStatuses(t *testing.T) {
	e := newGradeEnv(t)
	exp, err := e.exps.Create(e.ctx, ExperimentInput{
		Category: "阶段四", Title: "纯人工导出", EvalMode: model.EvalModeBoth,
		AutoMaxScore: 0, ManualMaxScore: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending := e.seedRosterStudent(t, "P001", "纯人工待批", 2)
	reviewed := e.seedRosterStudent(t, "P002", "纯人工已批", 3)
	noSubmission := e.seedRosterStudent(t, "P003", "纯人工未交", 4)

	pendingSub := e.submitPureManualFor(t, exp.ID, pending)
	reviewedSub := e.submitPureManualFor(t, exp.ID, reviewed)
	if _, err := e.review.Review(e.ctx, e.staffID(), reviewedSub, reviewInput(0, 80, 5)); err != nil {
		t.Fatalf("纯人工批阅失败: %v", err)
	}

	data, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	rows := rowByStudentID(t, data)
	pendingRow := rows[pending.studentID]
	if pendingRow.Status != GradeStatusPending {
		t.Fatalf("纯人工已提交未批阅应为未批阅，实际 %s", pendingRow.Status)
	}
	if pendingRow.AutoScore == nil || *pendingRow.AutoScore != 0 || pendingRow.FinalScore != nil {
		t.Fatalf("应输出实时客观分 0 且最终成绩留空: %+v", pendingRow)
	}
	if pendingRow.SubmissionID == nil || *pendingRow.SubmissionID != pendingSub {
		t.Fatalf("应关联该提交: %+v", pendingRow)
	}
	reviewedRow := rows[reviewed.studentID]
	if reviewedRow.Status != GradeStatusReviewed || reviewedRow.FinalScore == nil || *reviewedRow.FinalScore != 85 {
		t.Fatalf("纯人工已批阅应为 85: %+v", reviewedRow)
	}
	if rows[noSubmission.studentID].Status != GradeStatusNoSubmission {
		t.Fatalf("零提交仍应为未提交: %+v", rows[noSubmission.studentID])
	}
	// 进度页同样把纯人工未批阅归入待批阅。
	progress, err := e.review.Progress(e.ctx, exp.ID, ProgressFilterPendingReview, "")
	if err != nil || len(progress.Groups) != 1 || progress.Groups[0].GroupID != pending.groupID {
		t.Fatalf("纯人工未批阅应归入待批阅: %v %+v", err, progress)
	}
	assertThreeWayConsistent(t, e, exp.ID, data, []rosterStudent{reviewed})
}

// sameInt64Ptr 比较可空整数 ID。
func sameInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// mapByStudent 按首列（学号）索引导出的字符串行。
func mapByStudent(rows [][]string) map[string][]string {
	out := make(map[string][]string, len(rows))
	for _, row := range rows {
		if len(row) > 0 {
			out[row[0]] = row
		}
	}
	return out
}

// markReviewedWithSnapshot 直接写入已批阅正式版与完整成员快照（模拟存量已批阅记录，不经过 Review 流程）。
func (e *gradeEnv) markReviewedWithSnapshot(t *testing.T, submissionID int64,
	graded, manual, bonus float64, snapshot []model.MemberSnapshot) {
	t.Helper()
	var sub model.Submission
	if err := e.db.First(&sub, submissionID).Error; err != nil {
		t.Fatalf("读取提交失败: %v", err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("序列化成员快照失败: %v", err)
	}
	err = e.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Submission{}).
			Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", sub.ExperimentID, sub.GroupID).
			Update("is_final", false).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Submission{}).Where("id = ?", submissionID).Updates(map[string]any{
			"is_final": true, "final_manual_selected": true, "reviewed_at": time.Now(),
			"graded_auto_score": graded, "manual_score": manual, "bonus_score": bonus,
		}).Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE submissions SET member_snapshot = ?::jsonb WHERE id = ?",
			string(raw), submissionID).Error
	})
	if err != nil {
		t.Fatalf("写入已批阅正式版失败: %v", err)
	}
}

// TestGradeExportFifteenColumns 独立断言 CSV/XLSX 的 15 列表头、顺序与关键单元格，
// 期望表头与单元格均为独立字面量，不复用 gradeRowValues 生成。
func TestGradeExportFifteenColumns(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	reviewed := e.seedRosterStudent(t, "S101", "已批阅甲", 2)
	pending := e.seedRosterStudent(t, "S102", "未批阅乙", 3)
	notTested := e.seedRosterStudent(t, "S103", "未测丙", 4)

	// 已批阅：同组两版，vA 批阅时 30 分、vB 更高 60 分 → 生效客观分 60（来源 vB），批阅时 30。
	reviewedA := e.submitFor(t, exp.ID, reviewed, tenTablesCSV())
	e.judgeFor(t, reviewedA)
	reviewedB := e.submitFor(t, exp.ID, reviewed, tenTablesCSV())
	e.judgeFor(t, reviewedB)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", reviewedB).Error; err != nil {
		t.Fatal(err)
	}
	// 批阅 vA（客观 30，主观 10，加分 5）→ 最终 60+10+5=75。
	if _, err := e.review.Review(e.ctx, e.staffID(), reviewedA, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(5),
		ReviewComment: "完成度良好",
	}); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	pendingSub := e.submitFor(t, exp.ID, pending, tenTablesCSV())
	e.judgeFor(t, pendingSub)
	notTestedSub := e.submitFor(t, exp.ID, notTested, tenTablesCSV())

	data, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	rows := rowByStudentID(t, data)
	got := rows["S101"]
	if got.Status != GradeStatusReviewed ||
		!sameScore(got.AutoScore, scorePtr(60)) ||
		!sameInt64Ptr(got.AutoSourceSubmissionID, &reviewedB) ||
		!sameScore(got.GradedAutoScore, scorePtr(30)) ||
		!sameScore(got.FinalScore, scorePtr(75)) {
		t.Fatalf("已批阅行分值不正确: %+v", got)
	}
	if pendingRow := rows["S102"]; pendingRow.Status != GradeStatusPending ||
		!sameScore(pendingRow.AutoScore, scorePtr(30)) ||
		!sameInt64Ptr(pendingRow.AutoSourceSubmissionID, &pendingSub) ||
		pendingRow.GradedAutoScore != nil || pendingRow.FinalScore != nil {
		t.Fatalf("未批阅行分值不正确: %+v", pendingRow)
	}
	if notTestedRow := rows["S103"]; notTestedRow.Status != GradeStatusNotTested ||
		notTestedRow.AutoScore != nil || notTestedRow.AutoSourceSubmissionID != nil ||
		notTestedRow.GradedAutoScore != nil || notTestedRow.FinalScore != nil ||
		notTestedRow.SubmissionID == nil || *notTestedRow.SubmissionID != notTestedSub {
		t.Fatalf("未测试行应保留提交 ID 且分值为空: %+v", notTestedRow)
	}

	header := []string{
		"学号", "姓名", "状态", "小组号", "小组名", "提交ID",
		"客观分", "客观分来源提交ID", "批阅时客观分",
		"主观分", "加分", "个人权重", "个人加减分", "个人最终成绩", "评语",
	}
	csvBody, _, _, err := e.grades.Export(e.ctx, exp.ID, GradeFormatCSV)
	if err != nil {
		t.Fatalf("导出 CSV 失败: %v", err)
	}
	if !bytes.HasPrefix(csvBody, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("CSV 必须带 UTF-8 BOM")
	}
	records, err := csv.NewReader(bytes.NewReader(csvBody[3:])).ReadAll()
	if err != nil {
		t.Fatalf("解析 CSV 失败: %v", err)
	}
	if len(records[0]) != 15 || !equalCells(records[0], header) {
		t.Fatalf("CSV 表头应为 15 列且顺序一致: %v", records[0])
	}
	csvByStudent := mapByStudent(records[1:])
	csvReviewed := csvByStudent["S101"]
	if len(csvReviewed) != 15 || csvReviewed[6] != "60.00" ||
		csvReviewed[7] != strconv.FormatInt(reviewedB, 10) || csvReviewed[8] != "30.00" ||
		csvReviewed[9] != "10.00" || csvReviewed[10] != "5.00" ||
		csvReviewed[13] != "75.00" || csvReviewed[14] != "完成度良好" {
		t.Fatalf("CSV 已批阅行单元格不正确: %v", csvReviewed)
	}
	csvPending := csvByStudent["S102"]
	if csvPending[6] != "30.00" || csvPending[7] != strconv.FormatInt(pendingSub, 10) ||
		csvPending[8] != "" || csvPending[13] != "" {
		t.Fatalf("CSV 未批阅行单元格不正确: %v", csvPending)
	}
	csvNotTested := csvByStudent["S103"]
	if csvNotTested[6] != "" || csvNotTested[7] != "" || csvNotTested[8] != "" || csvNotTested[13] != "" {
		t.Fatalf("CSV 未测试行分值应为空: %v", csvNotTested)
	}

	xlsxBody, _, _, err := e.grades.Export(e.ctx, exp.ID, GradeFormatXLSX)
	if err != nil {
		t.Fatalf("导出 XLSX 失败: %v", err)
	}
	file, err := excelize.OpenReader(bytes.NewReader(xlsxBody))
	if err != nil {
		t.Fatalf("打开 XLSX 失败: %v", err)
	}
	defer func() { _ = file.Close() }()
	xlsxRows, err := file.GetRows(file.GetSheetName(0))
	if err != nil {
		t.Fatalf("读取 XLSX 失败: %v", err)
	}
	if len(xlsxRows) != len(records) {
		t.Fatalf("XLSX 行数应与 CSV 一致: %d vs %d", len(xlsxRows), len(records))
	}
	if len(xlsxRows[0]) != 15 || !equalCells(xlsxRows[0], header) {
		t.Fatalf("XLSX 表头应为 15 列且顺序一致: %v", xlsxRows[0])
	}
	xlsxReviewed := mapByStudent(xlsxRows[1:])["S101"]
	if len(xlsxReviewed) != 15 || xlsxReviewed[6] != "60.00" ||
		xlsxReviewed[7] != strconv.FormatInt(reviewedB, 10) || xlsxReviewed[8] != "30.00" ||
		xlsxReviewed[13] != "75.00" || xlsxReviewed[14] != "完成度良好" {
		t.Fatalf("XLSX 已批阅行单元格不正确: %v", xlsxReviewed)
	}
	assertThreeWayConsistent(t, e, exp.ID, data, []rosterStudent{reviewed, pending, notTested})
}

// TestGradeExportUnreviewedManualSelectionConsistency 验证未批阅正式版手动指定未测/低分/高分版本时，
// 进度总览与导出采用一致的组最高候选与生效客观分。
func TestGradeExportUnreviewedManualSelectionConsistency(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	student := e.seedRosterStudent(t, "M101", "手动选版", 2)
	v1 := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, v1)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", v1).Error; err != nil {
		t.Fatal(err)
	}
	v2 := e.submitFor(t, exp.ID, student, tenTablesCSV())
	v3 := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, v3)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 20 WHERE id = ?", v3).Error; err != nil {
		t.Fatal(err)
	}
	expectProgress := func(wantEffective *float64, wantSource *int64) {
		t.Helper()
		progress, err := e.review.Progress(e.ctx, exp.ID, "", "")
		if err != nil {
			t.Fatalf("读取进度失败: %v", err)
		}
		var group *GroupProgressDTO
		for i := range progress.Groups {
			if progress.Groups[i].GroupID == student.groupID {
				group = &progress.Groups[i]
			}
		}
		if group == nil {
			t.Fatalf("进度缺少小组 %d", student.groupID)
		}
		if !sameScore(group.BestAutoScore, scorePtr(60)) ||
			!sameInt64Ptr(group.BestAutoSubmissionID, idPtr(v1)) ||
			!sameScore(group.EffectiveAutoScore, wantEffective) ||
			!sameInt64Ptr(group.EffectiveAutoSourceID, wantSource) {
			t.Fatalf("进度候选/生效分不符: best=%v/%v effective=%v/%v",
				group.BestAutoScore, group.BestAutoSubmissionID,
				group.EffectiveAutoScore, group.EffectiveAutoSourceID)
		}
	}
	rowOf := func() GradeRowDTO {
		t.Helper()
		data, err := e.grades.Rows(e.ctx, exp.ID)
		if err != nil {
			t.Fatalf("导出失败: %v", err)
		}
		return rowByStudentID(t, data)["M101"]
	}

	// 手动指定未测 v2：生效分为空，进度仍保留组最高候选 60（v1）。
	if _, err := e.review.SetFinal(e.ctx, v2, nil); err != nil {
		t.Fatal(err)
	}
	expectProgress(nil, nil)
	if row := rowOf(); row.Status != GradeStatusNotTested || row.SubmissionID == nil || *row.SubmissionID != v2 ||
		row.AutoScore != nil || row.AutoSourceSubmissionID != nil ||
		row.GradedAutoScore != nil || row.FinalScore != nil {
		t.Fatalf("手动指定未测版导出行应生效分为空: %+v", row)
	}

	// 手动指定低分 v3（20）：进度与导出均采用组最高候选 60（v1）。
	if _, err := e.review.SetFinal(e.ctx, v3, nil); err != nil {
		t.Fatal(err)
	}
	expectProgress(scorePtr(60), idPtr(v1))
	if row := rowOf(); row.Status != GradeStatusPending || row.SubmissionID == nil || *row.SubmissionID != v3 ||
		!sameScore(row.AutoScore, scorePtr(60)) || !sameInt64Ptr(row.AutoSourceSubmissionID, idPtr(v1)) ||
		row.GradedAutoScore != nil || row.FinalScore != nil {
		t.Fatalf("手动指定低分版应采用一致的组最高候选 60: %+v", row)
	}

	// 手动指定高分 v1（60）：来源为自身。
	if _, err := e.review.SetFinal(e.ctx, v1, nil); err != nil {
		t.Fatal(err)
	}
	expectProgress(scorePtr(60), idPtr(v1))
	if row := rowOf(); !sameScore(row.AutoScore, scorePtr(60)) ||
		!sameInt64Ptr(row.AutoSourceSubmissionID, idPtr(v1)) {
		t.Fatalf("手动指定高分版来源应为自身: %+v", row)
	}
}

// TestGradeExportLegacyReviewedScoring 验证存量已批阅记录无需任何新操作即按
// 「截止前最高有效客观分 60」与「批阅时客观分 40」较大值取 60，总评 60+30=90；
// 不按实验状态过滤（归档实验同样生效），并核对导出、学生端与进度三方一致。
func TestGradeExportLegacyReviewedScoring(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	student := rosterStudent{studentID: "1001", realName: "张三", userID: e.userID, groupID: e.groupID}
	e.seedRosterOnly(t, "1001", "张三")
	legacyFinal := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, legacyFinal)
	e.markReviewedWithSnapshot(t, legacyFinal, 40, 30, 0, []model.MemberSnapshot{
		{UserID: e.userID, StudentID: "1001", RealName: "张三", Weight: 1, Offset: 0},
	})
	higher := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, higher)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", higher).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec("UPDATE experiments SET archived = TRUE WHERE id = ?", exp.ID).Error; err != nil {
		t.Fatal(err)
	}

	data, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	row := rowByStudentID(t, data)["1001"]
	if row.Status != GradeStatusReviewed || row.SubmissionID == nil || *row.SubmissionID != legacyFinal ||
		!sameScore(row.AutoScore, scorePtr(60)) || !sameInt64Ptr(row.AutoSourceSubmissionID, idPtr(higher)) ||
		!sameScore(row.GradedAutoScore, scorePtr(40)) || !sameScore(row.FinalScore, scorePtr(90)) {
		t.Fatalf("存量已批阅记录应直接按 60+30=90 计算: %+v", row)
	}
	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || !sameScore(grades[0].FinalScore, scorePtr(90)) ||
		!sameScore(grades[0].AutoScore, scorePtr(60)) ||
		!sameInt64Ptr(grades[0].AutoSourceSubmissionID, idPtr(higher)) ||
		!sameScore(grades[0].GradedAutoScore, scorePtr(40)) {
		t.Fatalf("存量记录学生端应为 90 且带来源: %v %+v", err, grades)
	}
	progress, err := e.review.Progress(e.ctx, exp.ID, "", "")
	if err != nil || len(progress.Groups) != 1 {
		t.Fatalf("读取进度失败: %v %+v", err, progress)
	}
	group := progress.Groups[0]
	if !sameScore(group.BestAutoScore, scorePtr(60)) || !sameInt64Ptr(group.BestAutoSubmissionID, idPtr(higher)) ||
		!sameScore(group.EffectiveAutoScore, scorePtr(60)) || !sameInt64Ptr(group.EffectiveAutoSourceID, idPtr(higher)) {
		t.Fatalf("进度应展示最高 60 与来源 %d: %+v", higher, group)
	}
	assertThreeWayConsistent(t, e, exp.ID, data, []rosterStudent{student})
}

// TestGradeExportObjectiveUsesReviewedGroupAfterMove 验证批后调组学生按原成绩所属小组取最高客观分，
// 绝不取新组更高分。
func TestGradeExportObjectiveUsesReviewedGroupAfterMove(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	original := rosterStudent{studentID: "1001", realName: "张三", userID: e.userID, groupID: e.groupID}
	e.seedRosterOnly(t, "1001", "张三")
	vReviewed := e.submitFor(t, exp.ID, original, tenTablesCSV())
	e.judgeFor(t, vReviewed)
	if _, err := e.review.Review(e.ctx, e.staffID(), vReviewed, reviewInput(1, 10, 0)); err != nil {
		t.Fatalf("批阅失败: %v", err)
	}
	vHigh := e.submitFor(t, exp.ID, original, tenTablesCSV())
	e.judgeFor(t, vHigh)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 60 WHERE id = ?", vHigh).Error; err != nil {
		t.Fatal(err)
	}
	// 新组另一名学生评测得 90 分，随后把张三调入新组。
	newGroupStudent := e.seedRosterStudent(t, "N201", "新组同学", 2)
	newGroupSub := e.submitFor(t, exp.ID, newGroupStudent, tenTablesCSV())
	e.judgeFor(t, newGroupSub)
	if err := e.db.Exec("UPDATE submissions SET auto_score = 90 WHERE id = ?", newGroupSub).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.LabGroupMember{}).Where("user_id = ?", e.userID).
		Update("group_id", newGroupStudent.groupID).Error; err != nil {
		t.Fatal(err)
	}

	grades, err := e.subs.MyGrades(e.ctx, e.userID, &exp.ID)
	if err != nil || len(grades) != 1 || !sameScore(grades[0].FinalScore, scorePtr(70)) ||
		!sameScore(grades[0].AutoScore, scorePtr(60)) ||
		!sameInt64Ptr(grades[0].AutoSourceSubmissionID, idPtr(vHigh)) {
		t.Fatalf("调组后应按原组最高 60 计算 70，不取新组 90: %v %+v", err, grades)
	}
	data, err := e.grades.Rows(e.ctx, exp.ID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	rows := rowByStudentID(t, data)
	if row := rows["1001"]; row.Status != GradeStatusReviewed || !sameScore(row.FinalScore, scorePtr(70)) ||
		!sameScore(row.AutoScore, scorePtr(60)) || !sameInt64Ptr(row.AutoSourceSubmissionID, idPtr(vHigh)) {
		t.Fatalf("导出应按原组最高 60 计算 70: %+v", row)
	}
	if other := rows["N201"]; other.Status != GradeStatusPending || !sameScore(other.AutoScore, scorePtr(90)) {
		t.Fatalf("新组同学未批阅应按新组 90 输出: %+v", other)
	}
}

// TestGradeExportRejectsCorruptReviewedRecords 验证导出遇到损坏的已批阅记录或
// 快照学号与用户 ID 不一致时显式报错，不静默降级或空指针解引用。
func TestGradeExportRejectsCorruptReviewedRecords(t *testing.T) {
	t.Run("缺少批阅时客观分", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		student := e.seedRosterStudent(t, "C101", "损坏甲", 2)
		sub := e.submitFor(t, exp.ID, student, tenTablesCSV())
		e.judgeFor(t, sub)
		if _, err := e.review.Review(e.ctx, e.staffID(), sub, reviewInput(1, 10, 0)); err != nil {
			t.Fatal(err)
		}
		if err := e.db.Exec("UPDATE submissions SET graded_auto_score = NULL WHERE id = ?", sub).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := e.grades.Rows(e.ctx, exp.ID); err == nil {
			t.Fatal("损坏的已批阅记录导出必须报错")
		}
	})
	t.Run("快照学号与用户不一致", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		student := e.seedRosterStudent(t, "C102", "损坏乙", 2)
		sub := e.submitFor(t, exp.ID, student, tenTablesCSV())
		e.judgeFor(t, sub)
		if _, err := e.review.Review(e.ctx, e.staffID(), sub, reviewInput(1, 10, 0)); err != nil {
			t.Fatal(err)
		}
		otherUser := e.newOtherStudent(t)
		if err := e.db.Exec(
			"UPDATE submissions SET member_snapshot = jsonb_set(member_snapshot, '{0,user_id}', to_jsonb(?::bigint)) WHERE id = ?",
			otherUser, sub).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := e.grades.Rows(e.ctx, exp.ID); err == nil {
			t.Fatal("StudentID 与 UserID 不一致时导出必须显式报错")
		}
	})
	t.Run("同组两名成员快照互换用户 ID", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		first := e.seedRosterStudent(t, "C103", "互换甲", 2)
		now := time.Now()
		if err := e.db.Create(&model.CourseRoster{
			StudentID: "C104", RealName: "互换乙", CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		secondUser := model.User{
			StudentID: "C104", RealName: "互换乙", Username: "互换乙", PasswordHash: strPtr("hash"),
			AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := e.db.Create(&secondUser).Error; err != nil {
			t.Fatal(err)
		}
		if err := e.db.Create(&model.LabGroupMember{GroupID: first.groupID, UserID: secondUser.ID}).Error; err != nil {
			t.Fatal(err)
		}
		sub := e.submitFor(t, exp.ID, first, tenTablesCSV())
		e.judgeFor(t, sub)
		if _, err := e.review.Review(e.ctx, e.staffID(), sub, ReviewInput{
			ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(0),
			MemberAdjustments: map[string]model.MemberAdjustment{
				fmt.Sprintf("%d", first.userID):  {Weight: 1, Offset: 0},
				fmt.Sprintf("%d", secondUser.ID): {Weight: 0.5, Offset: 0},
			},
		}); err != nil {
			t.Fatalf("批阅失败: %v", err)
		}
		// 互换两名成员的 user_id：若只按 student_id 建归属索引，两者仍都能命中对方条目而不报错。
		swapped := fmt.Sprintf(
			`[{"user_id":%d,"student_id":"C103","real_name":"互换甲","weight":1,"offset":0},`+
				`{"user_id":%d,"student_id":"C104","real_name":"互换乙","weight":0.5,"offset":0}]`,
			secondUser.ID, first.userID)
		if err := e.db.Exec("UPDATE submissions SET member_snapshot = ?::jsonb WHERE id = ?",
			swapped, sub).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := e.grades.Rows(e.ctx, exp.ID); err == nil ||
			!strings.Contains(err.Error(), "成员快照学号与用户 ID 不一致") {
			t.Fatalf("成员快照互换 user_id 时导出必须显式报错，实际 %v", err)
		}
	})
	t.Run("快照学号指向不存在的账号", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		student := e.seedRosterStudent(t, "C105", "悬空学号", 2)
		sub := e.submitFor(t, exp.ID, student, tenTablesCSV())
		e.judgeFor(t, sub)
		if _, err := e.review.Review(e.ctx, e.staffID(), sub, reviewInput(1, 10, 0)); err != nil {
			t.Fatal(err)
		}
		// 保留真实 user_id，把 student_id 改为不存在的学号：仅校验单向时会被漏过。
		if err := e.db.Exec(
			"UPDATE submissions SET member_snapshot = jsonb_set(member_snapshot, '{0,student_id}', to_jsonb(?::text)) WHERE id = ?",
			"GHOST-9999", sub).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := e.grades.Rows(e.ctx, exp.ID); err == nil ||
			!strings.Contains(err.Error(), "成员快照学号与用户 ID 不一致") {
			t.Fatalf("快照学号指向不存在账号时导出必须显式报错，实际 %v", err)
		}
	})
}

// submitUpdateFor 以指定学生与基准完成一次增量提交（按需替换材料）。
func (e *gradeEnv) submitUpdateFor(t *testing.T, experimentID int64, student rosterStudent,
	baseID int64, mutate func(up *SubmissionUpload)) int64 {
	t.Helper()
	up := e.incrementalUpload(baseID)
	if mutate != nil {
		mutate(up)
	}
	dto, err := e.subs.Submit(e.ctx, student.userID, experimentID, student.groupID, up)
	if err != nil {
		t.Fatalf("增量提交失败: %v", err)
	}
	return dto.ID
}

// TestIncrementalAndSeparateScoringJointRegression 联合回归第 3 项增量继承与第 6 项主客观分离计分：
// v1 已批阅 20 → v2 更新 CSV 评测得 60（生效 60/来源 v2）→ v3 基于 v2 仅更新报告继承 60（生效 60/来源 v3）
// → v2 重测降为 0（生效仍 60/来源 v3）→ v3 重测降为 0（生效回落 20/来源 v1）；
// 全过程 v1 保持正式版且主观分/评语不变，学生成绩、批阅进度与导出成绩一致。
func TestIncrementalAndSeparateScoringJointRegression(t *testing.T) {
	e := newGradeEnv(t)
	exp := e.offlineExperiment(t)
	student := e.seedRosterStudent(t, "J001", "联合回归", 2)

	v1 := e.submitFor(t, exp.ID, student, tenTablesCSV())
	e.judgeFor(t, v1)
	e.setAutoScore(t, v1, 20)
	if _, err := e.review.Review(e.ctx, e.staffID(), v1, ReviewInput{
		ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(0),
		ReviewComment: "v1 评语",
	}); err != nil {
		t.Fatalf("批阅 v1 失败: %v", err)
	}
	baseTime := time.Now().Add(-time.Hour).Truncate(time.Microsecond)

	verify := func(label string, wantEffective float64, wantSource int64, wantFinal float64) {
		t.Helper()
		storedV1 := e.reloadSubmission(t, v1)
		if !storedV1.IsFinal || storedV1.GradedAutoScore == nil || *storedV1.GradedAutoScore != 20 ||
			storedV1.GradedRunSeq == nil || *storedV1.GradedRunSeq != 1 ||
			storedV1.ManualScore == nil || *storedV1.ManualScore != 10 ||
			storedV1.ReviewComment != "v1 评语" {
			t.Fatalf("%s: v1 正式版与批阅字段不得改变: %+v", label, storedV1)
		}
		group := e.groupProgress(t, exp.ID, student.groupID)
		if group.FinalSubmission == nil || group.FinalSubmission.ID != v1 ||
			group.ReviewStatus != ReviewStatusReviewed ||
			group.BestAutoScore == nil || *group.BestAutoScore != wantEffective ||
			group.BestAutoSubmissionID == nil || *group.BestAutoSubmissionID != wantSource ||
			group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != wantEffective ||
			group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != wantSource {
			t.Fatalf("%s: 进度客观分应为 %v/#%d，实际 %+v", label, wantEffective, wantSource, group)
		}
		grades, err := e.subs.MyGrades(e.ctx, student.userID, &exp.ID)
		if err != nil || len(grades) != 1 || grades[0].FinalScore == nil || *grades[0].FinalScore != wantFinal ||
			grades[0].AutoScore == nil || *grades[0].AutoScore != wantEffective ||
			grades[0].AutoSourceSubmissionID == nil || *grades[0].AutoSourceSubmissionID != wantSource ||
			grades[0].GradedAutoScore == nil || *grades[0].GradedAutoScore != 20 {
			t.Fatalf("%s: 学生成绩应为 final=%v effective=%v source=%d，实际 %v %+v",
				label, wantFinal, wantEffective, wantSource, err, grades)
		}
		items, err := e.subs.GroupSubmissions(e.ctx, student.userID, &exp.ID)
		if err != nil || len(items) == 0 {
			t.Fatalf("%s: 读取提交历史失败: %v %+v", label, err, items)
		}
		for i := range items {
			if items[i].MyFinalScore == nil || *items[i].MyFinalScore != wantFinal {
				t.Fatalf("%s: 历史每行个人最终成绩均应为 %v: %+v", label, wantFinal, items[i])
			}
		}
		data, err := e.grades.Rows(e.ctx, exp.ID)
		if err != nil {
			t.Fatalf("%s: 导出失败: %v", label, err)
		}
		row := rowByStudentID(t, data)[student.studentID]
		if row.Status != GradeStatusReviewed || !sameScore(row.AutoScore, scorePtr(wantEffective)) ||
			!sameInt64Ptr(row.AutoSourceSubmissionID, &wantSource) ||
			!sameScore(row.GradedAutoScore, scorePtr(20)) ||
			!sameScore(row.FinalScore, scorePtr(wantFinal)) ||
			!sameInt64Ptr(row.SubmissionID, &v1) || row.ReviewComment != "v1 评语" {
			t.Fatalf("%s: 导出行不一致，期望 effective=%v source=%d final=%v，实际 %+v",
				label, wantEffective, wantSource, wantFinal, row)
		}
	}

	// 初始：v1 已批阅客观分 20 → 总评 20+10=30。
	verify("初始批阅", 20, v1, 30)

	// v2 基于 v1 更新 CSV 并真实评测得 30，再模拟评测得 60：v1 保持正式版，生效客观分 60 来源 v2。
	changedCSV := strings.Replace(tenTablesCSV(), "pri_cust_contact_info,1", "pri_cust_contact_info,100", 1)
	v2 := e.submitUpdateFor(t, exp.ID, student, v1, func(up *SubmissionUpload) {
		e.setOfflineCSV(t, up, "tables_summary", changedCSV, "tables_summary.csv")
	})
	if stored := e.reloadSubmission(t, v2); stored.IsFinal || stored.ValidRunSeq != nil {
		t.Fatalf("更新 CSV 的 v2 应为未测试增量版本: %+v", stored)
	}
	e.judgeFor(t, v2)
	e.setAutoScore(t, v2, 60)
	review1 := baseTime.Add(10 * time.Second)
	e.stampSubmissionTimes(t, v1, baseTime, &review1)
	e.stampSubmissionTimes(t, v2, baseTime.Add(20*time.Second), nil)
	if group := e.assertPostReviewUpdateForGroup(t, exp.ID, student.groupID, PostReviewUpdateEvalOnly, nil); group.FinalSubmission == nil ||
		group.FinalSubmission.ID != v1 {
		t.Fatalf("v2 评测后正式版仍应为 v1: %+v", group.FinalSubmission)
	}
	verify("v2 评测得 60", 60, v2, 70)

	// v3 基于 v2 仅更新报告，免重测继承 60（来源根 v2）；生效 60 来源 v3。
	v3 := e.submitUpdateFor(t, exp.ID, student, v2, func(up *SubmissionUpload) {
		e.attachReport(t, up, "%PDF-1.5\nv3 report", "v3.pdf")
	})
	storedV3 := e.reloadSubmission(t, v3)
	if storedV3.ScoreInheritedFromID == nil || *storedV3.ScoreInheritedFromID != v2 ||
		storedV3.AutoScore != 60 || storedV3.ValidRunSeq == nil || *storedV3.ValidRunSeq != 1 || storedV3.IsFinal {
		t.Fatalf("v3 应继承 v2 的 60 分且不影响正式版: %+v", storedV3)
	}
	e.stampSubmissionTimes(t, v3, baseTime.Add(30*time.Second), nil)
	e.assertPostReviewUpdateForGroup(t, exp.ID, student.groupID, PostReviewUpdateReport, &v3)
	verify("v3 继承 60", 60, v3, 70)

	// 规则收紧且取消小组预期水印后，v2 真实重测降为 0；v3 已继承的快照仍保留 60，生效仍为 60 来源 v3。
	payload := rulePayload(20)
	payload.OfflineSlotsAndRules.Rules[0].Assertion.Expected = float64(99)
	payload.OnlineRules[0] = payload.OfflineSlotsAndRules.Rules[0]
	if _, err := e.units.Update(e.ctx, *exp.TestUnitID, TestUnitInput{Payload: payload}); err != nil {
		t.Fatalf("收紧规则失败: %v", err)
	}
	e.setGroupWatermarks(t, student.groupID, nil)
	e.judgeFor(t, v2)
	storedV2 := e.reloadSubmission(t, v2)
	if storedV2.AutoScore != 0 || storedV2.ValidRunSeq == nil {
		t.Fatalf("v2 重测应降为有效 0 分: %+v", storedV2)
	}
	storedV3 = e.reloadSubmission(t, v3)
	if storedV3.AutoScore != 60 || storedV3.ScoreInheritedFromID == nil || *storedV3.ScoreInheritedFromID != v2 {
		t.Fatalf("v2 重测不得反向修改已继承的 v3 快照: %+v", storedV3)
	}
	verify("v2 重测降为 0", 60, v3, 70)

	// v3 真实重测降为 0：清空继承来源，生效客观分回落至 v1 批阅时客观分 20，总评回落至 30。
	e.judgeFor(t, v3)
	storedV3 = e.reloadSubmission(t, v3)
	if storedV3.AutoScore != 0 || storedV3.ValidRunSeq == nil || storedV3.ScoreInheritedFromID != nil {
		t.Fatalf("v3 重测应降为有效 0 分并清空继承来源: %+v", storedV3)
	}
	verify("v3 重测降为 0", 20, v1, 30)
}

// assertPostReviewUpdateForGroup 按指定小组断言批阅后更新类型与最新报告 ID。
func (e *gradeEnv) assertPostReviewUpdateForGroup(t *testing.T, experimentID, groupID int64,
	wantKind string, wantLatest *int64) GroupProgressDTO {
	t.Helper()
	group := e.groupProgress(t, experimentID, groupID)
	if group.PostReviewUpdate != wantKind || !sameInt64Ptr(group.LatestReportSubmissionID, wantLatest) {
		t.Fatalf("post_review_update 不正确：kind=%s latest=%v，期望 kind=%s latest=%v",
			group.PostReviewUpdate, group.LatestReportSubmissionID, wantKind, wantLatest)
	}
	return group
}

// TestGradeExportPureManualSwitchSelection 覆盖切换纯人工后的自动选版、未批阅导出 0 分、
// 批阅历史自动评测版本固化 0/0/[]，以及切换前已批阅版本保留原固化客观分且受保护。
func TestGradeExportPureManualSwitchSelection(t *testing.T) {
	t.Run("未批阅切换后自动选最新版并导出0分", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		student := e.seedRosterStudent(t, "P101", "切换导出", 2)

		v1 := e.submitFor(t, exp.ID, student, tenTablesCSV())
		e.judgeFor(t, v1)
		if stored := e.reloadSubmission(t, v1); stored.AutoScore != 30 || !stored.IsFinal {
			t.Fatalf("v1 自动评测应为 30 且为初始正式版: %+v", stored)
		}
		if err := e.db.Exec(`UPDATE experiments
			SET auto_max_score = 0, test_unit_id = NULL WHERE id = ?`, exp.ID).Error; err != nil {
			t.Fatalf("切换纯人工失败: %v", err)
		}
		v2 := e.submitUpdateFor(t, exp.ID, student, v1, func(up *SubmissionUpload) {
			e.attachReport(t, up, "%PDF-1.5\npure manual export report", "manual.pdf")
		})
		storedV2 := e.reloadSubmission(t, v2)
		if !storedV2.IsFinal || storedV2.TestStatus != model.TestStatusNotTested ||
			storedV2.ValidRunSeq != nil || storedV2.AutoScore != 0 {
			t.Fatalf("纯人工 v2 应自动成为最新正式版且未测试: %+v", storedV2)
		}
		if stored := e.reloadSubmission(t, v1); stored.IsFinal {
			t.Fatal("纯人工切换后 v1 不应继续占据正式版")
		}
		group := e.groupProgress(t, exp.ID, student.groupID)
		if group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != 0 ||
			group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != v2 ||
			group.BestAutoScore != nil || group.FinalSubmission == nil || group.FinalSubmission.ID != v2 {
			t.Fatalf("纯人工进度应取最新版且生效客观分 0: %+v", group)
		}
		data, err := e.grades.Rows(e.ctx, exp.ID)
		if err != nil {
			t.Fatalf("导出失败: %v", err)
		}
		row := rowByStudentID(t, data)[student.studentID]
		if row.Status != GradeStatusPending || !sameInt64Ptr(row.SubmissionID, &v2) ||
			!sameScore(row.AutoScore, scorePtr(0)) || row.GradedAutoScore != nil || row.FinalScore != nil {
			t.Fatalf("纯人工未批阅导出应输出客观分 0 且最终成绩留空: %+v", row)
		}

		// 批阅切换前的历史自动评测版本 v1：固化 0 / 0 / []，总评 30+5=35。
		dto, err := e.review.Review(e.ctx, e.staffID(), v1, reviewInput(1, 30, 5))
		if err != nil {
			t.Fatalf("纯人工批阅 v1 失败: %v", err)
		}
		if dto.GradedAutoScore == nil || *dto.GradedAutoScore != 0 ||
			dto.GradedRunSeq == nil || *dto.GradedRunSeq != 0 || len(dto.GradedResults) != 0 {
			t.Fatalf("纯人工批阅 v1 应固化 0/0/[]: %+v", dto)
		}
		data, err = e.grades.Rows(e.ctx, exp.ID)
		if err != nil {
			t.Fatalf("导出失败: %v", err)
		}
		row = rowByStudentID(t, data)[student.studentID]
		if row.Status != GradeStatusReviewed || !sameScore(row.AutoScore, scorePtr(0)) ||
			!sameInt64Ptr(row.AutoSourceSubmissionID, &v1) ||
			!sameScore(row.GradedAutoScore, scorePtr(0)) ||
			!sameScore(row.FinalScore, scorePtr(35)) {
			t.Fatalf("纯人工批阅 v1 后导出行不正确: %+v", row)
		}
	})

	t.Run("切换前已批阅保留原固化客观分且不被增量替代", func(t *testing.T) {
		e := newGradeEnv(t)
		exp := e.offlineExperiment(t)
		student := e.seedRosterStudent(t, "P102", "已批阅切换", 2)

		v1 := e.submitFor(t, exp.ID, student, tenTablesCSV())
		e.judgeFor(t, v1)
		if _, err := e.review.Review(e.ctx, e.staffID(), v1, ReviewInput{
			ExpectedRunSeq: reviewSeq(1), ManualScore: reviewScore(10), BonusScore: reviewScore(0),
			ReviewComment: "切换前批阅",
		}); err != nil {
			t.Fatalf("切换前批阅失败: %v", err)
		}
		if err := e.db.Exec(`UPDATE experiments
			SET auto_max_score = 0, test_unit_id = NULL WHERE id = ?`, exp.ID).Error; err != nil {
			t.Fatalf("切换纯人工失败: %v", err)
		}
		checkPreserved := func(label string) {
			t.Helper()
			stored := e.reloadSubmission(t, v1)
			if !stored.IsFinal || stored.GradedAutoScore == nil || *stored.GradedAutoScore != 30 ||
				stored.GradedRunSeq == nil || *stored.GradedRunSeq != 1 ||
				stored.ReviewComment != "切换前批阅" {
				t.Fatalf("%s: 切换前已批阅字段不得改变: %+v", label, stored)
			}
			group := e.groupProgress(t, exp.ID, student.groupID)
			if group.EffectiveAutoScore == nil || *group.EffectiveAutoScore != 30 ||
				group.EffectiveAutoSourceID == nil || *group.EffectiveAutoSourceID != v1 ||
				group.FinalSubmission == nil || group.FinalSubmission.ID != v1 {
				t.Fatalf("%s: 进度应沿用原固化客观分 30 且正式版为 v1: %+v", label, group)
			}
			data, err := e.grades.Rows(e.ctx, exp.ID)
			if err != nil {
				t.Fatalf("%s: 导出失败: %v", label, err)
			}
			row := rowByStudentID(t, data)[student.studentID]
			if row.Status != GradeStatusReviewed || !sameScore(row.AutoScore, scorePtr(30)) ||
				!sameInt64Ptr(row.AutoSourceSubmissionID, &v1) ||
				!sameScore(row.GradedAutoScore, scorePtr(30)) ||
				!sameScore(row.FinalScore, scorePtr(40)) || row.ReviewComment != "切换前批阅" {
				t.Fatalf("%s: 导出行不得改变: %+v", label, row)
			}
		}
		checkPreserved("切换后")
		v2 := e.submitUpdateFor(t, exp.ID, student, v1, func(up *SubmissionUpload) {
			e.attachReport(t, up, "%PDF-1.5\nprotected manual export", "manual.pdf")
		})
		if stored := e.reloadSubmission(t, v2); stored.IsFinal || stored.TestStatus != model.TestStatusNotTested {
			t.Fatalf("纯人工增量 v2 不应替换已批阅正式版: %+v", stored)
		}
		checkPreserved("增量提交后")
	})
}
