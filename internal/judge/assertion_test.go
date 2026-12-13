package judge

import (
	"strconv"
	"strings"
	"testing"
)

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

func TestEqNumericAcceptsBothModeTypes(t *testing.T) {
	// ClickHouse JSONEachRow 将 64 位整数序列化为字符串，SQLite 返回整数，二者必须同判。
	cases := []struct {
		name   string
		actual any
	}{
		{"ClickHouse 字符串", "10"},
		{"SQLite int64", int64(10)},
		{"float64", float64(10)},
		{"int", 10},
		{"带小数零", "10.0"},
		{"负数字符串", "-10"},
	}
	for _, tc := range cases {
		expected := float64(10)
		if strings.HasPrefix(tc.name, "负") {
			expected = -10
		}
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(Assertion{Op: OpEq, Column: "cnt", Expected: expected},
				[]Row{{"cnt": tc.actual}})
			if !res.Passed {
				t.Fatalf("数值断言应通过，实际失败: %s", res.Message)
			}
		})
	}
}

func TestEqNumericTolerance(t *testing.T) {
	cases := []struct {
		name      string
		expected  any
		actual    any
		tolerance *float64
		want      bool
	}{
		{"默认容差内", 10.0, 10.0000005, nil, true},
		{"默认容差外", 10.0, 10.001, nil, false},
		{"自定义宽松容差", 10.0, 10.004, floatPtr(0.01), true},
		{"自定义严格容差", 10.0, 10.000001, floatPtr(0.0000001), false},
		{"小数进位噪声", 0.3, 0.1 + 0.2, nil, true},
		{"字符串小数当成数值", 12.5, "12.50", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(Assertion{
				Op: OpEq, Column: "v", Expected: tc.expected, Tolerance: tc.tolerance,
			}, []Row{{"v": tc.actual}})
			if res.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v（%s）", tc.want, res.Passed, res.Message)
			}
		})
	}
}

func TestEqStringIsStrictAndDistinctFromNumeric(t *testing.T) {
	cases := []struct {
		name     string
		expected any
		actual   any
		want     bool
	}{
		{"前导零不等", "001", "1", false},
		{"前导零相等", "001", "001", true},
		{"字符串不等同数值", "1", int64(1), false},
		{"空串相等", "", "", true},
		{"空串不等同 NULL", "", nil, false},
		{"大小写敏感", "ABC", "abc", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(Assertion{Op: OpEq, Column: "v", Expected: tc.expected},
				[]Row{{"v": tc.actual}})
			if res.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v（%s）", tc.want, res.Passed, res.Message)
			}
		})
	}
}

func TestEqNullMissingColumnAndEmptyResult(t *testing.T) {
	t.Run("实际值为 NULL", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpEq, Column: "v", Expected: 0.0},
			[]Row{{"v": nil}})
		if res.Passed || !strings.Contains(res.Message, "NULL") {
			t.Fatalf("NULL 应判失败并给出 NULL 诊断，实际: %v %s", res.Passed, res.Message)
		}
	})
	t.Run("缺列", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpEq, Column: "missing", Expected: 0.0},
			[]Row{{"v": int64(0)}})
		if res.Passed || !strings.Contains(res.Message, "缺少列") {
			t.Fatalf("缺列应判失败并给出缺列诊断，实际: %v %s", res.Passed, res.Message)
		}
	})
	t.Run("空结果集", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpEq, Column: "v", Expected: 0.0}, nil)
		if res.Passed || !strings.Contains(res.Message, "为空") {
			t.Fatalf("空结果集应判失败，实际: %v %s", res.Passed, res.Message)
		}
	})
	t.Run("期望值为 NULL", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpEq, Column: "v", Expected: nil},
			[]Row{{"v": ""}})
		if res.Passed {
			t.Fatal("期望值 NULL 应判失败")
		}
	})
}

func TestEqRejectsInvalidNumericCells(t *testing.T) {
	cases := []struct {
		name   string
		actual any
	}{
		{"非数值串", "10abc"},
		{"带空白", " 10"},
		{"空串", ""},
		{"指数形式串", "1e3"},
		{"布尔值", true},
		{"NULL", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(Assertion{Op: OpEq, Column: "cnt", Expected: 10.0},
				[]Row{{"cnt": tc.actual}})
			if res.Passed {
				t.Fatalf("非数值单元格 %v 应判失败", tc.actual)
			}
		})
	}
	t.Run("布尔期望值", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpEq, Column: "cnt", Expected: true},
			[]Row{{"cnt": int64(1)}})
		if res.Passed {
			t.Fatal("布尔期望值应判失败")
		}
	})
}

