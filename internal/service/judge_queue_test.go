package service

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"njudilab/internal/judge"
	"njudilab/internal/model"
)

// startQueue 启动真实 Worker 池，并在测试结束时按优雅停机顺序收尾。
func (e *judgeEnv) startQueue(t *testing.T) {
	t.Helper()
	if err := e.queue.Start(); err != nil {
		t.Fatalf("启动评测队列失败: %v", err)
	}
	t.Cleanup(func() {
		e.queue.Shutdown()
		e.queue.Wait()
	})
}

// waitAllTerminal 等待全部给定提交进入终态。
func (e *judgeEnv) waitAllTerminal(t *testing.T, ids []int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pending := 0
		for _, id := range ids {
			switch e.mustSubmission(t, id).TestStatus {
			case model.TestStatusQueued, model.TestStatusTesting:
				pending++
			}
		}
		if pending == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("仍有任务未进入终态")
}

// TestJudgeQueueClaimsExclusively 验证 FOR UPDATE SKIP LOCKED 并发领取互不重复。
func TestJudgeQueueClaimsExclusively(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	const tasks = 8
	ids := make([]int64, 0, tasks)
	for i := 0; i < tasks; i++ {
		sub := e.submitOffline(t, exp.ID, "")
		ids = append(ids, sub.ID)
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}

	claimed := make([]judge.Claimed, tasks)
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := make(map[int64]bool, tasks)
	for i := 0; i < tasks; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			task, ok, err := e.queue.claimOne(e.ctx)
			if err != nil || !ok {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[task.SubmissionID] {
				t.Errorf("提交 %d 被重复领取", task.SubmissionID)
			}
			seen[task.SubmissionID] = true
			claimed[idx] = task
		}(i)
	}
	wg.Wait()
	if len(seen) != tasks {
		t.Fatalf("并发领取应覆盖全部 %d 条任务，实际 %d 条", tasks, len(seen))
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("提交 %d 未被领取", id)
		}
		if status := e.mustSubmission(t, id).TestStatus; status != model.TestStatusTesting {
			t.Fatalf("领取后应为 TESTING，提交 %d 实际 %s", id, status)
		}
	}
}

