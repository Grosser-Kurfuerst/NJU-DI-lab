package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// SubmissionChecker 是 M3 接入提交后替换的删除保护扩展点。
type SubmissionChecker interface {
	HasSubmissionsTx(tx *gorm.DB, experimentID int64) (bool, error)
}

// NoopSubmissionChecker 在 M1 阶段恒无提交。
type NoopSubmissionChecker struct{}

// HasSubmissionsTx 恒返回 false。
func (NoopSubmissionChecker) HasSubmissionsTx(*gorm.DB, int64) (bool, error) { return false, nil }

// ExperimentService 负责实验 CRUD、受控文件发布与归档可见性。
type ExperimentService struct {
	db                 *gorm.DB
	store              *filestore.Store
	checker            SubmissionChecker
	maxPDFBytes        int64
	maxAttachmentBytes int64
}

// NewExperimentService 构造实验服务。
func NewExperimentService(db *gorm.DB, store *filestore.Store, checker SubmissionChecker,
	maxPDFBytes, maxAttachmentBytes int64) *ExperimentService {
	if checker == nil {
		checker = NoopSubmissionChecker{}
	}
	return &ExperimentService{
		db: db, store: store, checker: checker,
		maxPDFBytes: maxPDFBytes, maxAttachmentBytes: maxAttachmentBytes,
	}
}

// List 返回实验摘要；学生恒过滤归档实验。
func (s *ExperimentService) List(ctx context.Context, category string, includeArchived, staff bool) ([]ExperimentSummaryDTO, error) {
	q := s.db.WithContext(ctx).Model(&model.Experiment{})
	if !staff || !includeArchived {
		q = q.Where("archived = FALSE")
	}
	if category != "" {
		q = q.Where("category = ?", category)
	}
	var experiments []model.Experiment
	if err := q.Order("id ASC").Find(&experiments).Error; err != nil {
		return nil, err
	}
	items := make([]ExperimentSummaryDTO, 0, len(experiments))
	for i := range experiments {
		items = append(items, toExperimentSummary(&experiments[i]))
	}
	return items, nil
}

// Get 返回实验详情；学生读归档实验一律 404。
func (s *ExperimentService) Get(ctx context.Context, id int64, staff bool) (*ExperimentDetailDTO, error) {
	var e model.Experiment
	err := s.db.WithContext(ctx).First(&e, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("实验不存在")
	}
	if err != nil {
		return nil, err
	}
	if e.Archived && !staff {
		return nil, response.NotFound("实验不存在")
	}
	return s.detailWithSpec(ctx, &e)
}

