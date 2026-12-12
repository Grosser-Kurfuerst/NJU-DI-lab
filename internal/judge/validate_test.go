package judge

import (
	"strings"
	"testing"
)

func validPayload() TestUnitPayload {
	return TestUnitPayload{
		ExpectedTables: []string{"pri_cust_contact_info", "dm_v_tr_etc_mx"},
		WatermarkRule: WatermarkRule{
			CheckID: "wm_group_verify", Title: "Kafka 专属水印核验", Score: 10,
		},
		OnlineRules: []CheckRule{{
			CheckID: "offline_tables_nonempty_count", Title: "10 张离线表存在且非空核验", Score: 20,
			SQL:       "SELECT count() AS cnt FROM system.tables",
			Assertion: Assertion{Op: OpEq, Column: "cnt", Expected: float64(10)},
		}},
		OfflineSlotsAndRules: OfflineConfig{
			Slots: []OfflineSlot{{
				SlotKey: "tables_summary", Filename: "tables_summary.csv", TableName: "tables_summary",
				Required: true, MaxRows: 500,
				Columns: []OfflineColumn{
					{Name: "table_name", Type: "TEXT", Required: true},
					{Name: "row_count", Type: "INTEGER", Required: true},
				},
			}},
			Rules: []CheckRule{{
				CheckID: "offline_tables_nonempty_count", Title: "10 张离线表存在且非空核验", Score: 20,
				SQL:       "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary",
				Assertion: Assertion{Op: OpEq, Column: "cnt", Expected: float64(10)},
			}},
		},
	}
}

func TestValidateAcceptsDocumentedPayload(t *testing.T) {
	payload := validPayload()
	if err := payload.Validate(); err != nil {
		t.Fatalf("文档示例规则应通过校验: %v", err)
	}
	if payload.WatermarkRule.MatchMode != WatermarkMatchLine {
		t.Fatalf("match_mode 应归一化为 line，得到 %q", payload.WatermarkRule.MatchMode)
	}
	if payload.WatermarkRule.MinMatchRatio != 1 {
		t.Fatalf("min_match_ratio 应归一化为 1，得到 %v", payload.WatermarkRule.MinMatchRatio)
	}
	if total := payload.TotalScore(); total != 30 {
		t.Fatalf("总分应为 30（在线离线同构不重复累加），得到 %v", total)
	}
	if !payload.HasOnlineRules() || !payload.HasOfflineRules() {
		t.Fatal("双模规则应同时声明在线与离线检查项")
	}
}

func TestValidateRejectsBrokenPayloads(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(p *TestUnitPayload)
		contains string
	}{
		{"重复在线 check_id", func(p *TestUnitPayload) {
			p.OnlineRules = append(p.OnlineRules, p.OnlineRules[0])
			p.OfflineSlotsAndRules.Rules = append(p.OfflineSlotsAndRules.Rules, p.OfflineSlotsAndRules.Rules[0])
		}, "重复"},
		{"非法 check_id", func(p *TestUnitPayload) { p.OnlineRules[0].CheckID = "1bad" }, "不合法"},
		{"非法表名", func(p *TestUnitPayload) { p.ExpectedTables = []string{"bad-table"} }, "合法表名"},
		{"总分非正", func(p *TestUnitPayload) {
			p.WatermarkRule = WatermarkRule{}
			p.OnlineRules = nil
			p.OfflineSlotsAndRules.Rules = nil
		}, "总分必须大于 0"},
		{"双模分值不一致", func(p *TestUnitPayload) { p.OfflineSlotsAndRules.Rules[0].Score = 15 }, "不一致"},
		{"双模 check_id 不对齐", func(p *TestUnitPayload) {
			p.OnlineRules = append(p.OnlineRules, CheckRule{
				CheckID: "another", Title: "另一个", Score: 20,
				SQL:       "SELECT 1",
				Assertion: Assertion{Op: OpNotEmpty},
			})
		}, "数量不一致"},
		{"槽位 slot_key 重复", func(p *TestUnitPayload) {
			p.OfflineSlotsAndRules.Slots = append(p.OfflineSlotsAndRules.Slots, p.OfflineSlotsAndRules.Slots[0])
		}, "slot_key"},
		{"槽位列类型不支持", func(p *TestUnitPayload) {
			p.OfflineSlotsAndRules.Slots[0].Columns[0].Type = "BLOB"
		}, "类型"},
		{"槽位 max_rows 非法", func(p *TestUnitPayload) {
			p.OfflineSlotsAndRules.Slots[0].MaxRows = 0
		}, "max_rows"},
		{"水印缺 check_id", func(p *TestUnitPayload) { p.WatermarkRule.CheckID = "" }, "check_id"},
		{"水印阈值越界", func(p *TestUnitPayload) { p.WatermarkRule.MinMatchRatio = 1.5 }, "匹配阈值"},
		{"水印匹配模式非法", func(p *TestUnitPayload) { p.WatermarkRule.MatchMode = "regex" }, "匹配模式"},
		{"检查项缺少 SQL", func(p *TestUnitPayload) { p.OnlineRules[0].SQL = "  " }, "缺少 SQL"},
		{"检查项分值非正", func(p *TestUnitPayload) { p.OnlineRules[0].Score = 0 }, "分值"},
		{"水印与在线检查项同号", func(p *TestUnitPayload) {
			p.WatermarkRule.CheckID = p.OnlineRules[0].CheckID
		}, "与在线检查项重复"},
		{"水印与离线检查项同号", func(p *TestUnitPayload) {
			p.OfflineSlotsAndRules.Rules[0].CheckID = "offline_only_check"
			p.WatermarkRule.CheckID = "offline_only_check"
		}, "与离线检查项重复"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := validPayload()
			tc.mutate(&payload)
			err := payload.Validate()
			if err == nil {
				t.Fatal("应校验失败")
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("错误信息应包含 %q，实际 %q", tc.contains, err.Error())
			}
		})
	}
}

