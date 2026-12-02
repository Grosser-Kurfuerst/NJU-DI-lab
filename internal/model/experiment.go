package model

import "time"

// Experiment 是实验内容；M1 阶段 test_unit_id 恒为 NULL。
type Experiment struct {
	ID                 int64      `gorm:"column:id;primaryKey"`
	Category           string     `gorm:"column:category"`
	Title              string     `gorm:"column:title"`
	Description        string     `gorm:"column:description"`
	MarkdownContent    string     `gorm:"column:markdown_content"`
	PDFPath            string     `gorm:"column:pdf_path"`
	PDFFilename        string     `gorm:"column:pdf_filename"`
	AttachmentPath     string     `gorm:"column:attachment_path"`
	AttachmentFilename string     `gorm:"column:attachment_filename"`
	EvalMode           string     `gorm:"column:eval_mode"`
	AutoMaxScore       float64    `gorm:"column:auto_max_score"`
	ManualMaxScore     float64    `gorm:"column:manual_max_score"`
	ScoreCap           *float64   `gorm:"column:score_cap"`
	Deadline           *time.Time `gorm:"column:deadline"`
	TestUnitID         *int64     `gorm:"column:test_unit_id"`
	Archived           bool       `gorm:"column:archived"`
	CreatedAt          time.Time  `gorm:"column:created_at"`
	UpdatedAt          time.Time  `gorm:"column:updated_at"`
}

// TableName 显式绑定表名。
func (Experiment) TableName() string { return "experiments" }

// 评测模式。
const (
	EvalModeOnline  = "ONLINE"
	EvalModeOffline = "OFFLINE"
	EvalModeBoth    = "BOTH"
)
