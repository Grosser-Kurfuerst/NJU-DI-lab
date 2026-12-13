package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"njudilab/internal/model"
)

// judgeOnceWithScore 完成一次评测并断言得分为 want。
func (e *judgeEnv) judgeOnceWithScore(t *testing.T, submissionID int64, want float64) model.Submission {
	t.Helper()
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, submissionID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if !e.runPending(t) {
		t.Fatal("队列中应有待执行任务")
	}
	stored := e.mustSubmission(t, submissionID)
	if stored.AutoScore != want || stored.ValidRunSeq == nil {
		t.Fatalf("首次评测应得 %v 分且有效，实际 %v/%v", want, stored.AutoScore, stored.ValidRunSeq)
	}
	return *stored
}

// assertValidScorePreserved 断言 SYSTEM_ERROR 未覆盖上一次有效成绩。
func (e *judgeEnv) assertValidScorePreserved(t *testing.T, submissionID int64, before model.Submission) {
	t.Helper()
	stored := e.mustSubmission(t, submissionID)
	if stored.TestStatus != model.TestStatusSystemError {
		t.Fatalf("应记 SYSTEM_ERROR，实际 %s", stored.TestStatus)
	}
	if stored.AutoScore != before.AutoScore {
		t.Fatalf("系统故障必须保留上一次有效分 %v，实际 %v", before.AutoScore, stored.AutoScore)
	}
	if stored.ValidRunSeq == nil || *stored.ValidRunSeq != *before.ValidRunSeq {
		t.Fatalf("系统故障必须保留 valid_run_seq %v，实际 %v", before.ValidRunSeq, stored.ValidRunSeq)
	}
	if stored.ValidJudgedAt == nil || before.ValidJudgedAt == nil || !stored.ValidJudgedAt.Equal(*before.ValidJudgedAt) {
		t.Fatal("系统故障不得改写 valid_judged_at")
	}
	if len(stored.ValidationResults) != len(before.ValidationResults) {
		t.Fatalf("系统故障必须保留逐项明细，实际 %d 条", len(stored.ValidationResults))
	}
	if stored.LastError == "" {
		t.Fatal("系统故障必须写入诊断")
	}
	if !stored.IsFinal {
		t.Fatal("系统故障不应影响正式版资格")
	}
}

// TestJudgeSystemErrorWhenCsvFileLost 验证评分后 CSV 文件丢失的重测进入 SYSTEM_ERROR 且保分。
func TestJudgeSystemErrorWhenCsvFileLost(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	before := e.judgeOnceWithScore(t, sub.ID, 30)

	csvPath := before.OfflineFiles["tables_summary"].Path
	if csvPath == "" {
		t.Fatalf("提交应记录离线 CSV 路径: %+v", before.OfflineFiles)
	}
	if err := os.Remove(filepath.Join(e.store.Root(), csvPath)); err != nil {
		t.Fatalf("删除 CSV 文件失败: %v", err)
	}

	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	if !e.runPending(t) {
		t.Fatal("重测任务应被领取")
	}
	e.assertValidScorePreserved(t, sub.ID, before)
}