// detailWithSpec 按实验绑定的规则生成脱敏提交规格。
func (s *ExperimentService) detailWithSpec(ctx context.Context, e *model.Experiment) (*ExperimentDetailDTO, error) {
	dto := toExperimentDetail(e)
	var unit *model.TestUnit
	if e.TestUnitID != nil {
		var loaded model.TestUnit
		err := s.db.WithContext(ctx).First(&loaded, *e.TestUnitID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err == nil {
			unit = &loaded
		}
	}
	dto.SubmissionSpec = buildSubmissionSpec(e, unit)
	return dto, nil
}

// Create 创建实验；M1 忽略外部 test_unit_id 并强制未归档。
func (s *ExperimentService) Create(ctx context.Context, in ExperimentInput) (*ExperimentDetailDTO, error) {
	if err := validateExperimentInput(&in); err != nil {
		return nil, err
	}
	now := time.Now()
	e := model.Experiment{
		Category: in.Category, Title: in.Title, Description: in.Description,
		MarkdownContent: in.MarkdownContent, EvalMode: in.EvalMode,
		AutoMaxScore: in.AutoMaxScore, ManualMaxScore: in.ManualMaxScore,
		ScoreCap: in.ScoreCap, Deadline: in.Deadline, Archived: false,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.db.WithContext(ctx).Create(&e).Error; err != nil {
		return nil, err
	}
	return toExperimentDetail(&e), nil
}

// Update 全量替换实验字段；显式传 null 会清除 deadline/score_cap 并解除归档。
// 事务按 test_units（id ASC）→ experiments 全局锁序先锁定规则单元，再复核满分与模式兼容性。
func (s *ExperimentService) Update(ctx context.Context, id int64, in ExperimentInput) (*ExperimentDetailDTO, error) {
	if err := validateExperimentInput(&in); err != nil {
		return nil, err
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		units, err := lockAllTestUnitsTx(tx)
		if err != nil {
			return err
		}
		var exp model.Experiment
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&exp, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("实验不存在")
		}
		if err != nil {
			return err
		}
		if exp.TestUnitID != nil {
			unit, ok := units[*exp.TestUnitID]
			if !ok {
				return response.BadRequest("实验绑定的评测规则不存在，请重新绑定规则")
			}
			payload := payloadFromTestUnit(&unit)
			if issue := compatibilityIssue(&payload, exp.ID, in.EvalMode, in.AutoMaxScore); issue != "" {
				return response.BadRequest(issue)
			}
		}
		return tx.Model(&model.Experiment{}).Where("id = ?", id).Updates(map[string]any{
			"category":         in.Category,
			"title":            in.Title,
			"description":      in.Description,
			"markdown_content": in.MarkdownContent,
			"eval_mode":        in.EvalMode,
			"auto_max_score":   in.AutoMaxScore,
			"manual_max_score": in.ManualMaxScore,
			"score_cap":        in.ScoreCap,
			"deadline":         in.Deadline,
			"archived":         in.Archived,
			"updated_at":       time.Now(),
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id, true)
}

// Delete 锁实验行后删除记录并清理文件目录；已有提交时拒绝删除。
func (s *ExperimentService) Delete(ctx context.Context, id int64) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e model.Experiment
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&e, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("实验不存在")
		}
		if err != nil {
			return err
		}
		has, err := s.checker.HasSubmissionsTx(tx, id)
		if err != nil {
			return err
		}
		if has {
			return response.Conflict(response.CodeOwnershipConflict, "实验已有提交，无法删除，请改为归档")
		}
		return tx.Delete(&model.Experiment{}, id).Error
	})
	if err != nil {
		return err
	}
	if err := s.store.CleanupExperiment(id); err != nil {
		slog.Error("清理实验文件目录失败", "experiment_id", id, "error", err)
	}
	return nil
}

// UploadPDF 校验 PDF 魔数后按实验串行发布。
func (s *ExperimentService) UploadPDF(ctx context.Context, id int64, filename string, r io.Reader) (*ExperimentDetailDTO, error) {
	return s.upload(ctx, id, filename, r, ".pdf", [][]byte{[]byte("%PDF-")},
		s.maxPDFBytes, "pdf_path", "pdf_filename")
}

// UploadAttachment 校验 ZIP/GZIP 魔数后按实验串行发布。
func (s *ExperimentService) UploadAttachment(ctx context.Context, id int64, filename string, r io.Reader) (*ExperimentDetailDTO, error) {
	lower := strings.ToLower(filename)
	var ext string
	var magics [][]byte
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		ext, magics = ".tar.gz", [][]byte{{0x1f, 0x8b}}
	case strings.HasSuffix(lower, ".tgz"):
		ext, magics = ".tgz", [][]byte{{0x1f, 0x8b}}
	case strings.HasSuffix(lower, ".zip"):
		ext, magics = ".zip", [][]byte{{0x50, 0x4b, 0x03, 0x04}, {0x50, 0x4b, 0x05, 0x06}}
	default:
		return nil, response.New(response.CodeFileFormat, http.StatusBadRequest, "附件仅支持 .zip/.tar.gz/.tgz")
	}
	return s.upload(ctx, id, filename, r, ext, magics, s.maxAttachmentBytes, "attachment_path", "attachment_filename")
}

func (s *ExperimentService) upload(ctx context.Context, id int64, filename string, r io.Reader,
	ext string, magics [][]byte, maxBytes int64, pathColumn, nameColumn string) (*ExperimentDetailDTO, error) {
	saved, err := s.store.SaveTemp(r, maxBytes, ext, magics)
	if err != nil {
		if errors.Is(err, filestore.ErrTooLarge) {
			return nil, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "文件超过大小上限")
		}
		if errors.Is(err, filestore.ErrUnsupportedFormat) {
			return nil, response.New(response.CodeFileFormat, http.StatusBadRequest, "文件格式或魔数不合法")
		}
		return nil, err
	}
	name := safeFilename(filename)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e model.Experiment
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&e, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("实验不存在")
		}
		if err != nil {
			return err
		}
		rel, err := s.store.Publish(id, saved)
		if err != nil {
			return err
		}
		return tx.Model(&model.Experiment{}).Where("id = ?", id).Updates(map[string]any{
			pathColumn: rel, nameColumn: name, "updated_at": time.Now(),
		}).Error
	})
	if err != nil {
		s.store.RemoveTemp(saved.TempPath)
		return nil, err
	}
	return s.Get(ctx, id, true)
}