func TestRangeClosedInterval(t *testing.T) {
	cases := []struct {
		name     string
		assert   Assertion
		actual   any
		rows     int
		want     bool
		contains string
	}{
		{"下界内闭", Assertion{Op: OpRange, Column: "v", Min: floatPtr(10)}, int64(10), 1, true, ""},
		{"上界内闭", Assertion{Op: OpRange, Column: "v", Max: floatPtr(20)}, "20", 1, true, ""},
		{"区间内字符串", Assertion{Op: OpRange, Column: "v", Min: floatPtr(10), Max: floatPtr(20)}, "12.5", 1, true, ""},
		{"低于下界", Assertion{Op: OpRange, Column: "v", Min: floatPtr(10)}, 9, 1, false, "小于下界"},
		{"高于上界", Assertion{Op: OpRange, Column: "v", Max: floatPtr(20)}, 21, 1, false, "大于上界"},
		{"NULL", Assertion{Op: OpRange, Column: "v", Min: floatPtr(10)}, nil, 1, false, "NULL"},
		{"空结果集", Assertion{Op: OpRange, Column: "v", Min: floatPtr(10)}, nil, 0, false, "为空"},
		{"缺上下界", Assertion{Op: OpRange, Column: "v"}, 10, 1, false, "至少需要"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rows []Row
			if tc.rows > 0 {
				rows = []Row{{"v": tc.actual}}
			}
			res := EvaluateAssertion(tc.assert, rows)
			if res.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v（%s）", tc.want, res.Passed, res.Message)
			}
			if tc.contains != "" && !strings.Contains(res.Message, tc.contains) {
				t.Fatalf("诊断应包含 %q，实际 %q", tc.contains, res.Message)
			}
		})
	}
	t.Run("缺列", func(t *testing.T) {
		res := EvaluateAssertion(Assertion{Op: OpRange, Column: "missing", Min: floatPtr(1)},
			[]Row{{"v": 2}})
		if res.Passed || !strings.Contains(res.Message, "缺少列") {
			t.Fatalf("缺列应判失败，实际: %v %s", res.Passed, res.Message)
		}
	})
}

func TestNotEmptyRequiresRows(t *testing.T) {
	cases := []struct {
		name string
		a    Assertion
		rows []Row
		want bool
	}{
		{"默认至少 1 行", Assertion{Op: OpNotEmpty}, []Row{{"v": 1}}, true},
		{"零行失败", Assertion{Op: OpNotEmpty}, nil, false},
		{"满足 min_rows", Assertion{Op: OpNotEmpty, MinRows: intPtr(2)}, []Row{{"v": 1}, {"v": 2}}, true},
		{"少于 min_rows", Assertion{Op: OpNotEmpty, MinRows: intPtr(3)}, []Row{{"v": 1}, {"v": 2}}, false},
		{"min_rows 为零仍要求一行", Assertion{Op: OpNotEmpty, MinRows: intPtr(0)}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateAssertion(tc.a, tc.rows).Passed; got != tc.want {
				t.Fatalf("期望通过=%v，实际=%v", tc.want, got)
			}
		})
	}
}