// TestJudgeQueueRunsTasksConcurrently 验证多个 Worker 并行执行而非串行退化。
func TestJudgeQueueRunsTasksConcurrently(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.seedStaticClickHouseEnv(t)
	fake := newFakeClickHouse(t)
	e.useFakeClickHouse(t, fake)
	fake.setHandler(func(sqlText string) (int, string) {
		time.Sleep(150 * time.Millisecond)
		return http.StatusOK, `{"cnt":"10"}`
	})

	const tasks = 6
	ids := make([]int64, 0, tasks)
	for i := 0; i < tasks; i++ {
		sub := e.submitOnline(t, exp.ID)
		ids = append(ids, sub.ID)
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
	e.startQueue(t)

	maxTesting := 0
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var testing int64
		if err := e.db.Model(&model.Submission{}).
			Where("id IN ? AND test_status = ?", ids, model.TestStatusTesting).
			Count(&testing).Error; err != nil {
			t.Fatal(err)
		}
		if int(testing) > maxTesting {
			maxTesting = int(testing)
		}
		if testing == 0 {
			done, err := allTerminal(e, ids)
			if err != nil {
				t.Fatal(err)
			}
			if done {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.waitAllTerminal(t, ids, 20*time.Second)
	if maxTesting < 2 {
		t.Fatalf("多 Worker 应并行执行，实际最大并发 %d", maxTesting)
	}
}

// allTerminal 判断给定提交是否全部进入终态。
func allTerminal(e *judgeEnv, ids []int64) (bool, error) {
	var pending int64
	err := e.db.Model(&model.Submission{}).
		Where("id IN ? AND test_status IN ?", ids,
			[]string{model.TestStatusQueued, model.TestStatusTesting}).Count(&pending).Error
	return pending == 0, err
}

// TestJudgeQueueGracefulShutdownKeepsTesting 验证停机取消不写超时终态。
func TestJudgeQueueGracefulShutdownKeepsTesting(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.seedStaticClickHouseEnv(t)
	fake := newFakeClickHouse(t)
	e.useFakeClickHouse(t, fake)
	release := make(chan struct{})
	fake.setHandler(func(string) (int, string) {
		<-release
		return http.StatusOK, `{"cnt":"10"}`
	})
	sub := e.submitOnline(t, exp.ID)
	if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if err := e.queue.Start(); err != nil {
		t.Fatalf("启动队列失败: %v", err)
	}
	// 等到任务真正进入执行。
	waitStatus(t, e, sub.ID, model.TestStatusTesting, 5*time.Second)
	e.queue.Shutdown()
	close(release)
	e.queue.Wait()

	stored := e.mustSubmission(t, sub.ID)
	if stored.TestStatus != model.TestStatusTesting {
		t.Fatalf("停机取消必须保留 TESTING（不写超时终态），实际 %s", stored.TestStatus)
	}
	if stored.ValidRunSeq != nil {
		t.Fatal("停机取消不得写回有效成绩")
	}

	// 重启后恢复为 QUEUED 继续评测。
	if err := e.queue.RecoverTesting(e.ctx); err != nil {
		t.Fatal(err)
	}
	if status := e.mustSubmission(t, sub.ID).TestStatus; status != model.TestStatusQueued {
		t.Fatalf("重启恢复应退回 QUEUED，实际 %s", status)
	}
}

// waitStatus 轮询等待提交进入指定状态。
func waitStatus(t *testing.T, e *judgeEnv, submissionID int64, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if e.mustSubmission(t, submissionID).TestStatus == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("提交 %d 未进入 %s", submissionID, want)
}

// TestJudgeOfflineCsvIsolationBetweenGroups 验证两组同名表不同数据互不串数据。
func TestJudgeOfflineCsvIsolationBetweenGroups(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.startQueue(t)

	// 第一组：10 张表 → 规则 20 分通过。
	full := e.submitOffline(t, exp.ID, tenTablesCSV())
	// 第二组：同名表但只有 1 行。
	otherUser := model.User{
		StudentID: "3003", RealName: "王五", Username: "小王", PasswordHash: strPtr("hash"),
		AuthSource: model.AuthSourceLocal, Role: model.RoleStudent, AuthVersion: 1,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := e.db.Create(&otherUser).Error; err != nil {
		t.Fatal(err)
	}
	otherGroup := model.LabGroup{GroupNo: 2, Name: "第二组", ExpectedWatermarks: []string{"wm-a"}}
	if err := e.db.Create(&otherGroup).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Create(&model.LabGroupMember{GroupID: otherGroup.ID, UserID: otherUser.ID}).Error; err != nil {
		t.Fatal(err)
	}
	up := e.upload(t)
	e.store.RemoveTemp(up.OfflineCSV["tables_summary"].TempPath)
	saved, err := e.store.SaveTemp(strings.NewReader(
		"table_name,row_count\npri_cust_contact_info,1\n"), 1<<20, ".csv", nil)
	if err != nil {
		t.Fatal(err)
	}
	up.OfflineCSV["tables_summary"] = saved
	sparse, err := e.subs.Submit(e.ctx, otherUser.ID, exp.ID, otherGroup.ID, up)
	if err != nil {
		t.Fatalf("第二组提交失败: %v", err)
	}

	for _, id := range []int64{full.ID, sparse.ID} {
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, id); err != nil {
			// 第二组提交归属其他小组，用 staff 绕过归属校验。
			if _, staffErr := e.svc.RunJudge(e.ctx, e.userID, true, id); staffErr != nil {
				t.Fatalf("入队失败: %v", staffErr)
			}
		}
	}
	e.waitAllTerminal(t, []int64{full.ID, sparse.ID}, 20*time.Second)

	fullStored := e.mustSubmission(t, full.ID)
	sparseStored := e.mustSubmission(t, sparse.ID)
	if fullStored.AutoScore != 30 || fullStored.TestStatus != model.TestStatusPassed {
		t.Fatalf("第一组应满分通过，实际 %v/%s", fullStored.AutoScore, fullStored.TestStatus)
	}
	if sparseStored.AutoScore != 10 || sparseStored.TestStatus != model.TestStatusPartialPassed {
		t.Fatalf("第二组只有水印得分，实际 %v/%s", sparseStored.AutoScore, sparseStored.TestStatus)
	}
}

// TestJudgeStartupRecoveryWakesAllWorkers 验证启动恢复按 Worker 数批量唤醒。
func TestJudgeStartupRecoveryWakesAllWorkers(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	const tasks = 3
	for i := 0; i < tasks; i++ {
		sub := e.submitOffline(t, exp.ID, "")
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
	// 模拟崩溃前已被领取但未写回的任务。
	for i := 0; i < tasks; i++ {
		if _, ok, err := e.queue.claimOne(e.ctx); err != nil || !ok {
			t.Fatalf("领取失败: %v/%v", ok, err)
		}
	}
	// 清空领取阶段的唤醒信号，单独观察启动恢复的唤醒数量。
	drainWake(e.queue)
	if err := e.queue.recoverStartup(e.ctx); err != nil {
		t.Fatalf("启动恢复失败: %v", err)
	}
	if got := len(e.queue.wake); got != e.queue.workers {
		t.Fatalf("启动恢复应按 Worker 数唤醒（%d），实际 %d", e.queue.workers, got)
	}
}

// TestJudgeOrphanResetWakesManyWorkers 验证批量孤儿恢复按恢复数量唤醒多个 Worker。
func TestJudgeOrphanResetWakesManyWorkers(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	const tasks = 3
	ids := make([]int64, 0, tasks)
	for i := 0; i < tasks; i++ {
		sub := e.submitOffline(t, exp.ID, "")
		ids = append(ids, sub.ID)
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, sub.ID); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
	for i := 0; i < tasks; i++ {
		if _, ok, err := e.queue.claimOne(e.ctx); err != nil || !ok {
			t.Fatalf("领取失败: %v/%v", ok, err)
		}
	}
	drainWake(e.queue)
	for _, id := range ids {
		e.backdateStarted(t, id, 61)
	}
	affected, err := e.queue.handleOrphans(e.ctx)
	if err != nil || affected != tasks {
		t.Fatalf("应重置 %d 个孤儿任务，实际 %d/%v", tasks, affected, err)
	}
	if got := len(e.queue.wake); got != tasks {
		t.Fatalf("孤儿恢复应按恢复数量唤醒（%d），实际 %d", tasks, got)
	}
}

// drainWake 清空唤醒信号，便于单独断言。
func drainWake(q *JudgeQueue) {
	for {
		select {
		case <-q.wake:
		default:
			return
		}
	}
}

// TestJudgeQueueWakesAllIdleWorkers 验证批量入队的唤醒信号不会合并成一个信号。
func TestJudgeQueueWakesAllIdleWorkers(t *testing.T) {
	e := newJudgeEnv(t)
	// 队列缓冲容量等于 Worker 数，连续唤醒应累计而不是互相覆盖。
	for i := 0; i < 4; i++ {
		e.queue.Wake()
	}
	if got := len(e.queue.wake); got != 4 {
		t.Fatalf("唤醒信号应累计到 Worker 数，实际缓冲 %d", got)
	}
	// 第 5 次唤醒在缓冲已满时被丢弃（巡检与领取循环兜底）。
	e.queue.Wake()
	if got := len(e.queue.wake); got != 4 {
		t.Fatalf("缓冲满后不应无限堆积，实际 %d", got)
	}
}

// TestJudgeQueueIntegrationAllModes 验证在线与离线任务都经真实队列跑通并写回。
func TestJudgeQueueIntegrationAllModes(t *testing.T) {
	e := newJudgeEnv(t)
	exp := e.offlineExperiment(t)
	e.seedStaticClickHouseEnv(t)
	fake := newFakeClickHouse(t)
	e.useFakeClickHouse(t, fake)

	offline := e.submitOffline(t, exp.ID, tenTablesCSV())
	online := e.submitOnline(t, exp.ID)
	for _, id := range []int64{offline.ID, online.ID} {
		if _, err := e.svc.RunJudge(e.ctx, e.userID, false, id); err != nil {
			t.Fatalf("入队失败: %v", err)
		}
	}
	e.startQueue(t)
	e.waitAllTerminal(t, []int64{offline.ID, online.ID}, 20*time.Second)

	for _, id := range []int64{offline.ID, online.ID} {
		stored := e.mustSubmission(t, id)
		if stored.TestStatus != model.TestStatusPassed || stored.AutoScore != 30 {
			t.Fatalf("提交 %d 应满分通过，实际 %s/%v", id, stored.TestStatus, stored.AutoScore)
		}
	}
	// 同组同实验只有一条正式版，且为最高分中最新者。
	var finals int64
	if err := e.db.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", exp.ID, e.groupID).
		Count(&finals).Error; err != nil {
		t.Fatal(err)
	}
	if finals != 1 {
		t.Fatalf("必须唯一正式版，实际 %d 条", finals)
	}
}