// ClearPDF 清空实验已关联的 PDF 元数据（旧哈希文件保留至删实验时统一清理，零并发读竞态）。
func (s *ExperimentService) ClearPDF(ctx context.Context, id int64) error {
	return s.clearFile(ctx, id, "pdf_path", "pdf_filename")
}

// ClearAttachment 清空实验已关联的附件元数据（旧哈希文件保留至删实验时统一清理）。
func (s *ExperimentService) ClearAttachment(ctx context.Context, id int64) error {
	return s.clearFile(ctx, id, "attachment_path", "attachment_filename")
}

func (s *ExperimentService) clearFile(ctx context.Context, id int64, pathColumn, nameColumn string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e model.Experiment
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&e, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("实验不存在")
		}
		if err != nil {
			return err
		}
		return tx.Model(&model.Experiment{}).Where("id = ?", id).Updates(map[string]any{
			pathColumn: "", nameColumn: "", "updated_at": time.Now(),
		}).Error
	})
}

// PDFFile 返回可读的 PDF 相对路径与展示文件名。
func (s *ExperimentService) PDFFile(ctx context.Context, id int64, staff bool) (string, string, error) {
	e, err := s.experimentForRead(ctx, id, staff)
	if err != nil {
		return "", "", err
	}
	if e.PDFPath == "" {
		return "", "", response.NotFound("实验尚未上传 PDF")
	}
	return e.PDFPath, e.PDFFilename, nil
}

// AttachmentFile 返回可读的附件相对路径与展示文件名。
func (s *ExperimentService) AttachmentFile(ctx context.Context, id int64, staff bool) (string, string, error) {
	e, err := s.experimentForRead(ctx, id, staff)
	if err != nil {
		return "", "", err
	}
	if e.AttachmentPath == "" {
		return "", "", response.NotFound("实验尚未上传附件")
	}
	return e.AttachmentPath, e.AttachmentFilename, nil
}

func (s *ExperimentService) experimentForRead(ctx context.Context, id int64, staff bool) (*model.Experiment, error) {
	var e model.Experiment
	err := s.db.WithContext(ctx).First(&e, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("实验不存在")
	}
	if err != nil {
		return nil, err
	}
	if e.Archived && !staff {
		return nil, response.NotFound("实验不存在")
	}
	return &e, nil
}

func validateExperimentInput(in *ExperimentInput) error {
	in.Category = strings.TrimSpace(in.Category)
	in.Title = strings.TrimSpace(in.Title)
	if in.Category == "" || in.Title == "" {
		return response.BadRequest("分类与标题不能为空")
	}
	if utf8.RuneCountInString(in.Category) > 64 {
		return response.BadRequest("分类长度不能超过 64 个字符")
	}
	if utf8.RuneCountInString(in.Title) > 128 {
		return response.BadRequest("标题长度不能超过 128 个字符")
	}
	switch in.EvalMode {
	case model.EvalModeOnline, model.EvalModeOffline, model.EvalModeBoth:
	default:
		return response.BadRequest("eval_mode 必须为 ONLINE、OFFLINE 或 BOTH")
	}
	if in.AutoMaxScore < 0 || in.ManualMaxScore < 0 {
		return response.BadRequest("分值上限不能为负数")
	}
	if in.AutoMaxScore > 9999.99 || in.ManualMaxScore > 9999.99 {
		return response.BadRequest("分值上限不能超过 9999.99")
	}
	if in.ScoreCap != nil && (*in.ScoreCap <= 0 || *in.ScoreCap > 9999.99) {
		return response.BadRequest("score_cap 必须在 (0, 9999.99] 范围内")
	}
	return nil
}

func safeFilename(filename string) string {
	name := filepath.Base(filename)
	if name == "." || name == string(filepath.Separator) || name == "" {
		return "file"
	}
	runes := []rune(name)
	if len(runes) > 200 {
		name = string(runes[:200])
	}
	return name
}

// MaxPDFBytes 返回 PDF 上传字节上限。
func (s *ExperimentService) MaxPDFBytes() int64 { return s.maxPDFBytes }

// MaxAttachmentBytes 返回附件上传字节上限。
func (s *ExperimentService) MaxAttachmentBytes() int64 { return s.maxAttachmentBytes }
