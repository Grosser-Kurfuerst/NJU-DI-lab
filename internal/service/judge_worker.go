package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
)

// 队列巡检与孤儿判定。
const (
	// judgePollInterval 是无唤醒信号时的兜底巡检间隔。
	judgePollInterval = 5 * time.Second
	// judgeOrphanAge 是判定评测卡死的阈值，超过后重置并递增 run_seq。
	judgeOrphanAge = 60 * time.Second
	// judgeLastErrorLimit 限制写入 last_error 的诊断长度。
	judgeLastErrorLimit = 2000
)

// JudgeQueue 是 PostgreSQL 事实队列与 Worker Pool：DB 是唯一任务来源，channel 只负责唤醒。
type JudgeQueue struct {
	db         *gorm.DB
	store      *filestore.Store
	cipher     *crypto.Cipher
	envs       *EnvService
	workers    int
	pollEvery  time.Duration
	orphanAge  time.Duration
	runner     *judge.Runner
	wake       chan struct{}
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	startOnce  sync.Once
	finishOnce sync.Once
}

// NewJudgeQueue 构造评测队列；runner 由队列自身提供的装配与写回实现。
func NewJudgeQueue(db *gorm.DB, store *filestore.Store, cipher *crypto.Cipher, envs *EnvService, workers int) *JudgeQueue {
	if workers < 1 {
		workers = 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &JudgeQueue{
		db: db, store: store, cipher: cipher, envs: envs, workers: workers,
		pollEvery: judgePollInterval, orphanAge: judgeOrphanAge,
		wake: make(chan struct{}, workers), ctx: ctx, cancel: cancel,
	}
	q.runner = &judge.Runner{Loader: q, Writer: q, Client: judge.NewClickHouseClient()}
	return q
}

// Start 先把崩溃残留的 TESTING 恢复为 QUEUED，再启动 Worker 与孤儿巡检。
func (q *JudgeQueue) Start() error {
	var err error
	q.startOnce.Do(func() {
		if err = q.recoverStartup(context.Background()); err != nil {
			return
		}
		for i := 0; i < q.workers; i++ {
			q.wg.Add(1)
			go q.worker()
		}
		q.wg.Add(1)
		go q.orphanWatch()
	})
	return err
}

// recoverStartup 把残留 TESTING 恢复为 QUEUED，并按 Worker 数唤醒，
// 避免恢复出多个任务时只有一个 Worker 工作、其余等待巡检定时器。
func (q *JudgeQueue) recoverStartup(ctx context.Context) error {
	if err := q.RecoverTesting(ctx); err != nil {
		return err
	}
	q.wakeMany(q.workers)
	return nil
}

// Shutdown 取消全部 Worker（在途任务保留 TESTING，不写超时终态）。
func (q *JudgeQueue) Shutdown() {
	q.finishOnce.Do(func() { q.cancel() })
}

// Wait 等待全部 Worker 与巡检协程退出。
func (q *JudgeQueue) Wait() { q.wg.Wait() }

// Wake 非阻塞唤醒一个空闲 Worker；缓冲容量等于 Worker 数，批量入队不会退化成串行。
func (q *JudgeQueue) Wake() { q.wakeMany(1) }

// wakeMany 唤醒至多 n 个 Worker（受缓冲容量限制，超出部分由巡检兜底）。
func (q *JudgeQueue) wakeMany(n int) {
	for i := 0; i < n; i++ {
		select {
		case q.wake <- struct{}{}:
		default:
			return
		}
	}
}

// worker 领取并执行任务，直到队列为空再回到等待。
func (q *JudgeQueue) worker() {
	defer q.wg.Done()
	ticker := time.NewTicker(q.pollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-q.ctx.Done():
			return
		case <-q.wake:
		case <-ticker.C:
		}
		for {
			claimed, ok, err := q.claimOne(q.ctx)
			if err != nil {
				if q.ctx.Err() == nil {
					slog.Error("领取评测任务失败", "error", err)
				}
				break
			}
			if !ok {
				break
			}
			if err := q.runner.Run(q.ctx, claimed); err != nil {
				slog.Error("评测执行异常", "submission_id", claimed.SubmissionID, "error", err)
			}
			if q.ctx.Err() != nil {
				return
			}
		}
	}
}

// orphanWatch 周期性把卡死超过阈值的 TESTING 重置为 QUEUED（同步递增 run_seq）。
func (q *JudgeQueue) orphanWatch() {
	defer q.wg.Done()
	ticker := time.NewTicker(q.pollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-q.ctx.Done():
			return
		case <-ticker.C:
			affected, err := q.handleOrphans(q.ctx)
			if err != nil {
				if q.ctx.Err() == nil {
					slog.Error("重置卡死评测任务失败", "error", err)
				}
				continue
			}
			if affected > 0 {
				slog.Warn("已重置卡死的评测任务", "count", affected)
			}
		}
	}
}

