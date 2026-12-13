package judge

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// DefaultTolerance 是数值断言的默认容差。
const DefaultTolerance = 1e-6

// numericStringPattern 是允许参与数值比较的纯十进制字符串形态（不含空白与指数）。
var numericStringPattern = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

// Row 是一行查询结果（列名到单元格原始值），nil 表示 SQL NULL。
type Row map[string]any

// AssertionResult 是单条断言求值结果；失败时 Message 携带可读诊断。
type AssertionResult struct {
	Passed  bool
	Message string
}

// EvaluateAssertion 按断言操作符对查询结果求值。
// 数值断言接受 JSON 数值与合法纯十进制数值字符串，字符串断言严格精确相等，
// NULL、缺列、空结果集与非数值串一律判失败。
func EvaluateAssertion(a Assertion, rows []Row) AssertionResult {
	switch a.Op {
	case OpEq:
		return evalEq(a, rows)
	case OpRange:
		return evalRange(a, rows)
	case OpNotEmpty:
		return evalNotEmpty(a, rows)
	case OpSetEquals:
		return evalSetEquals(a, rows)
	default:
		return failf("不支持的断言操作 %q", a.Op)
	}
}

func evalEq(a Assertion, rows []Row) AssertionResult {
	if a.Expected == nil {
		return failf("eq 断言缺少 expected 期望值")
	}
	actual, res := firstColumnValue(a.Column, rows)
	if res != nil {
		return *res
	}
	return compareCell(fmt.Sprintf("列 %q", a.Column), a.Expected, actual, toleranceOf(a.Tolerance))
}

func evalRange(a Assertion, rows []Row) AssertionResult {
	if a.Min == nil && a.Max == nil {
		return failf("range 断言至少需要 min 或 max")
	}
	actual, res := firstColumnValue(a.Column, rows)
	if res != nil {
		return *res
	}
	got, ok := toNumber(actual)
	if !ok {
		return failf("列 %q 需要数值，实际为 %s（不是合法数值）", a.Column, describeCell(actual))
	}
	tolerance := toleranceOf(a.Tolerance)
	if a.Min != nil && got < *a.Min-tolerance {
		return failf("列 %q 实际值 %v 小于下界", a.Column, got)
	}
	if a.Max != nil && got > *a.Max+tolerance {
		return failf("列 %q 实际值 %v 大于上界", a.Column, got)
	}
	return passed()
}

func evalNotEmpty(a Assertion, rows []Row) AssertionResult {
	required := 1
	if a.MinRows != nil && *a.MinRows > required {
		required = *a.MinRows
	}
	if len(rows) < required {
		return failf("结果行数 %d 少于规则要求", len(rows))
	}
	return passed()
}

func evalSetEquals(a Assertion, rows []Row) AssertionResult {
	if len(a.Columns) == 0 {
		return failf("set_equals 缺少比对列")
	}
	if len(a.ExpectedRows) == 0 {
		return failf("set_equals 缺少期望行")
	}
	for _, row := range rows {
		for _, column := range a.Columns {
			if _, ok := row[column]; !ok {
				return failf("查询结果缺少列 %q", column)
			}
		}
	}
	for _, want := range a.ExpectedRows {
		if len(want) != len(a.Columns) {
			return failf("期望行列数 %d 与比对列数 %d 不一致", len(want), len(a.Columns))
		}
	}
	// 多重集完全匹配要求两侧行数相等，提前失败可省去整轮增广匹配。
	if len(rows) != len(a.ExpectedRows) {
		return failf("结果行数 %d 与期望行数不一致", len(rows))
	}

	tolerance := toleranceOf(a.Tolerance)
	// 无序多重集必须允许重分配：容差下贪心匹配会受结果行顺序影响，
	// 因此用二分图增广路径（Kuhn 算法）求最大匹配，再核对是否全覆盖。
	matchOf := make([]int, len(rows))
	for i := range matchOf {
		matchOf[i] = -1
	}
	visited := make([]bool, len(rows))
	var assign func(expectIdx int) bool
	assign = func(expectIdx int) bool {
		want := a.ExpectedRows[expectIdx]
		for i, row := range rows {
			if visited[i] || !rowMatches(a.Columns, want, row, tolerance) {
				continue
			}
			visited[i] = true
			if matchOf[i] < 0 || assign(matchOf[i]) {
				matchOf[i] = expectIdx
				return true
			}
		}
		return false
	}
	for expectIdx := range a.ExpectedRows {
		for i := range visited {
			visited[i] = false
		}
		if !assign(expectIdx) {
			// 诊断只给出学生侧实际数据（未匹配行示例），绝不涉露期望行内容。
			return failf("结果中找不到期望行对应的实际行（数值容差 %v，未匹配实际行 %d 行：%s）",
				tolerance, countUnmatched(matchOf), sampleUnmatched(a.Columns, rows, matchOf))
		}
	}

	return passed()
}

// countUnmatched 统计尚未匹配到任何期望行的实际行数。
func countUnmatched(matchOf []int) int {
	unmatched := 0
	for _, matched := range matchOf {
		if matched < 0 {
			unmatched++
		}
	}
	return unmatched
}

// sampleUnmatched 输出最多两行未匹配的实际行，便于学生定位数据差异。
func sampleUnmatched(columns []string, rows []Row, matchOf []int) string {
	samples := make([]string, 0, 2)
	for i, matched := range matchOf {
		if matched >= 0 || i >= len(rows) {
			continue
		}
		values := make([]any, 0, len(columns))
		for _, column := range columns {
			values = append(values, rows[i][column])
		}
		samples = append(samples, describeValues(values))
		if len(samples) == 2 {
			break
		}
	}
	if len(samples) == 0 {
		return "无"
	}
	return strings.Join(samples, "、")
}

