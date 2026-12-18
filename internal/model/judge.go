package model

import (
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
)

// 提交评测状态。
const (
	TestStatusNotTested     = "NOT_TESTED"
	TestStatusQueued        = "QUEUED"
	TestStatusTesting       = "TESTING"
	TestStatusPassed        = "PASSED"
	TestStatusPartialPassed = "PARTIAL_PASSED"
	TestStatusFailed        = "FAILED"
	TestStatusSystemError   = "SYSTEM_ERROR"
)

// TestUnit 是评测规则集合的当前版本；历史版本只存在于 test_unit_snapshots。
type TestUnit struct {
	ID                   int64               `gorm:"column:id;primaryKey"`
	Version              int                 `gorm:"column:version"`
	Description          string              `gorm:"column:description"`
	ExpectedTables       []string            `gorm:"column:expected_tables;type:jsonb;serializer:json"`
	WatermarkRule        judge.WatermarkRule `gorm:"column:watermark_rule;type:jsonb;serializer:json"`
	OnlineRules          []judge.CheckRule   `gorm:"column:online_rules;type:jsonb;serializer:json"`
	OfflineSlotsAndRules judge.OfflineConfig `gorm:"column:offline_slots_and_rules;type:jsonb;serializer:json"`
	ExportScriptHint     string              `gorm:"column:export_script_hint"`
	CreatedAt            time.Time           `gorm:"column:created_at"`
	UpdatedAt            time.Time           `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (TestUnit) TableName() string { return "test_units" }

// TestUnitSnapshot 是不可变规则快照，评测入队后只按 (test_unit_id, version) 读取。
type TestUnitSnapshot struct {
	ID         int64                 `gorm:"column:id;primaryKey"`
	TestUnitID int64                 `gorm:"column:test_unit_id"`
	Version    int                   `gorm:"column:version"`
	Payload    judge.TestUnitPayload `gorm:"column:payload;type:jsonb;serializer:json"`
	CreatedAt  time.Time             `gorm:"column:created_at"`
}

// TableName 显式绑定表名。
func (TestUnitSnapshot) TableName() string { return "test_unit_snapshots" }

// OfflineFile 是离线 CSV 槽位的落盘元数据。
type OfflineFile struct {
	Path     string `json:"path"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

// MemberSnapshot 是批阅固化的成员归属，调组后仍按快照归属成绩。
type MemberSnapshot struct {
	UserID    int64   `json:"user_id"`
	StudentID string  `json:"student_id"`
	RealName  string  `json:"real_name"`
	Weight    float64 `json:"weight"`
	Offset    float64 `json:"offset"`
}

// MemberAdjustment 是单成员的个人系数微调。
type MemberAdjustment struct {
	Weight float64 `json:"weight"`
	Offset float64 `json:"offset"`
}

// Submission 是学生的一次独立提交；评测与批阅字段按文档口径分列。
type Submission struct {
	ID                   int64                       `gorm:"column:id;primaryKey"`
	ExperimentID         int64                       `gorm:"column:experiment_id"`
	GroupID              int64                       `gorm:"column:group_id"`
	SubmitterID          int64                       `gorm:"column:submitter_id"`
	UsedEvalMode         string                      `gorm:"column:used_eval_mode"`
	BaseSubmissionID     *int64                      `gorm:"column:base_submission_id"`
	ChangedFields        []string                    `gorm:"column:changed_fields;type:jsonb;serializer:json"`
	IsFinal              bool                        `gorm:"column:is_final"`
	FinalManualSelected  bool                        `gorm:"column:final_manual_selected"`
	ReportPath           string                      `gorm:"column:report_path"`
	ReportFilename       string                      `gorm:"column:report_filename"`
	CodePath             string                      `gorm:"column:code_path"`
	CodeFilename         string                      `gorm:"column:code_filename"`
	WatermarkPath        string                      `gorm:"column:watermark_path"`
	OfflineFiles         map[string]OfflineFile      `gorm:"column:offline_files;type:jsonb;serializer:json"`
	CHAuthParamsEnc      string                      `gorm:"column:ch_auth_params_enc"`
	TestUnitID           *int64                      `gorm:"column:test_unit_id"`
	TestUnitVersion      *int                        `gorm:"column:test_unit_version"`
	WatermarkSnapshot    []string                    `gorm:"column:watermark_snapshot;type:jsonb;serializer:json"`
	RunSeq               int                         `gorm:"column:run_seq"`
	TestStatus           string                      `gorm:"column:test_status"`
	QueuedAt             *time.Time                  `gorm:"column:queued_at"`
	StartedAt            *time.Time                  `gorm:"column:started_at"`
	JudgedAt             *time.Time                  `gorm:"column:judged_at"`
	ValidRunSeq          *int                        `gorm:"column:valid_run_seq"`
	ValidJudgedAt        *time.Time                  `gorm:"column:valid_judged_at"`
	LastError            string                      `gorm:"column:last_error"`
	AutoScore            float64                     `gorm:"column:auto_score"`
	ScoreInheritedFromID *int64                      `gorm:"column:score_inherited_from_id"`
	ValidationResults    []judge.CheckResultItem     `gorm:"column:validation_results;type:jsonb;serializer:json"`
	GradedAutoScore      *float64                    `gorm:"column:graded_auto_score"`
	GradedRunSeq         *int                        `gorm:"column:graded_run_seq"`
	GradedResults        []judge.CheckResultItem     `gorm:"column:graded_results_snapshot;type:jsonb;serializer:json"`
	ManualScore          *float64                    `gorm:"column:manual_score"`
	BonusScore           float64                     `gorm:"column:bonus_score"`
	ReviewComment        string                      `gorm:"column:review_comment"`
	ReviewerID           *int64                      `gorm:"column:reviewer_id"`
	ReviewedAt           *time.Time                  `gorm:"column:reviewed_at"`
	MemberSnapshot       []MemberSnapshot            `gorm:"column:member_snapshot;type:jsonb;serializer:json"`
	MemberAdjustments    map[string]MemberAdjustment `gorm:"column:member_adjustments;type:jsonb;serializer:json"`
	CreatedAt            time.Time                   `gorm:"column:created_at"`
	UpdatedAt            time.Time                   `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (Submission) TableName() string { return "submissions" }

// BeforeSave 保证 JSONB 非空列写入空数组/空对象，避免零值被序列化成 SQL NULL。
func (s *Submission) BeforeSave(*gorm.DB) error {
	if s.OfflineFiles == nil {
		s.OfflineFiles = map[string]OfflineFile{}
	}
	if s.ChangedFields == nil {
		s.ChangedFields = []string{}
	}
	if s.ValidationResults == nil {
		s.ValidationResults = []judge.CheckResultItem{}
	}
	if s.MemberAdjustments == nil {
		s.MemberAdjustments = map[string]MemberAdjustment{}
	}
	return nil
}