func TestSetEqualsMultisetSemantics(t *testing.T) {
	columns := []string{"table_name", "row_count"}
	cases := []struct {
		name     string
		a        Assertion
		rows     []Row
		want     bool
		contains string
	}{
		{
			name: "无序多重集一致",
			a: Assertion{Op: OpSetEquals, Columns: columns, ExpectedRows: [][]any{
				{"dm_v_tr_etc_mx", float64(10)},
				{"pri_cust_contact_info", float64(3)},
			}},
			rows: []Row{
				{"table_name": "pri_cust_contact_info", "row_count": int64(3)},
				{"table_name": "dm_v_tr_etc_mx", "row_count": "10"},
			},
			want: true,
		},
		{
			name: "重复行数量必须一致",
			a: Assertion{Op: OpSetEquals, Columns: columns, ExpectedRows: [][]any{
				{"t", float64(1)}, {"t", float64(1)},
			}},
			rows: []Row{
				{"table_name": "t", "row_count": int64(1)},
			},
			want:     false,
			contains: "行数",
		},
		{
			name: "多余实际行判失败",
			a: Assertion{Op: OpSetEquals, Columns: columns, ExpectedRows: [][]any{
				{"t", float64(1)},
			}},
			rows: []Row{
				{"table_name": "t", "row_count": int64(1)},
				{"table_name": "t2", "row_count": int64(2)},
			},
			want:     false,
			contains: "行数",
		},
		{
			name: "前导零字符串不等同数值",
			a: Assertion{Op: OpSetEquals, Columns: []string{"code"}, ExpectedRows: [][]any{
				{"001"},
			}},
			rows:     []Row{{"code": "1"}},
			want:     false,
			contains: "找不到期望行",
		},
		{
			name: "NULL 与空串区分",
			a: Assertion{Op: OpSetEquals, Columns: []string{"code"}, ExpectedRows: [][]any{
				{nil},
			}},
			rows:     []Row{{"code": ""}},
			want:     false,
			contains: "找不到期望行",
		},
		{
			name: "期望 NULL 匹配实际 NULL",
			a: Assertion{Op: OpSetEquals, Columns: []string{"code"}, ExpectedRows: [][]any{
				{nil},
			}},
			rows: []Row{{"code": nil}},
			want: true,
		},
		{
			name: "缺列判失败",
			a: Assertion{Op: OpSetEquals, Columns: columns, ExpectedRows: [][]any{
				{"t", float64(1)},
			}},
			rows:     []Row{{"table_name": "t"}},
			want:     false,
			contains: "缺少列",
		},
		{
			name: "空结果集判失败",
			a: Assertion{Op: OpSetEquals, Columns: columns, ExpectedRows: [][]any{
				{"t", float64(1)},
			}},
			rows:     nil,
			want:     false,
			contains: "行数",
		},
		{
			name:     "缺少期望行",
			a:        Assertion{Op: OpSetEquals, Columns: columns},
			rows:     []Row{{"table_name": "t", "row_count": int64(1)}},
			want:     false,
			contains: "缺少期望行",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(tc.a, tc.rows)
			if res.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v（%s）", tc.want, res.Passed, res.Message)
			}
			if tc.contains != "" && !strings.Contains(res.Message, tc.contains) {
				t.Fatalf("诊断应包含 %q，实际 %q", tc.contains, res.Message)
			}
		})
	}
}

// TestSetEqualsToleranceIsOrderIndependent 保证容差下的多重集判定与结果行顺序无关。
func TestSetEqualsToleranceIsOrderIndependent(t *testing.T) {
	a := Assertion{Op: OpSetEquals, Columns: []string{"v"}, Tolerance: floatPtr(1), ExpectedRows: [][]any{
		{float64(10)}, {float64(12)},
	}}
	cases := []struct {
		name string
		rows []Row
		want bool
	}{
		{"升序且可就近匹配", []Row{{"v": 10.0}, {"v": 11.0}}, true},
		{"降序需重分配", []Row{{"v": 11.0}, {"v": 10.0}}, true},
		{"字符串升序", []Row{{"v": "10"}, {"v": "11"}}, true},
		{"字符串降序", []Row{{"v": "11"}, {"v": "10"}}, true},
		{"超出容差", []Row{{"v": 11.0}, {"v": 14.0}}, false},
		{"行数不足", []Row{{"v": 10.0}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := EvaluateAssertion(a, tc.rows)
			if res.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v（%s）", tc.want, res.Passed, res.Message)
			}
			if tc.want {
				// 乱序结果不得因求值顺序改变判定。
				reversed := make([]Row, len(tc.rows))
				for i := range tc.rows {
					reversed[len(tc.rows)-1-i] = tc.rows[i]
				}
				if got := EvaluateAssertion(a, reversed); got.Passed != true {
					t.Fatalf("逆序结果应同样通过: %s", got.Message)
				}
			}
		})
	}
}

func TestUnknownAssertionOpFails(t *testing.T) {
	res := EvaluateAssertion(Assertion{Op: "gte"}, []Row{{"v": 1}})
	if res.Passed || !strings.Contains(res.Message, "不支持") {
		t.Fatalf("未知操作应判失败，实际: %v %s", res.Passed, res.Message)
	}
}