// TestJudgeSystemErrorWhenSnapshotCorrupted 验证规则快照损坏（含空快照）不当有效零分。
func TestJudgeSystemErrorWhenSnapshotCorrupted(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{"空快照", `{"version": 1}`},
		{"结构损坏", `{"version": 1, "online_rules": "not-an-array"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newJudgeEnv(t)
			exp := e.offlineExperiment(t)
			sub := e.submitOffline(t, exp.ID, tenTablesCSV())
			before := e.judgeOnceWithScore(t, sub.ID, 30)

			if err := e.db.Exec(
				"UPDATE test_unit_snapshots SET payload = ?::jsonb WHERE test_unit_id = ? AND version = 1",
				tc.payload, *before.TestUnitID).Error; err != nil {
				t.Fatalf("破坏快照失败: %v", err)
			}

			if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
				t.Fatalf("重测入队失败: %v", err)
			}
			if !e.runPending(t) {
				t.Fatal("重测任务应被领取")
			}
			e.assertValidScorePreserved(t, sub.ID, before)
		})
	}
}

// TestJudgeSystemErrorWhenCsvReadIOFails 验证 CSV 读取时底层 I/O 故障进入 SYSTEM_ERROR 且保分。
func TestJudgeSystemErrorWhenCsvReadIOFails(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	before := e.judgeOnceWithScore(t, sub.ID, 30)

	// 把落盘 CSV 换成同名目录：Open 成功但 Read 返回 EISDIR（真实底层 I/O 故障）。
	csvPath := filepath.Join(e.store.Root(), before.OfflineFiles["tables_summary"].Path)
	if err := os.Remove(csvPath); err != nil {
		t.Fatalf("删除 CSV 文件失败: %v", err)
	}
	if err := os.Mkdir(csvPath, 0o750); err != nil {
		t.Fatalf("创建同名目录失败: %v", err)
	}

	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	if !e.runPending(t) {
		t.Fatal("重测任务应被领取")
	}
	e.assertValidScorePreserved(t, sub.ID, before)
	stored := e.mustSubmission(t, sub.ID)
	for _, leak := range []string{e.store.Root(), "is a directory", "input/output error"} {
		if strings.Contains(stored.LastError, leak) {
			t.Fatalf("学生可见诊断泄露了底层信息 %q：%q", leak, stored.LastError)
		}
	}
}

// TestJudgeSystemErrorWhenSnapshotLacksModeRules 验证快照缺少当前模式检查项时保分。
func TestJudgeSystemErrorWhenSnapshotLacksModeRules(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.seedStaticClickHouseEnv(t)
	fake := newFakeClickHouse(t)
	e.useFakeClickHouse(t, fake)
	sub := e.submitOnline(t, exp.ID)
	before := e.judgeOnceWithScore(t, sub.ID, 30)

	// 只保留水印与离线规则，删掉在线检查项：快照本身仍合法，但与在线提交不匹配。
	if err := e.db.Exec(
		"UPDATE test_unit_snapshots SET payload = payload || ?::jsonb WHERE test_unit_id = ? AND version = 1",
		`{"online_rules": []}`, *before.TestUnitID).Error; err != nil {
		t.Fatalf("破坏快照失败: %v", err)
	}

	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	if !e.runPending(t) {
		t.Fatal("重测任务应被领取")
	}
	e.assertValidScorePreserved(t, sub.ID, before)
	stored := e.mustSubmission(t, sub.ID)
	if !strings.Contains(stored.LastError, "缺少在线检查项") {
		t.Fatalf("诊断应指明快照缺少对应模式检查项，实际 %q", stored.LastError)
	}
}

// TestJudgeSystemErrorOnWatermarkFileLost 验证水印文件丢失同样进入 SYSTEM_ERROR 并保分。
func TestJudgeSystemErrorOnWatermarkFileLost(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	before := e.judgeOnceWithScore(t, sub.ID, 30)

	if before.WatermarkPath == "" {
		t.Fatal("提交应记录水印文件路径")
	}
	if err := os.Remove(filepath.Join(e.store.Root(), before.WatermarkPath)); err != nil {
		t.Fatalf("删除水印文件失败: %v", err)
	}
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("重测入队失败: %v", err)
	}
	if !e.runPending(t) {
		t.Fatal("重测任务应被领取")
	}
	e.assertValidScorePreserved(t, sub.ID, before)
}

// TestJudgeResultRedactsExpectations 验证提交历史与结果中的学生可见明细不泄露期望值。
func TestJudgeResultRedactsExpectations(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	// 只有 1 张表 → 离线规则期望 10 张表失败；诊断不得出现期望值 10。
	sub := e.submitOffline(t, exp.ID, "table_name,row_count\npri_cust_contact_info,5\n")
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runAll(t)

	result, err := e.svc.JudgeResult(e.ctx, e.userID, false, sub.ID)
	if err != nil {
		t.Fatalf("查询结果失败: %v", err)
	}
	if len(result.ValidationResults) != 2 {
		t.Fatalf("应有 2 条明细，实际 %d", len(result.ValidationResults))
	}
	ruleMessage := result.ValidationResults[1].Message
	if ruleMessage == "" {
		t.Fatal("失败项应包含诊断")
	}
	for _, secret := range []string{"期望数值 10", "tables_summary", "SELECT", "wm-a"} {
		if strings.Contains(ruleMessage, secret) {
			t.Fatalf("学生可见诊断泄露了敏感内容 %q：%q", secret, ruleMessage)
		}
	}

	items, err := e.subs.GroupSubmissions(e.ctx, e.userID, &exp.ID)
	if err != nil {
		t.Fatalf("查询提交历史失败: %v", err)
	}
	if len(items) != 1 || len(items[0].ValidationResults) != 2 {
		t.Fatalf("提交历史应带同一份明细，实际 %+v", items)
	}
	if strings.Contains(items[0].ValidationResults[1].Message, "期望数值 10") {
		t.Fatalf("提交历史泄露了期望值：%q", items[0].ValidationResults[1].Message)
	}
}

// TestJudgeValidScoreTimestampMonotonic 验证重测保分时时间语义不变。
func TestJudgeValidScoreTimestampMonotonic(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	sub := e.submitOffline(t, exp.ID, tenTablesCSV())
	before := e.judgeOnceWithScore(t, sub.ID, 30)
	time.Sleep(5 * time.Millisecond)
	e.judgeOnceWithScore(t, sub.ID, 30)
	after := e.mustSubmission(t, sub.ID)
	if after.ValidJudgedAt == nil || !after.ValidJudgedAt.After(*before.ValidJudgedAt) {
		t.Fatal("新的有效评测应刷新 valid_judged_at")
	}
}
