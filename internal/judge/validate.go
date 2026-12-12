package judge

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

// identifierPattern 约束表名、槽位键与列名等标识符。
var identifierPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

// 离线 CSV 槽位允许的列类型。
var allowedColumnTypes = map[string]bool{"TEXT": true, "INTEGER": true, "REAL": true}

// ScoreEpsilon 是规则总分与实验满分比对的判定精度。
const ScoreEpsilon = 1e-6

// Validate 校验规则结构并归一化默认值（min_match_ratio 缺省 1.0、match_mode 缺省 line）。
func (p *TestUnitPayload) Validate() error {
	seenTables := make(map[string]bool, len(p.ExpectedTables))
	for _, table := range p.ExpectedTables {
		if !identifierPattern.MatchString(table) {
			return fmt.Errorf("expected_tables 中的 %q 不是合法表名", table)
		}
		if seenTables[table] {
			return fmt.Errorf("expected_tables 中的 %q 重复", table)
		}
		seenTables[table] = true
	}
	if err := p.WatermarkRule.validate(); err != nil {
		return err
	}
	onlineScores := make(map[string]float64, len(p.OnlineRules))
	for i := range p.OnlineRules {
		rule := &p.OnlineRules[i]
		if err := rule.validate("在线"); err != nil {
			return err
		}
		if _, dup := onlineScores[rule.CheckID]; dup {
			return fmt.Errorf("在线 check_id %q 重复", rule.CheckID)
		}
		onlineScores[rule.CheckID] = rule.Score
	}
	offlineScores, err := p.OfflineSlotsAndRules.validate()
	if err != nil {
		return err
	}
	// 水印核验与 SQL 检查项共用逐项结果列表，启用水印时 check_id 不得与任一检查项重复。
	if p.WatermarkRule.CheckID != "" {
		if _, dup := onlineScores[p.WatermarkRule.CheckID]; dup {
			return fmt.Errorf("水印规则 check_id %q 与在线检查项重复", p.WatermarkRule.CheckID)
		}
		if _, dup := offlineScores[p.WatermarkRule.CheckID]; dup {
			return fmt.Errorf("水印规则 check_id %q 与离线检查项重复", p.WatermarkRule.CheckID)
		}
	}
	total := p.TotalScore()
	if total <= 0 {
		return fmt.Errorf("规则总分必须大于 0")
	}
	if total > 9999.99 {
		return fmt.Errorf("规则总分 %.2f 超过 9999.99", total)
	}
	if len(onlineScores) > 0 && len(offlineScores) > 0 {
		if len(onlineScores) != len(offlineScores) {
			return fmt.Errorf("在线与离线 check_id 数量不一致：%d vs %d", len(onlineScores), len(offlineScores))
		}
		for id, score := range onlineScores {
			offlineScore, ok := offlineScores[id]
			if !ok {
				return fmt.Errorf("离线规则缺少在线 check_id %q", id)
			}
			if math.Abs(offlineScore-score) > ScoreEpsilon {
				return fmt.Errorf("check_id %q 的在线分值 %.2f 与离线分值 %.2f 不一致", id, score, offlineScore)
			}
		}
	}
	return nil
}

// TotalScore 返回规则总分；在线与离线同构时不重复累加。
func (p *TestUnitPayload) TotalScore() float64 {
	total := p.WatermarkRule.Score
	if len(p.OnlineRules) > 0 {
		for _, rule := range p.OnlineRules {
			total += rule.Score
		}
		return total
	}
	for _, rule := range p.OfflineSlotsAndRules.Rules {
		total += rule.Score
	}
	return total
}

// HasOnlineRules 判断是否声明了在线 SQL 检查项。
func (p *TestUnitPayload) HasOnlineRules() bool { return len(p.OnlineRules) > 0 }

// HasOfflineRules 判断是否声明了离线 SQL 检查项。
func (p *TestUnitPayload) HasOfflineRules() bool { return len(p.OfflineSlotsAndRules.Rules) > 0 }

func (w *WatermarkRule) validate() error {
	if w.CheckID == "" && w.Score == 0 {
		return nil
	}
	if !identifierPattern.MatchString(w.CheckID) {
		return fmt.Errorf("水印规则 check_id %q 不合法", w.CheckID)
	}
	if w.Score <= 0 || w.Score > 9999.99 {
		return fmt.Errorf("水印规则分值必须在 (0, 9999.99] 范围内")
	}
	if strings.TrimSpace(w.Title) == "" {
		return fmt.Errorf("水印规则标题不能为空")
	}
	if w.MatchMode == "" {
		w.MatchMode = WatermarkMatchLine
	}
	if w.MatchMode != WatermarkMatchLine && w.MatchMode != WatermarkMatchContains {
		return fmt.Errorf("水印匹配模式只支持 line 或 contains")
	}
	if w.MinMatchRatio == 0 {
		w.MinMatchRatio = 1
	}
	if w.MinMatchRatio < 0 || w.MinMatchRatio > 1 {
		return fmt.Errorf("水印匹配阈值必须在 (0, 1] 范围内")
	}
	return nil
}

func (r *CheckRule) validate(mode string) error {
	if !identifierPattern.MatchString(r.CheckID) {
		return fmt.Errorf("%s检查项 check_id %q 不合法", mode, r.CheckID)
	}
	if strings.TrimSpace(r.Title) == "" {
		return fmt.Errorf("%s检查项 %s 的标题不能为空", mode, r.CheckID)
	}
	if r.Score <= 0 || r.Score > 9999.99 {
		return fmt.Errorf("%s检查项 %s 的分值必须在 (0, 9999.99] 范围内", mode, r.CheckID)
	}
	if strings.TrimSpace(r.SQL) == "" {
		return fmt.Errorf("%s检查项 %s 缺少 SQL", mode, r.CheckID)
	}
	if err := r.Assertion.Validate(); err != nil {
		return fmt.Errorf("%s检查项 %s：%w", mode, r.CheckID, err)
	}
	return nil
}

