package judge

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// fakeLoader 返回固定任务或固定错误。
type fakeLoader struct {
	task *Task
	err  error
}

// LoadTask 实现 TaskLoader。
func (l *fakeLoader) LoadTask(context.Context, Claimed) (*Task, error) {
	if l.err != nil {
		return nil, l.err
	}
	return l.task, nil
}

// fakeWriter 记录写回结果。
type fakeWriter struct {
	outcomes []Outcome
	err      error
	calls    int
}

// WriteOutcome 实现 TerminalWriter。
func (w *fakeWriter) WriteOutcome(_ context.Context, out Outcome) error {
	w.calls++
	if w.err != nil {
		return w.err
	}
	w.outcomes = append(w.outcomes, out)
	return nil
}

// samplePayload 构造含水印与两条在线规则的载荷。
func samplePayload() TestUnitPayload {
	return TestUnitPayload{
		Version: 1,
		WatermarkRule: WatermarkRule{CheckID: "wm", Title: "水印", Score: 10,
			MinMatchRatio: 1, MatchMode: WatermarkMatchLine},
		OnlineRules: []CheckRule{
			eqRule("r1", "SELECT count() AS cnt FROM t1", "cnt", float64(10)),
			eqRule("r2", "SELECT count() AS cnt FROM t2", "cnt", float64(10)),
		},
	}
}

// TestRunnerWritesTimeoutOutcome 验证整体预算耗尽时未执行项记 TIMEOUT 并写回。
func TestRunnerWritesTimeoutOutcome(t *testing.T) {
	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		time.Sleep(500 * time.Millisecond)
		return http.StatusOK, `{"cnt":"10"}`
	})
	writer := &fakeWriter{}
	runner := &Runner{
		Loader: &fakeLoader{task: &Task{
			Mode: ModeOnline, Payload: samplePayload(), WatermarkExpected: []string{"wm-a"},
			Watermark: []byte("wm-a\n"), Endpoint: &endpoint, Auth: &Auth{Username: "default"},
		}},
		Writer: writer,
		Client: NewClickHouseClient(),
		Budget: 100 * time.Millisecond,
	}
	if err := runner.Run(context.Background(), Claimed{SubmissionID: 1, RunSeq: 1}); err != nil {
		t.Fatalf("超时不应作为执行错误返回: %v", err)
	}
	if len(writer.outcomes) != 1 {
		t.Fatalf("必须写回一次终态，实际 %d", len(writer.outcomes))
	}
	out := writer.outcomes[0]
	if !out.TimedOut {
		t.Fatal("应标记整体超时")
	}
	if out.SystemError != "" {
		t.Fatalf("整体超时不属系统故障: %s", out.SystemError)
	}
	// 水印已完成且通过，两条 SQL 均未执行 → 记 TIMEOUT。
	if len(out.Results) != 3 {
		t.Fatalf("应包含水印与两条 SQL 明细，实际 %+v", out.Results)
	}
	if out.Results[0].Status != StatusPass || out.Results[0].Awarded != 10 {
		t.Fatalf("水印已完成应保留结果，实际 %+v", out.Results[0])
	}
	for _, item := range out.Results[1:] {
		if item.Status != StatusTimeout || item.Awarded != 0 {
			t.Fatalf("未执行项应记 TIMEOUT 0 分，实际 %+v", item)
		}
	}
	if out.Awarded != 10 || out.Total != 30 {
		t.Fatalf("得分应为 10/30，实际 %v/%v", out.Awarded, out.Total)
	}
}

