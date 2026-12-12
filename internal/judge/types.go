// Package judge 定义自动评测的规则结构、断言求值器与双模执行策略。
package judge

// 断言操作符。
const (
	OpEq        = "eq"
	OpRange     = "range"
	OpNotEmpty  = "not_empty"
	OpSetEquals = "set_equals"
)

// 水印匹配模式。
const (
	WatermarkMatchLine     = "line"
	WatermarkMatchContains = "contains"
)

// 检查项状态。
const (
	StatusPass    = "PASS"
	StatusFail    = "FAIL"
	StatusTimeout = "TIMEOUT"
)

// Assertion 是单条检查项的结果断言。
// 期望值为数值时，实际值允许为 JSON 数值或纯十进制数值字符串（兼容 ClickHouse 64 位整数序列化）；
// 期望值为字符串时严格精确比对，并与 NULL 明确区分。
type Assertion struct {
	Op           string   `json:"op"`
	Column       string   `json:"column,omitempty"`
	Columns      []string `json:"columns,omitempty"`
	Expected     any      `json:"expected,omitempty"`
	Tolerance    *float64 `json:"tolerance,omitempty"`
	Min          *float64 `json:"min,omitempty"`
	Max          *float64 `json:"max,omitempty"`
	MinRows      *int     `json:"min_rows,omitempty"`
	ExpectedRows [][]any  `json:"expected_rows,omitempty"`
}

// CheckRule 是单条 SQL 检查项；在线与离线通过同一 check_id 对齐同一逻辑对象。
type CheckRule struct {
	CheckID   string    `json:"check_id"`
	Title     string    `json:"title"`
	Score     float64   `json:"score"`
	SQL       string    `json:"sql"`
	Assertion Assertion `json:"assertion"`
}

// WatermarkRule 是 Kafka 专属水印核验规则，采用阈值达标制计分。
type WatermarkRule struct {
	CheckID       string  `json:"check_id"`
	Title         string  `json:"title"`
	Score         float64 `json:"score"`
	MinMatchRatio float64 `json:"min_match_ratio"`
	MatchMode     string  `json:"match_mode"`
}

// OfflineColumn 是离线 CSV 槽位的列定义。
type OfflineColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// OfflineSlot 是离线 CSV 槽位定义。
type OfflineSlot struct {
	SlotKey   string          `json:"slot_key"`
	Filename  string          `json:"filename"`
	TableName string          `json:"table_name"`
	Required  bool            `json:"required"`
	MaxRows   int             `json:"max_rows"`
	Columns   []OfflineColumn `json:"columns"`
}

// OfflineConfig 是离线模式的槽位与检查项集合。
type OfflineConfig struct {
	Slots []OfflineSlot `json:"slots"`
	Rules []CheckRule   `json:"rules"`
}

// TestUnitPayload 是 TestUnit 可执行规则集合，也是不可变快照的 payload 结构。
type TestUnitPayload struct {
	Version              int           `json:"version"`
	ExpectedTables       []string      `json:"expected_tables"`
	WatermarkRule        WatermarkRule `json:"watermark_rule"`
	OnlineRules          []CheckRule   `json:"online_rules"`
	OfflineSlotsAndRules OfflineConfig `json:"offline_slots_and_rules"`
	ExportScriptHint     string        `json:"export_script_hint"`
}

// CheckResultItem 是单条检查项的评测明细。
type CheckResultItem struct {
	CheckID string  `json:"check_id"`
	Title   string  `json:"title"`
	Score   float64 `json:"score"`
	Awarded float64 `json:"awarded"`
	Status  string  `json:"status"`
	Message string  `json:"message"`
}