// claimOne 在独立短事务内用 FOR UPDATE SKIP LOCKED 领取一条任务并立即提交。
func (q *JudgeQueue) claimOne(ctx context.Context) (judge.Claimed, bool, error) {
	var claimed judge.Claimed
	row := q.db.WithContext(ctx).Raw(`WITH picked AS (
			SELECT id FROM submissions
			WHERE test_status = ?
			ORDER BY queued_at ASC NULLS FIRST, id ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE submissions AS s
		SET test_status = ?, started_at = NOW(), updated_at = NOW()
		FROM picked
		WHERE s.id = picked.id
		RETURNING s.id, s.experiment_id, s.group_id, s.run_seq`,
		model.TestStatusQueued, model.TestStatusTesting).Row()
	err := row.Scan(&claimed.SubmissionID, &claimed.ExperimentID, &claimed.GroupID, &claimed.RunSeq)
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, sql.ErrNoRows) {
		return judge.Claimed{}, false, nil
	}
	if err != nil {
		return judge.Claimed{}, false, err
	}
	return claimed, true, nil
}

// RecoverTesting 把启动前残留的 TESTING 恢复为 QUEUED（保留原 run_seq）。
func (q *JudgeQueue) RecoverTesting(ctx context.Context) error {
	return q.db.WithContext(ctx).Exec(`UPDATE submissions
		SET test_status = ?, queued_at = COALESCE(queued_at, NOW()), updated_at = NOW()
		WHERE test_status = ?`, model.TestStatusQueued, model.TestStatusTesting).Error
}

// handleOrphans 重置卡死任务并按恢复数量唤醒多个 Worker。
func (q *JudgeQueue) handleOrphans(ctx context.Context) (int64, error) {
	affected, err := q.ResetOrphans(ctx)
	if err != nil {
		return 0, err
	}
	if affected > 0 {
		q.wakeMany(int(affected))
	}
	return affected, nil
}

// ResetOrphans 重置卡死任务并递增 run_seq，使旧 Worker 的写回必然 RowsAffected == 0。
func (q *JudgeQueue) ResetOrphans(ctx context.Context) (int64, error) {
	result := q.db.WithContext(ctx).Exec(`UPDATE submissions
		SET test_status = ?, run_seq = run_seq + 1, started_at = NULL,
		    queued_at = COALESCE(queued_at, NOW()), updated_at = NOW()
		WHERE test_status = ? AND started_at < NOW() - ?::interval`,
		model.TestStatusQueued, model.TestStatusTesting,
		fmt.Sprintf("%d seconds", int(q.orphanAge.Seconds())))
	return result.RowsAffected, result.Error
}

// LoadTask 实现 judge.TaskLoader：按领取结果装配不可变快照、文件与凭据。
func (q *JudgeQueue) LoadTask(ctx context.Context, claimed judge.Claimed) (*judge.Task, error) {
	var sub model.Submission
	if err := q.db.WithContext(ctx).First(&sub, claimed.SubmissionID).Error; err != nil {
		slog.Error("读取评测提交失败", "submission_id", claimed.SubmissionID, "error", err)
		return nil, errors.New("读取提交信息失败，请联系管理员")
	}
	if sub.TestUnitID == nil || sub.TestUnitVersion == nil {
		return nil, errors.New("提交缺少评测规则快照")
	}
	var snapshot model.TestUnitSnapshot
	if err := q.db.WithContext(ctx).
		Where("test_unit_id = ? AND version = ?", *sub.TestUnitID, *sub.TestUnitVersion).
		First(&snapshot).Error; err != nil {
		slog.Error("读取评测规则快照失败", "submission_id", sub.ID, "error", err)
		return nil, errors.New("评测规则快照不可用，请联系管理员")
	}
	// 快照损坏（含空规则）必须按系统故障处理，绝不当成有效零分。
	if err := snapshot.Payload.Validate(); err != nil {
		slog.Error("评测规则快照校验失败", "submission_id", sub.ID,
			"test_unit_id", *sub.TestUnitID, "version", *sub.TestUnitVersion, "error", err)
		return nil, errors.New("评测规则快照无效，请联系管理员")
	}
	// 快照必须包含当前提交模式对应的检查项（只校验入队固化的快照，不读最新规则替代）。
	if missing := missingModeRules(&snapshot.Payload, sub.UsedEvalMode); missing != "" {
		slog.Error("评测规则快照与提交模式不一致", "submission_id", sub.ID,
			"used_eval_mode", sub.UsedEvalMode, "reason", missing)
		return nil, errors.New(missing)
	}
	task := &judge.Task{
		Mode:              sub.UsedEvalMode,
		Payload:           snapshot.Payload,
		WatermarkExpected: sub.WatermarkSnapshot,
		Files:             q.store,
	}
	if snapshot.Payload.WatermarkRule.Score > 0 {
		content, err := readStoredFile(q.store, sub.WatermarkPath)
		if err != nil {
			slog.Error("读取水印文件失败", "submission_id", sub.ID, "path", sub.WatermarkPath, "error", err)
			return nil, errors.New("读取水印文件失败，请联系管理员")
		}
		task.Watermark = content
	}
	if sub.UsedEvalMode == judge.ModeOnline {
		endpoint, err := q.envs.ResolveClickHouseEndpoint(ctx, sub.GroupID)
		if err != nil {
			return nil, err
		}
		auth, err := q.decryptCHAuth(sub.CHAuthParamsEnc)
		if err != nil {
			slog.Error("解密 ClickHouse 凭据失败", "submission_id", sub.ID, "error", err)
			return nil, errors.New("ClickHouse 凭据不可用，请按最新规则重新提交")
		}
		task.Endpoint = &judge.Endpoint{Host: endpoint.Host, HTTPPort: endpoint.HTTPPort}
		task.Auth = &auth
		return task, nil
	}
	paths := make(map[string]string, len(sub.OfflineFiles))
	for slotKey, file := range sub.OfflineFiles {
		paths[slotKey] = file.Path
	}
	task.OfflineCSV = paths
	return task, nil
}

