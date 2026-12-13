package judge

import (
	"fmt"
	"strings"
)

// EvaluateWatermark 按入队固化的预期水印集核验学生水印文件，采用阈值达标制计分。
// 诊断只输出命中条数与要求阈值，绝不泄露预期水印原文。
func EvaluateWatermark(rule WatermarkRule, expected []string, content []byte) CheckResultItem {
	item := CheckResultItem{CheckID: rule.CheckID, Title: rule.Title, Score: rule.Score}
	if len(expected) == 0 {
		return item.failed("该小组尚未导入预期水印，请联系管理员")
	}
	mode := rule.MatchMode
	if mode == "" {
		mode = WatermarkMatchLine
	}
	ratio := rule.MinMatchRatio
	if ratio <= 0 {
		ratio = 1
	}
	matched := countWatermarkHits(mode, expected, content)
	item.Message = fmt.Sprintf("命中 %d/%d 条预期水印（要求比例 %.2f）", matched, len(expected), ratio)
	if float64(matched)/float64(len(expected)) < ratio {
		item.Status = StatusFail
		return item
	}
	item.Status = StatusPass
	item.Awarded = rule.Score
	return item
}

// countWatermarkHits 统计命中的 distinct 预期水印条数。
func countWatermarkHits(mode string, expected []string, content []byte) int {
	lines := watermarkLines(content)
	hits := 0
	for _, want := range expected {
		if want == "" {
			continue
		}
		if mode == WatermarkMatchContains {
			if strings.Contains(string(content), want) {
				hits++
			}
			continue
		}
		for _, line := range lines {
			if line == want {
				hits++
				break
			}
		}
	}
	return hits
}

// watermarkLines 按 \r\n / \n 切行、TrimSpace 并忽略空行，贴合按行落盘的消费规范。
func watermarkLines(content []byte) []string {
	raw := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

// failed 把检查项标记为失败并附诊断。
func (c CheckResultItem) failed(message string) CheckResultItem {
	c.Status = StatusFail
	c.Awarded = 0
	c.Message = message
	return c
}