// TestDualModeConsistency 用模拟查询结果验证在线/离线两种序列化形态下判定一致。
// 在线侧 ClickHouse 先按 table 聚合 sum(rows)（同一表多分片合并为一行），
// 离线侧 tables_summary 使用 COUNT(DISTINCT table_name) 对齐，因此两侧最终计数必须同判。
func TestDualModeConsistency(t *testing.T) {
	const expectedTables = 10
	eqAssertion := Assertion{Op: OpEq, Column: "cnt", Expected: float64(expectedTables)}

	cases := []struct {
		name        string
		onlineRows  []Row
		offlineRows []Row
		want        bool
	}{
		{
			name:        "全部非空且同表多分片合并",
			onlineRows:  []Row{{"cnt": "10"}},
			offlineRows: []Row{{"cnt": int64(10)}},
			want:        true,
		},
		{
			name:        "存在空表",
			onlineRows:  []Row{{"cnt": "9"}},
			offlineRows: []Row{{"cnt": int64(9)}},
			want:        false,
		},
		{
			name:        "存在缺表",
			onlineRows:  []Row{{"cnt": "9"}},
			offlineRows: []Row{{"cnt": int64(9)}},
			want:        false,
		},
		{
			name:        "离线重复汇总行已在 SQL 内去重",
			onlineRows:  []Row{{"cnt": "10"}},
			offlineRows: []Row{{"cnt": int64(10)}},
			want:        true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			online := EvaluateAssertion(eqAssertion, tc.onlineRows)
			offline := EvaluateAssertion(eqAssertion, tc.offlineRows)
			if online.Passed != offline.Passed {
				t.Fatalf("双模判定不一致: online=%v(%s) offline=%v(%s)",
					online.Passed, online.Message, offline.Passed, offline.Message)
			}
			if online.Passed != tc.want {
				t.Fatalf("期望通过=%v，实际=%v", tc.want, online.Passed)
			}
		})
	}

	t.Run("无序多重集双模一致", func(t *testing.T) {
		a := Assertion{Op: OpSetEquals, Columns: []string{"table_name", "row_count"}, ExpectedRows: [][]any{
			{"dm_v_tr_etc_mx", float64(10)},
			{"pri_cust_contact_info", float64(3)},
		}}
		// 在线侧按 table 聚合后顺序不定且 64 位计数为字符串，离线侧为整数且顺序相反。
		online := EvaluateAssertion(a, []Row{
			{"table_name": "dm_v_tr_etc_mx", "row_count": "10"},
			{"table_name": "pri_cust_contact_info", "row_count": "3"},
		})
		offline := EvaluateAssertion(a, []Row{
			{"table_name": "pri_cust_contact_info", "row_count": int64(3)},
			{"table_name": "dm_v_tr_etc_mx", "row_count": int64(10)},
		})
		if !online.Passed || !offline.Passed {
			t.Fatalf("无序多重集双模应同时通过: online=%s offline=%s", online.Message, offline.Message)
		}
	})

	t.Run("非空核验双模一致", func(t *testing.T) {
		a := Assertion{Op: OpNotEmpty, MinRows: intPtr(1)}
		online := EvaluateAssertion(a, []Row{{"table": "t1"}, {"table": "t2"}})
		offline := EvaluateAssertion(a, []Row{{"table": "t1"}, {"table": "t2"}})
		if online.Passed != offline.Passed || !online.Passed {
			t.Fatalf("双模非空核验不一致: online=%v offline=%v", online.Passed, offline.Passed)
		}
	})
}

// benchSetEqualsRows 构造单列倒序数据，最终必须完全匹配（覆盖大量候选比较）。
func benchSetEqualsRows(n int) (Assertion, []Row) {
	expected := make([][]any, 0, n)
	for i := n; i >= 1; i-- {
		expected = append(expected, []any{float64(i)})
	}
	rows := make([]Row, 0, n)
	for i := 1; i <= n; i++ {
		rows = append(rows, Row{"v": strconv.Itoa(i)})
	}
	return Assertion{Op: OpSetEquals, Columns: []string{"v"}, ExpectedRows: expected}, rows
}

// BenchmarkSetEquals100 与 BenchmarkSetEquals1000 记录无序多重集匹配的内存分配趋势。
func BenchmarkSetEquals100(b *testing.B)  { benchmarkSetEquals(b, 100) }
func BenchmarkSetEquals1000(b *testing.B) { benchmarkSetEquals(b, 1000) }

func benchmarkSetEquals(b *testing.B, n int) {
	assertion, rows := benchSetEqualsRows(n)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if res := EvaluateAssertion(assertion, rows); !res.Passed {
			b.Fatalf("期望通过，实际失败: %s", res.Message)
		}
	}
}