// TestRunnerSkipsWriteOnShutdown 验证停机取消不写终态。
func TestRunnerSkipsWriteOnShutdown(t *testing.T) {
	t.Run("进入执行前已取消", func(t *testing.T) {
		writer := &fakeWriter{}
		runner := &Runner{Loader: &fakeLoader{err: errors.New("不应被调用")}, Writer: writer}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := runner.Run(ctx, Claimed{SubmissionID: 2, RunSeq: 1}); err != nil {
			t.Fatalf("停机取消不应返回错误: %v", err)
		}
		if writer.calls != 0 {
			t.Fatalf("停机时不得写回终态，实际写回 %d 次", writer.calls)
		}
	})

	t.Run("装配阶段被取消", func(t *testing.T) {
		writer := &fakeWriter{}
		ctx, cancel := context.WithCancel(context.Background())
		loader := &cancelLoader{cancel: cancel}
		runner := &Runner{Loader: loader, Writer: writer}
		if err := runner.Run(ctx, Claimed{SubmissionID: 3, RunSeq: 1}); err != nil {
			t.Fatalf("停机取消不应返回错误: %v", err)
		}
		if writer.calls != 0 {
			t.Fatalf("停机时不得写回终态，实际写回 %d 次", writer.calls)
		}
	})
}

// cancelLoader 在装配任务时模拟停机。
type cancelLoader struct{ cancel context.CancelFunc }

// LoadTask 取消上下文后返回错误。
func (l *cancelLoader) LoadTask(context.Context, Claimed) (*Task, error) {
	l.cancel()
	return nil, context.Canceled
}

// TestRunnerSystemErrorOnLoadFailure 验证前置故障记 SYSTEM_ERROR。
func TestRunnerSystemErrorOnLoadFailure(t *testing.T) {
	writer := &fakeWriter{}
	runner := &Runner{Loader: &fakeLoader{err: errors.New("凭据解密失败")}, Writer: writer}
	if err := runner.Run(context.Background(), Claimed{SubmissionID: 4, RunSeq: 2}); err != nil {
		t.Fatalf("系统故障写回成功后不应返回错误: %v", err)
	}
	if len(writer.outcomes) != 1 || writer.outcomes[0].SystemError == "" {
		t.Fatalf("应写回 SYSTEM_ERROR 结果，实际 %+v", writer.outcomes)
	}
}

// TestRunnerPassedOutcome 验证全部通过时按满分写回。
func TestRunnerPassedOutcome(t *testing.T) {
	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		if sql == "SELECT 1 AS ok" {
			return http.StatusOK, `{"ok":1}`
		}
		return http.StatusOK, `{"cnt":"10"}`
	})
	writer := &fakeWriter{}
	runner := &Runner{
		Loader: &fakeLoader{task: &Task{
			Mode: ModeOnline, Payload: samplePayload(), WatermarkExpected: []string{"wm-a"},
			Watermark: []byte("wm-a\n"), Endpoint: &endpoint, Auth: &Auth{Username: "default"},
		}},
		Writer: writer,
		Client: NewClickHouseClient(),
	}
	if err := runner.Run(context.Background(), Claimed{SubmissionID: 5, RunSeq: 1}); err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	out := writer.outcomes[0]
	if out.SystemError != "" || out.TimedOut {
		t.Fatalf("全部通过不应带系统错误或超时: %+v", out)
	}
	if out.Awarded != 30 || out.Total != 30 {
		t.Fatalf("应得满分 30，实际 %v/%v", out.Awarded, out.Total)
	}
}

// TestRunnerRetriesWriter 验证写回瞬态失败会退避重试。
func TestRunnerRetriesWriter(t *testing.T) {
	writer := &flakyWriter{failures: 1}
	runner := &Runner{Loader: &fakeLoader{err: errors.New("文件丢失")}, Writer: writer}
	if err := runner.Run(context.Background(), Claimed{SubmissionID: 6, RunSeq: 1}); err != nil {
		t.Fatalf("重试成功后不应返回错误: %v", err)
	}
	if writer.calls != 2 {
		t.Fatalf("应重试一次共 2 次调用，实际 %d", writer.calls)
	}
}

// flakyWriter 前若干次写回失败。
type flakyWriter struct {
	failures int
	calls    int
}

// WriteOutcome 实现 TerminalWriter。
func (w *flakyWriter) WriteOutcome(context.Context, Outcome) error {
	w.calls++
	if w.calls <= w.failures {
		return errors.New("瞬态失败")
	}
	return nil
}