// maxDiagnosticCellRunes 限制诊断中单个单元格的长度，避免长文本撑大明细。
const maxDiagnosticCellRunes = 200

// describeValues 输出实际值列表（区分 NULL 与空串），超长单元格截断。
func describeValues(values []any) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, truncateCell(describeCell(value)))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// truncateCell 按字符截断过长的诊断单元格。
func truncateCell(text string) string {
	runes := []rune(text)
	if len(runes) <= maxDiagnosticCellRunes {
		return text
	}
	return string(runes[:maxDiagnosticCellRunes]) + "…"
}

func rowMatches(columns []string, want []any, actual Row, tolerance float64) bool {
	for i, column := range columns {
		if !cellEqual(want[i], actual[column], tolerance) {
			return false
		}
	}
	return true
}

// cellIssueKind 是单元格不相等的原因类别，用于延迟构造诊断文本。
type cellIssueKind int

const (
	issueExpectedNull cellIssueKind = iota
	issueNotString
	issueStringMismatch
	issueBadExpectation
	issueNotNumeric
	issueOutOfTolerance
)

// cellIssue 描述一次单元格比较失败，仅在需要诊断时才格式化为字符串。
type cellIssue struct {
	kind      cellIssueKind
	expected  any
	actual    any
	wantNum   float64
	gotNum    float64
	tolerance float64
}

// describe 输出与既有断言诊断一致的文本。
func (m cellIssue) describe() string {
	switch m.kind {
	case issueExpectedNull:
		return fmt.Sprintf("期望 NULL，实际为 %s", describeCell(m.actual))
	case issueNotString:
		return fmt.Sprintf("期望字符串类型，实际为 %s（字符串断言不做数值换算）", describeCell(m.actual))
	case issueStringMismatch:
		return fmt.Sprintf("字符串与期望不一致，实际为 %s", strconv.Quote(m.actual.(string)))
	case issueBadExpectation:
		return "规则期望值类型不受支持"
	case issueNotNumeric:
		return fmt.Sprintf("期望为数值，实际为 %s（不是合法数值）", describeCell(m.actual))
	default:
		return fmt.Sprintf("数值与期望不一致（数值容差 %v），实际为 %v", m.tolerance, m.gotNum)
	}
}

// compareCellValues 是唯一的单元格比较规则：字符串严格相等、数值按容差、NULL 只匹配 NULL。
// 成功时不产生任何字符串分配与格式化开销，失败时返回可延迟格式化的原因。
func compareCellValues(expected, actual any, tolerance float64) (bool, cellIssue) {
	if expected == nil {
		if actual == nil {
			return true, cellIssue{}
		}
		return false, cellIssue{kind: issueExpectedNull, actual: actual}
	}
	if want, isString := expected.(string); isString {
		got, actualIsString := actual.(string)
		if !actualIsString {
			return false, cellIssue{kind: issueNotString, expected: expected, actual: actual}
		}
		if got != want {
			return false, cellIssue{kind: issueStringMismatch, expected: expected, actual: actual}
		}
		return true, cellIssue{}
	}
	wantNum, ok := toNumber(expected)
	if !ok {
		return false, cellIssue{kind: issueBadExpectation, expected: expected}
	}
	gotNum, ok := toNumber(actual)
	if !ok {
		return false, cellIssue{kind: issueNotNumeric, expected: expected, actual: actual, wantNum: wantNum}
	}
	if math.Abs(wantNum-gotNum) > tolerance {
		return false, cellIssue{
			kind: issueOutOfTolerance, expected: expected, actual: actual,
			wantNum: wantNum, gotNum: gotNum, tolerance: tolerance,
		}
	}
	return true, cellIssue{}
}

// cellEqual 仅做布尔比较，匹配过程不构造任何诊断文本。
func cellEqual(expected, actual any, tolerance float64) bool {
	ok, _ := compareCellValues(expected, actual, tolerance)
	return ok
}

// compareCell 在失败时才格式化诊断，供 eq 等单值断言使用。
func compareCell(label string, expected, actual any, tolerance float64) AssertionResult {
	ok, issue := compareCellValues(expected, actual, tolerance)
	if ok {
		return passed()
	}
	return failf("%s %s", label, issue.describe())
}

// firstColumnValue 取首行指定列的原始值，区分缺列与空结果集。
func firstColumnValue(column string, rows []Row) (any, *AssertionResult) {
	if column == "" {
		res := failf("断言缺少比对列")
		return nil, &res
	}
	if len(rows) == 0 {
		res := failf("查询结果为空，无法比对列 %q", column)
		return nil, &res
	}
	value, ok := rows[0][column]
	if !ok {
		res := failf("查询结果缺少列 %q", column)
		return nil, &res
	}
	return value, nil
}

// toNumber 将单元格解析为数值：接受数值类型与合法纯十进制字符串。
func toNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case string:
		if !numericStringPattern.MatchString(n) {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// describeCell 输出单元格诊断文本，明确区分 NULL 与空串。
func describeCell(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return strconv.Quote(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

func toleranceOf(t *float64) float64 {
	if t == nil {
		return DefaultTolerance
	}
	return *t
}

func passed() AssertionResult { return AssertionResult{Passed: true} }

func failf(format string, args ...any) AssertionResult {
	return AssertionResult{Passed: false, Message: fmt.Sprintf(format, args...)}
}
