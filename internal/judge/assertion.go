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
		return failf("列 %q 实际值 %v 小于下界 %v", a.Column, got, *a.Min)
	}
	if a.Max != nil && got > *a.Max+tolerance {
		return failf("列 %q 实际值 %v 大于上界 %v", a.Column, got, *a.Max)
	}
	return passed()
}

func evalNotEmpty(a Assertion, rows []Row) AssertionResult {
	required := 1
	if a.MinRows != nil && *a.MinRows > required {
		required = *a.MinRows
	}
	if len(rows) < required {
		return failf("结果行数 %d 少于要求的 %d 行", len(rows), required)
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

	tolerance := toleranceOf(a.Tolerance)
	for _, want := range a.ExpectedRows {
		if len(want) != len(a.Columns) {
			return failf("期望行列数 %d 与比对列数 %d 不一致", len(want), len(a.Columns))
		}
	}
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
	for expectIdx, want := range a.ExpectedRows {
		for i := range visited {
			visited[i] = false
		}
		if !assign(expectIdx) {
			return failf("结果中找不到期望行 %s 的可匹配实际行（数值容差 %v）", describeCells(want), tolerance)
		}
	}

	extra := make([]string, 0, len(rows))
	for i, row := range rows {
		if matchOf[i] < 0 {
			extra = append(extra, describeRow(a.Columns, row))
		}
	}
	if len(extra) > 0 {
		return failf("结果存在 %d 行多余数据：%s", len(extra), strings.Join(extra, "；"))
	}
	return passed()
}

func rowMatches(columns []string, want []any, actual Row, tolerance float64) bool {
	for i, column := range columns {
		if !cellEqual(want[i], actual[column], tolerance) {
			return false
		}
	}
	return true
}

// cellEqual 按“期望类型决定比较语义”的规则比对单个单元格。
func cellEqual(expected, actual any, tolerance float64) bool {
	ok, _ := compareValues(expected, actual, tolerance)
	return ok
}

// compareValues 返回是否相等与失败原因；字符串断言严格精确相等，数值断言按容差比较，
// 期望值与实际值同为 NULL 时视为相等（NULL 与空串严格区分）。
func compareValues(expected, actual any, tolerance float64) (bool, string) {
	if expected == nil {
		if actual == nil {
			return true, ""
		}
		return false, fmt.Sprintf("期望 NULL，实际为 %s", describeCell(actual))
	}
	if want, isString := expected.(string); isString {
		got, actualIsString := actual.(string)
		switch {
		case !actualIsString:
			return false, fmt.Sprintf("期望字符串 %s，实际为 %s（字符串断言不做数值换算）",
				strconv.Quote(want), describeCell(actual))
		case got != want:
			return false, fmt.Sprintf("期望字符串 %s，实际为 %s", strconv.Quote(want), strconv.Quote(got))
		}
		return true, ""
	}
	wantNum, ok := toNumber(expected)
	if !ok {
		return false, fmt.Sprintf("期望值 %s 既不是数值也不是字符串", describeCell(expected))
	}
	gotNum, ok := toNumber(actual)
	if !ok {
		return false, fmt.Sprintf("期望数值 %v，实际为 %s（不是合法数值）", wantNum, describeCell(actual))
	}
	if math.Abs(wantNum-gotNum) > tolerance {
		return false, fmt.Sprintf("期望数值 %v（容差 %v），实际为 %v", wantNum, tolerance, gotNum)
	}
	return true, ""
}

func compareCell(label string, expected, actual any, tolerance float64) AssertionResult {
	ok, reason := compareValues(expected, actual, tolerance)
	if ok {
		return passed()
	}
	return failf("%s %s", label, reason)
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

func describeCells(values []any) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, describeCell(v))
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func describeRow(columns []string, row Row) string {
	values := make([]any, 0, len(columns))
	for _, column := range columns {
		values = append(values, row[column])
	}
	return describeCells(values)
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
