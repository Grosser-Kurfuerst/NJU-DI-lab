package judge

import (
	"strings"
	"testing"
)

// TestEvaluateWatermarkLineMode 验证按行精确匹配与阈值达标制计分。
func TestEvaluateWatermarkLineMode(t *testing.T) {
	rule := WatermarkRule{CheckID: "wm", Title: "水印核验", Score: 10, MinMatchRatio: 1, MatchMode: WatermarkMatchLine}
	expected := []string{"wm-a", "wm-b"}

	item := EvaluateWatermark(rule, expected, []byte("wm-a\r\nwm-b\n\n"))
	if item.Status != StatusPass || item.Awarded != 10 {
		t.Fatalf("两行全部命中应得满分，实际 %+v", item)
	}

	// 行首尾空白被裁剪，空行忽略。
	item = EvaluateWatermark(rule, expected, []byte("  wm-a  \n\n  wm-b\t\n"))
	if item.Status != StatusPass {
		t.Fatalf("裁剪空白后应命中，实际 %+v", item)
	}

	// 子串不参与 line 模式匹配。
	item = EvaluateWatermark(rule, expected, []byte("x-wm-a-x\nwm-b-extra\n"))
	if item.Status != StatusFail || item.Awarded != 0 {
		t.Fatalf("line 模式必须整行相等，实际 %+v", item)
	}
	if !strings.Contains(item.Message, "命中 0/2") {
		t.Fatalf("诊断应只报命中条数，实际 %q", item.Message)
	}
}

// TestEvaluateWatermarkRatioAndEmpty 验证阈值与空水印集。
func TestEvaluateWatermarkRatioAndEmpty(t *testing.T) {
	half := WatermarkRule{CheckID: "wm", Title: "水印", Score: 10, MinMatchRatio: 0.5, MatchMode: WatermarkMatchLine}
	item := EvaluateWatermark(half, []string{"wm-a", "wm-b"}, []byte("wm-a\n"))
	if item.Status != StatusPass || item.Awarded != 10 {
		t.Fatalf("命中 1/2 达到 0.5 阈值应得满分，实际 %+v", item)
	}

	// 阈值未达标计 0 分。
	strict := half
	strict.MinMatchRatio = 1
	item = EvaluateWatermark(strict, []string{"wm-a", "wm-b"}, []byte("wm-a\n"))
	if item.Status != StatusFail || item.Awarded != 0 {
		t.Fatalf("命中 1/2 未达 1.0 阈值应 0 分，实际 %+v", item)
	}

	// 小组未导入预期水印：明确诊断且不除零。
	item = EvaluateWatermark(strict, nil, []byte("wm-a\n"))
	if item.Status != StatusFail || !strings.Contains(item.Message, "尚未导入预期水印") {
		t.Fatalf("空水印集应给出明确诊断，实际 %+v", item)
	}
}

// TestEvaluateWatermarkContainsMode 验证 contains 子串模式。
func TestEvaluateWatermarkContainsMode(t *testing.T) {
	rule := WatermarkRule{CheckID: "wm", Title: "水印", Score: 5, MinMatchRatio: 1, MatchMode: WatermarkMatchContains}
	item := EvaluateWatermark(rule, []string{"wm-a"}, []byte("prefix wm-a suffix\n"))
	if item.Status != StatusPass || item.Awarded != 5 {
		t.Fatalf("contains 模式应命中，实际 %+v", item)
	}
}

// TestEvaluateWatermarkDoesNotLeakExpected 验证诊断不泄露预期原文。
func TestEvaluateWatermarkDoesNotLeakExpected(t *testing.T) {
	rule := WatermarkRule{CheckID: "wm", Title: "水印", Score: 10, MinMatchRatio: 1, MatchMode: WatermarkMatchLine}
	secret := "wuqiang-secret-watermark-2026"
	item := EvaluateWatermark(rule, []string{secret}, []byte("other\n"))
	if strings.Contains(item.Message, secret) {
		t.Fatalf("诊断泄露了预期水印原文: %q", item.Message)
	}
	if !strings.Contains(item.Message, "命中 0/1") {
		t.Fatalf("诊断应包含命中统计，实际 %q", item.Message)
	}
}
