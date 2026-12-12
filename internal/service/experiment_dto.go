package service

import (
	"time"

	"njudilab/internal/model"
)

// ExperimentSummaryDTO 是实验列表摘要。
type ExperimentSummaryDTO struct {
	ID                 int64      `json:"id"`
	Category           string     `json:"category"`
	Title              string     `json:"title"`
	Description        string     `json:"description"`
	EvalMode           string     `json:"eval_mode"`
	AutoMaxScore       float64    `json:"auto_max_score"`
	ManualMaxScore     float64    `json:"manual_max_score"`
	ScoreCap           *float64   `json:"score_cap"`
	Deadline           *time.Time `json:"deadline"`
	TestUnitID         *int64     `json:"test_unit_id"`
	Archived           bool       `json:"archived"`
	HasPDF             bool       `json:"has_pdf"`
	PDFFilename        string     `json:"pdf_filename"`
	HasAttachment      bool       `json:"has_attachment"`
	AttachmentFilename string     `json:"attachment_filename"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// ExperimentDetailDTO 是实验详情；绑定的规则会附带脱敏 submission_spec。
type ExperimentDetailDTO struct {
	ExperimentSummaryDTO
	MarkdownContent string             `json:"markdown_content"`
	SubmissionSpec  *SubmissionSpecDTO `json:"submission_spec"`
}

// ExperimentInput 是创建/全量更新实验的请求体。
type ExperimentInput struct {
	Category        string     `json:"category"`
	Title           string     `json:"title"`
	Description     string     `json:"description"`
	MarkdownContent string     `json:"markdown_content"`
	EvalMode        string     `json:"eval_mode"`
	AutoMaxScore    float64    `json:"auto_max_score"`
	ManualMaxScore  float64    `json:"manual_max_score"`
	ScoreCap        *float64   `json:"score_cap"`
	Deadline        *time.Time `json:"deadline"`
	Archived        bool       `json:"archived"`
}

func toExperimentSummary(e *model.Experiment) ExperimentSummaryDTO {
	return ExperimentSummaryDTO{
		ID: e.ID, Category: e.Category, Title: e.Title, Description: e.Description,
		EvalMode: e.EvalMode, AutoMaxScore: e.AutoMaxScore, ManualMaxScore: e.ManualMaxScore,
		ScoreCap: e.ScoreCap, Deadline: e.Deadline, TestUnitID: e.TestUnitID, Archived: e.Archived,
		HasPDF: e.PDFPath != "", PDFFilename: e.PDFFilename,
		HasAttachment: e.AttachmentPath != "", AttachmentFilename: e.AttachmentFilename,
		CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
	}
}

func toExperimentDetail(e *model.Experiment) *ExperimentDetailDTO {
	return &ExperimentDetailDTO{
		ExperimentSummaryDTO: toExperimentSummary(e),
		MarkdownContent:      e.MarkdownContent,
		SubmissionSpec:       nil,
	}
}