// missingModeRules 返回快照缺少当前评测模式检查项时的系统级错误文案。
func missingModeRules(payload *judge.TestUnitPayload, mode string) string {
	switch mode {
	case judge.ModeOnline:
		if !payload.HasOnlineRules() {
			return "评测规则快照缺少在线检查项，请联系管理员"
		}
	case judge.ModeOffline:
		if !payload.HasOfflineRules() {
			return "评测规则快照缺少离线检查项，请联系管理员"
		}
	}
	return ""
}

// WriteOutcome 实现 judge.TerminalWriter：先锁小组行，再按 run_seq + TESTING 条件写回。
func (q *JudgeQueue) WriteOutcome(ctx context.Context, out judge.Outcome) error {
	status := terminalStatus(out)
	now := time.Now()
	patch := &model.Submission{TestStatus: status, JudgedAt: &now, UpdatedAt: now}
	fields := []string{"test_status", "judged_at", "updated_at"}
	if status == model.TestStatusSystemError {
		// 系统级故障只标记终态并保留既有有效成绩与逐项明细。
		patch.LastError = truncateJudgeError(out.SystemError)
		fields = append(fields, "last_error")
	} else {
		runSeq := out.RunSeq
		results := out.Results
		if results == nil {
			// validation_results 是 NOT NULL 列，空明细统一写空数组。
			results = []judge.CheckResultItem{}
		}
		patch.AutoScore = out.Awarded
		patch.ValidationResults = results
		patch.ValidRunSeq = &runSeq
		patch.ValidJudgedAt = &now
		patch.LastError = ""
		// 重测产出有效终态后，当前成绩已不再沿用任何基准提交，显式清空来源。
		patch.ScoreInheritedFromID = nil
		fields = append(fields, "auto_score", "validation_results", "valid_run_seq", "valid_judged_at",
			"last_error", "score_inherited_from_id")
	}
	return q.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var group model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, out.GroupID).Error; err != nil {
			return err
		}
		result := tx.Model(&model.Submission{}).
			Where("id = ? AND run_seq = ? AND test_status = ?",
				out.SubmissionID, out.RunSeq, model.TestStatusTesting).
			Select(fields).
			Updates(patch)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			// 过期 Worker（run_seq 已被孤儿重置或已被新任务推进）：绝不覆盖新结果。
			slog.Warn("评测写回已过期，忽略本次结果",
				"submission_id", out.SubmissionID, "run_seq", out.RunSeq)
			return nil
		}
		_, err := RecomputeFinalSubmissionTx(tx, out.ExperimentID, out.GroupID)
		return err
	})
}

// terminalStatus 按完成项得分映射提交终态。
func terminalStatus(out judge.Outcome) string {
	if out.SystemError != "" {
		return model.TestStatusSystemError
	}
	if out.Total > 0 && math.Abs(out.Awarded-out.Total) <= judge.ScoreEpsilon {
		return model.TestStatusPassed
	}
	if out.Awarded > 0 {
		return model.TestStatusPartialPassed
	}
	return model.TestStatusFailed
}

// decryptCHAuth 解密提交入库的 ClickHouse 凭据。
func (q *JudgeQueue) decryptCHAuth(encrypted string) (judge.Auth, error) {
	if encrypted == "" {
		return judge.Auth{}, errors.New("在线提交缺少 ClickHouse 凭据")
	}
	plain, err := q.cipher.Decrypt(encrypted)
	if err != nil {
		return judge.Auth{}, fmt.Errorf("解密 ClickHouse 凭据失败：%w", err)
	}
	var payload chCredentialPayload
	if err := json.Unmarshal([]byte(plain), &payload); err != nil {
		return judge.Auth{}, fmt.Errorf("解析 ClickHouse 凭据失败：%w", err)
	}
	return judge.Auth{Database: payload.Database, Username: payload.Username, Password: payload.Password}, nil
}

// readStoredFile 读取受控存储中的小文件（水印文本上限 2MB）。
func readStoredFile(store *filestore.Store, relPath string) ([]byte, error) {
	rc, err := store.OpenRead(relPath)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, MaxSubmissionWatermarkBytes+1))
}

// truncateJudgeError 截断系统级诊断，避免写入超长文本。
func truncateJudgeError(message string) string {
	if len(message) <= judgeLastErrorLimit {
		return message
	}
	return message[:judgeLastErrorLimit] + "…"
}