// Validate 校验断言结构完整性。
func (a *Assertion) Validate() error {
	if err := a.validateTolerance(); err != nil {
		return err
	}
	switch a.Op {
	case OpEq:
		if a.Column == "" {
			return fmt.Errorf("eq 断言缺少 column")
		}
		if a.Expected == nil {
			return fmt.Errorf("eq 断言缺少 expected")
		}
		return validateExpectedValue(a.Expected)
	case OpRange:
		if a.Column == "" {
			return fmt.Errorf("range 断言缺少 column")
		}
		if a.Min == nil && a.Max == nil {
			return fmt.Errorf("range 断言至少需要 min 或 max")
		}
		if a.Min != nil && a.Max != nil && *a.Min > *a.Max {
			return fmt.Errorf("range 断言的 min 不能大于 max")
		}
		return nil
	case OpNotEmpty:
		if a.MinRows != nil && *a.MinRows < 0 {
			return fmt.Errorf("not_empty 断言的 min_rows 不能为负数")
		}
		return nil
	case OpSetEquals:
		if len(a.Columns) == 0 {
			return fmt.Errorf("set_equals 断言缺少 columns")
		}
		for _, column := range a.Columns {
			if column == "" {
				return fmt.Errorf("set_equals 断言存在空列名")
			}
		}
		if len(a.ExpectedRows) == 0 {
			return fmt.Errorf("set_equals 断言缺少 expected_rows")
		}
		for _, row := range a.ExpectedRows {
			if len(row) != len(a.Columns) {
				return fmt.Errorf("set_equals 断言期望行列数 %d 与 columns 数量 %d 不一致", len(row), len(a.Columns))
			}
			for _, cell := range row {
				if cell == nil {
					continue // NULL 单元格按“只匹配实际 NULL”参与多重集比对
				}
				if err := validateExpectedValue(cell); err != nil {
					return err
				}
			}
		}
		return nil
	case "":
		return fmt.Errorf("检查项缺少 assertion")
	default:
		return fmt.Errorf("不支持的断言操作 %q", a.Op)
	}
}

// Validate 同时约束容差必须为非负，避免负容差让数值断言恒判失败。
func (a *Assertion) validateTolerance() error {
	if a.Tolerance != nil && *a.Tolerance < 0 {
		return fmt.Errorf("断言容差不能为负数")
	}
	return nil
}

func validateExpectedValue(v any) error {
	switch v.(type) {
	case string, float64, float32, int, int8, int16, int32, int64:
		return nil
	default:
		return fmt.Errorf("断言期望值只支持字符串或数值，得到 %T", v)
	}
}

// validate 校验离线槽位与检查项，返回 check_id 到分值的映射。
func (o *OfflineConfig) validate() (map[string]float64, error) {
	slotKeys := make(map[string]bool, len(o.Slots))
	tableNames := make(map[string]bool, len(o.Slots))
	for i := range o.Slots {
		slot := &o.Slots[i]
		if !identifierPattern.MatchString(slot.SlotKey) {
			return nil, fmt.Errorf("离线槽位 slot_key %q 不合法", slot.SlotKey)
		}
		if slotKeys[slot.SlotKey] {
			return nil, fmt.Errorf("离线槽位 slot_key %q 重复", slot.SlotKey)
		}
		slotKeys[slot.SlotKey] = true
		if strings.TrimSpace(slot.Filename) == "" {
			return nil, fmt.Errorf("离线槽位 %s 缺少 filename", slot.SlotKey)
		}
		if !identifierPattern.MatchString(slot.TableName) {
			return nil, fmt.Errorf("离线槽位 %s 的 table_name %q 不合法", slot.SlotKey, slot.TableName)
		}
		if tableNames[slot.TableName] {
			return nil, fmt.Errorf("离线槽位 table_name %q 重复", slot.TableName)
		}
		tableNames[slot.TableName] = true
		if slot.MaxRows <= 0 {
			return nil, fmt.Errorf("离线槽位 %s 的 max_rows 必须为正整数", slot.SlotKey)
		}
		if len(slot.Columns) == 0 {
			return nil, fmt.Errorf("离线槽位 %s 至少需要一列", slot.SlotKey)
		}
		columnNames := make(map[string]bool, len(slot.Columns))
		for _, column := range slot.Columns {
			if !identifierPattern.MatchString(column.Name) {
				return nil, fmt.Errorf("离线槽位 %s 的列名 %q 不合法", slot.SlotKey, column.Name)
			}
			if columnNames[column.Name] {
				return nil, fmt.Errorf("离线槽位 %s 的列 %q 重复", slot.SlotKey, column.Name)
			}
			columnNames[column.Name] = true
			if !allowedColumnTypes[column.Type] {
				return nil, fmt.Errorf("离线槽位 %s 的列 %q 类型 %q 不支持", slot.SlotKey, column.Name, column.Type)
			}
		}
	}

	scores := make(map[string]float64, len(o.Rules))
	for i := range o.Rules {
		rule := &o.Rules[i]
		if err := rule.validate("离线"); err != nil {
			return nil, err
		}
		if _, dup := scores[rule.CheckID]; dup {
			return nil, fmt.Errorf("离线 check_id %q 重复", rule.CheckID)
		}
		scores[rule.CheckID] = rule.Score
	}
	return scores, nil
}
