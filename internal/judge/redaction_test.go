package judge

import (
	"strings"
	"testing"
)

// TestAssertionDiagnosticsDoNotLeakExpectations 验证断言失败诊断不泄露 expected / expected_rows，
// 同时保留实际值与行列位置等有用信息。
func TestAssertionDiagnosticsDoNotLeakExpectations(t *testing.T) {
	const (
		secretNumber = "987654"
		secretText   = "secret-expectation-value"
	)
	cases := []struct {
		name        string
		assertion   Assertion
		rows        []Row
		mustContain string
	}{
		{
			name:        "eq 数值",
			assertion:   Assertion{Op: OpEq, Column: "cnt", Expected: float64(987654)},
			rows:        []Row{{"cnt": int64(3)}},
			mustContain: "3",
		},
		{
			name:        "eq 字符串",
			assertion:   Assertion{Op: OpEq, Column: "code", Expected: secretText},
			rows:        []Row{{"code": "actual-value"}},
			mustContain: "actual-value",
		},
		{
			name:        "eq 类型不符",
			assertion:   Assertion{Op: OpEq, Column: "code", Expected: secretText},
			rows:        []Row{{"code": int64(7)}},
			mustContain: "7",
		},
		{
			name:        "range 下界",
			assertion:   Assertion{Op: OpRange, Column: "v", Min: floatPtr(987654)},
			rows:        []Row{{"v": 1}},
			mustContain: "1",
		},
		{
			name:        "range 上界",
			assertion:   Assertion{Op: OpRange, Column: "v", Max: floatPtr(987654)},
			rows:        []Row{{"v": 999999}},
			mustContain: "999999",
		},
		{
			name:        "not_empty",
			assertion:   Assertion{Op: OpNotEmpty, MinRows: intPtr(77)},
			rows:        []Row{{"v": 1}},
			mustContain: "1",
		},
		{
			name: "set_equals 不匹配",
			assertion: Assertion{Op: OpSetEquals, Columns: []string{"code"},
				ExpectedRows: [][]any{{secretText}}},
			rows:        []Row{{"code": "other"}},
			mustContain: "other",
		},
		{
			name: "set_equals 行数不符",
			assertion: Assertion{Op: OpSetEquals, Columns: []string{"code"},
				ExpectedRows: [][]any{{secretText}, {secretText}}},
			rows:        []Row{{"code": "other"}},
			mustContain: "行数",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(tc.assertion, tc.rows)
			if res.Passed {
				t.Fatalf("期望判定失败，实际通过")
			}
			for _, secret := range []string{secretNumber, secretText} {
				if strings.Contains(res.Message, secret) {
					t.Fatalf("诊断泄露了期望值 %q：%q", secret, res.Message)
				}
			}
			if !strings.Contains(res.Message, tc.mustContain) {
				t.Fatalf("诊断应保留有用信息 %q，实际 %q", tc.mustContain, res.Message)
			}
		})
	}
}
