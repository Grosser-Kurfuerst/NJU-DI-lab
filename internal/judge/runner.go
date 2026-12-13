package judge

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"
)

// 执行预算与写回预算。
const (
	// TaskBudget 是单次评测的硬执行预算。
	TaskBudget = 15 * time.Second
	// WriteBudget 是终态写回的独立预算（不受任务取消影响）。
	WriteBudget = 3 * time.Second
	// writeAttempts 是终态写回的最大尝试次数。
	writeAttempts = 3
)

// TaskLoader 按领取结果装配评测输入（service 实现）。
// 返回错误表示系统级前置故障（文件丢失、凭据解密失败、快照损坏等）。
type TaskLoader interface {
	LoadTask(ctx context.Context, claimed Claimed) (*Task, error)
}

// TerminalWriter 在独立事务内写回终态并重算正式版（service 实现）。
type TerminalWriter interface {
	WriteOutcome(ctx context.Context, out Outcome) error
}

// Runner 编排一次评测：装配输入 → 水印核验 → 模式策略 → 终态写回。
// 停机取消不写终态；15s 预算耗尽按已完成项计分并写回。
type Runner struct {
	Loader TaskLoader
	Writer TerminalWriter
	Client *ClickHouseClient
	Budget time.Duration
}

// Run 执行一次评测并写回终态。返回错误仅用于日志，队列状态由写回结果决定。
func (r *Runner) Run(shutdownCtx context.Context, claimed Claimed) error {
	if shutdownCtx.Err() != nil {
		return nil
	}
	taskCtx, cancel := context.WithTimeout(shutdownCtx, r.budget())
	defer cancel()

	out := Outcome{Claimed: claimed}
	task, err := r.Loader.LoadTask(taskCtx, claimed)
	if err != nil {
		if shutdownCtx.Err() != nil {
			// 停机取消：保留 TESTING，交由下次启动恢复为 QUEUED。
			return nil
		}
		out.SystemError = err.Error()
		return r.finish(shutdownCtx, out)
	}
	out.Total = task.Payload.TotalScore()
	items, err := r.evaluate(taskCtx, task)
	out.Results = items
	switch {
	case err == nil:
	case errors.Is(err, ErrTaskTimeout):
		out.TimedOut = true
		out.Results = withPendingTimeouts(items, task)
	case shutdownCtx.Err() != nil:
		return nil
	default:
		out.SystemError = err.Error()
	}
	out.Awarded = awardedScore(out.Results)
	return r.finish(shutdownCtx, out)
}

// budget 返回本次任务的执行预算。
func (r *Runner) budget() time.Duration {
	if r.Budget > 0 {
		return r.Budget
	}
	return TaskBudget
}

// evaluate 先做水印核验，再按评测模式执行 SQL 检查项。
func (r *Runner) evaluate(ctx context.Context, task *Task) ([]CheckResultItem, error) {
	items := make([]CheckResultItem, 0, len(task.Payload.OnlineRules)+1)
	if task.Payload.WatermarkRule.Score > 0 {
		items = append(items, EvaluateWatermark(task.Payload.WatermarkRule,
			task.WatermarkExpected, task.Watermark))
	}
	if task.Mode == ModeOnline {
		probe := &ClickHouseProbe{Client: r.Client, Endpoint: *task.Endpoint, Auth: *task.Auth}
		ruleItems, err := probe.Evaluate(ctx, task.Payload.OnlineRules)
		return append(items, ruleItems...), err
	}
	ruleItems, err := EvaluateOfflineCSV(ctx, task.Payload.OfflineSlotsAndRules.Slots,
		task.Payload.OfflineSlotsAndRules.Rules, task.Files, task.OfflineCSV)
	return append(items, ruleItems...), err
}

// withPendingTimeouts 把整体预算耗尽时未执行的检查项补记为 TIMEOUT。
func withPendingTimeouts(items []CheckResultItem, task *Task) []CheckResultItem {
	done := make(map[string]bool, len(items))
	for i := range items {
		done[items[i].CheckID] = true
	}
	rules := task.Payload.OnlineRules
	if task.Mode != ModeOnline {
		rules = task.Payload.OfflineSlotsAndRules.Rules
	}
	out := items
	if task.Payload.WatermarkRule.Score > 0 && !done[task.Payload.WatermarkRule.CheckID] {
		out = append(out, CheckResultItem{
			CheckID: task.Payload.WatermarkRule.CheckID, Title: task.Payload.WatermarkRule.Title,
			Score: task.Payload.WatermarkRule.Score, Status: StatusTimeout, Message: "整体 15s 预算耗尽",
		})
	}
	for i := range rules {
		if done[rules[i].CheckID] {
			continue
		}
		out = append(out, CheckResultItem{
			CheckID: rules[i].CheckID, Title: rules[i].Title, Score: rules[i].Score,
			Status: StatusTimeout, Message: "整体 15s 预算耗尽",
		})
	}
	return out
}

// awardedScore 汇总逐项得分并保留两位小数。
func awardedScore(items []CheckResultItem) float64 {
	total := 0.0
	for i := range items {
		total += items[i].Awarded
	}
	return math.Round(total*100) / 100
}

// finish 在独立上下文中写回终态，瞬态失败退避重试。
func (r *Runner) finish(shutdownCtx context.Context, out Outcome) error {
	if shutdownCtx.Err() != nil {
		// 停机取消：绝不写超时终态，保留 TESTING 等重启恢复。
		return nil
	}
	var lastErr error
	for attempt := 0; attempt < writeAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
		writeCtx, cancel := context.WithTimeout(context.Background(), WriteBudget)
		lastErr = r.Writer.WriteOutcome(writeCtx, out)
		cancel()
		if lastErr == nil {
			return nil
		}
	}
	slog.Error("评测终态写回失败，等待孤儿重置兜底",
		"submission_id", out.SubmissionID, "run_seq", out.RunSeq, "error", lastErr)
	return lastErr
}