func TestAssertionValidate(t *testing.T) {
	cases := []struct {
		name     string
		assert   Assertion
		contains string
	}{
		{"缺少操作", Assertion{Column: "v"}, "缺少 assertion"},
		{"未知操作", Assertion{Op: "gte", Column: "v"}, "不支持"},
		{"eq 缺列", Assertion{Op: OpEq, Expected: float64(1)}, "column"},
		{"eq 缺期望值", Assertion{Op: OpEq, Column: "v"}, "expected"},
		{"eq 期望值类型不支持", Assertion{Op: OpEq, Column: "v", Expected: true}, "字符串或数值"},
		{"range 缺边界", Assertion{Op: OpRange, Column: "v"}, "min 或 max"},
		{"range 边界倒置", Assertion{Op: OpRange, Column: "v", Min: floatPtr(5), Max: floatPtr(1)}, "min 不能大于 max"},
		{"not_empty 负数行数", Assertion{Op: OpNotEmpty, MinRows: intPtr(-1)}, "负数"},
		{"set_equals 缺列", Assertion{Op: OpSetEquals, ExpectedRows: [][]any{{1}}}, "columns"},
		{"set_equals 缺期望行", Assertion{Op: OpSetEquals, Columns: []string{"v"}}, "expected_rows"},
		{"set_equals 行宽不一致", Assertion{Op: OpSetEquals, Columns: []string{"a", "b"}, ExpectedRows: [][]any{{1}}}, "不一致"},
		{"set_equals 单元格类型非法", Assertion{Op: OpSetEquals, Columns: []string{"a"}, ExpectedRows: [][]any{{true}}}, "字符串或数值"},
		{"负容差", Assertion{Op: OpEq, Column: "v", Expected: float64(1), Tolerance: floatPtr(-1)}, "负数"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.assert.Validate()
			if err == nil {
				t.Fatal("应校验失败")
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("错误信息应包含 %q，实际 %q", tc.contains, err.Error())
			}
		})
	}

	ok := []Assertion{
		{Op: OpEq, Column: "v", Expected: "001"},
		{Op: OpRange, Column: "v", Min: floatPtr(1)},
		{Op: OpNotEmpty},
		{Op: OpSetEquals, Columns: []string{"a", "b"}, ExpectedRows: [][]any{{"x", float64(1)}}},
		{Op: OpSetEquals, Columns: []string{"a"}, ExpectedRows: [][]any{{nil}}},
	}
	for _, a := range ok {
		if err := a.Validate(); err != nil {
			t.Fatalf("合法断言 %+v 不应报错: %v", a, err)
		}
	}
}
