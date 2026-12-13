package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// 提交相关大小上限；总请求体与 deploy/nginx.conf 的 client_max_body_size 210m 对齐。
const (
	// MaxSubmissionBodyBytes 是单次提交允许的最大请求体。
	MaxSubmissionBodyBytes = 210 << 20
	// MaxSubmissionReportBytes 是实验报告 PDF 上限。
	MaxSubmissionReportBytes = 50 << 20
	// MaxSubmissionCodeBytes 是源码包上限。
	MaxSubmissionCodeBytes = 100 << 20
	// MaxSubmissionWatermarkBytes 是水印文本上限。
	MaxSubmissionWatermarkBytes = 2 << 20
	// MaxOfflineCSVTotalBytes 是离线 CSV 合计上限。
	MaxOfflineCSVTotalBytes = 20 << 20
)

// submissionOrphanAge 是启动清理时判定临时文件滞留的阈值。
const submissionOrphanAge = time.Hour

// SubmissionSpecDTO 是学生可见的脱敏提交规格，绝不含评分 SQL、期望值或水印原文。
type SubmissionSpecDTO struct {
	PureManual           bool                `json:"pure_manual,omitempty"`
	EvalMode             string              `json:"eval_mode,omitempty"`
	RequiresWatermark    bool                `json:"requires_watermark,omitempty"`
	ReportMaxMB          int                 `json:"report_max_mb"`
	CodeMaxMB            int                 `json:"code_max_mb"`
	WatermarkMaxMB       int                 `json:"watermark_max_mb,omitempty"`
	OfflineCSVTotalMaxMB int                 `json:"offline_csv_total_max_mb,omitempty"`
	ExportScriptHint     string              `json:"export_script_hint,omitempty"`
	OfflineSlots         []SubmissionSlotDTO `json:"offline_slots,omitempty"`
}

// SubmissionSlotDTO 是离线 CSV 槽位的可见定义。
type SubmissionSlotDTO struct {
	SlotKey  string                `json:"slot_key"`
	Filename string                `json:"filename"`
	Required bool                  `json:"required"`
	MaxRows  int                   `json:"max_rows"`
	Columns  []judge.OfflineColumn `json:"columns"`
}

// SubmissionCodeFormat 识别源码包扩展名与魔数，供上传期流式校验复用。
func SubmissionCodeFormat(filename string) (string, [][]byte, bool) {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		ext := ".tgz"
		if strings.HasSuffix(lower, ".tar.gz") {
			ext = ".tar.gz"
		}
		return ext, [][]byte{{0x1f, 0x8b}}, true
	case strings.HasSuffix(lower, ".zip"):
		return ".zip", [][]byte{{0x50, 0x4b, 0x03, 0x04}, {0x50, 0x4b, 0x05, 0x06}}, true
	default:
		return "", nil, false
	}
}

// SubmissionUpload 是 handler 流式落盘后的提交输入。
type SubmissionUpload struct {
	UsedEvalMode   string
	CHDatabase     string
	CHUsername     string
	CHPassword     string
	Report         *filestore.Saved
	ReportName     string
	Code           *filestore.Saved
	CodeName       string
	Watermark      *filestore.Saved
	OfflineCSV     map[string]*filestore.Saved
	OfflineCSVName map[string]string
}

// CleanupTemps 清理尚未发布的临时上传文件。
func (up *SubmissionUpload) CleanupTemps(store *filestore.Store) {
	for _, saved := range up.savedFiles() {
		if saved != nil {
			store.RemoveTemp(saved.TempPath)
		}
	}
}

func (up *SubmissionUpload) savedFiles() []*filestore.Saved {
	files := []*filestore.Saved{up.Report, up.Code, up.Watermark}
	for _, saved := range up.OfflineCSV {
		files = append(files, saved)
	}
	return files
}

// uploadInspection 是事务外对上传文件的一次性检查结果。
// 事务内按最新规则复核时复用该结果，不再重新读取或解析文件。
type uploadInspection struct {
	// Slots 记录每个上传 CSV 一次解析得到的表头集合与数据行数。
	Slots map[string]csvInspection
}

// csvInspection 是单个 CSV 文件一次解析的结果。
type csvInspection struct {
	Header map[string]struct{}
	Rows   int
}

// publishedFiles 是一次提交发布后的文件列，用于一次 UPDATE 汇总写入。
type publishedFiles struct {
	ReportPath     string
	ReportFilename string
	CodePath       string
	CodeFilename   string
	WatermarkPath  string
	OfflineFiles   map[string]model.OfflineFile
}

// SubmissionDTO 是提交记录视图，永不含 ClickHouse 凭据密文。
type SubmissionDTO struct {
	ID                  int64                        `json:"id"`
	ExperimentID        int64                        `json:"experiment_id"`
	GroupID             int64                        `json:"group_id"`
	SubmitterID         int64                        `json:"submitter_id"`
	SubmitterName       string                       `json:"submitter_name"`
	UsedEvalMode        string                       `json:"used_eval_mode"`
	IsFinal             bool                         `json:"is_final"`
	FinalManualSelected bool                         `json:"final_manual_selected"`
	ReportFilename      string                       `json:"report_filename"`
	CodeFilename        string                       `json:"code_filename"`
	HasWatermark        bool                         `json:"has_watermark"`
	OfflineFiles        map[string]model.OfflineFile `json:"offline_files"`
	TestStatus          string                       `json:"test_status"`
	RunSeq              int                          `json:"run_seq"`
	ValidRunSeq         *int                         `json:"valid_run_seq"`
	LastError           string                       `json:"last_error"`
	AutoScore           float64                      `json:"auto_score"`
	GradedAutoScore     *float64                     `json:"graded_auto_score"`
	GradedRunSeq        *int                         `json:"graded_run_seq"`
	ValidationResults   []judge.CheckResultItem      `json:"validation_results"`
	ManualScore         *float64                     `json:"manual_score"`
	BonusScore          float64                      `json:"bonus_score"`
	ReviewComment       string                       `json:"review_comment"`
	ReviewedAt          *time.Time                   `json:"reviewed_at"`
	MyFinalScore        *float64                     `json:"my_final_score"`
	CreatedAt           time.Time                    `json:"created_at"`
}

// SubmissionService 负责双模提交、不可覆盖落盘、自动锁组与正式版维护。
type SubmissionService struct {
	db     *gorm.DB
	store  *filestore.Store
	cipher *crypto.Cipher
	envs   *EnvService
}

// NewSubmissionService 构造提交服务；envs 提供 M2 唯一的 ClickHouse 端点解析。
func NewSubmissionService(db *gorm.DB, store *filestore.Store, cipher *crypto.Cipher, envs *EnvService) *SubmissionService {
	return &SubmissionService{db: db, store: store, cipher: cipher, envs: envs}
}

// HasSubmissionsTx 实现 ExperimentService.SubmissionChecker，保护存在提交的实验不被删除。
func (s *SubmissionService) HasSubmissionsTx(tx *gorm.DB, experimentID int64) (bool, error) {
	var count int64
	if err := tx.Model(&model.Submission{}).Where("experiment_id = ?", experimentID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// SubmissionGroup 返回本次提交应归属的小组。
// handler 必须在读取 multipart 之前调用并固定该值，避免上传期间被调组后写入新组。
func (s *SubmissionService) SubmissionGroup(ctx context.Context, userID int64) (int64, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, response.BadRequest("你尚未加入实验小组，无法提交作业")
	}
	if err != nil {
		return 0, err
	}
	return member.GroupID, nil
}

// SubmissionAccess 只做提交前可见性检查（实验存在且未归档），不加载完整规则。
func (s *SubmissionService) SubmissionAccess(ctx context.Context, experimentID int64) error {
	var row struct {
		ID       int64
		Archived bool
	}
	err := s.db.WithContext(ctx).Model(&model.Experiment{}).
		Select("id", "archived").Where("id = ?", experimentID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && row.Archived) {
		return response.NotFound("实验不存在")
	}
	return err
}

// Submit 执行双模提交：事务外一次性校验上传内容，事务内按最新规则复核动态条件、
// 落盘、锁组并维护正式版；事务成功后不再执行任何可能失败的查询。
// groupID 是上传前固定的目标小组，事务内只复核归属不切换小组。
func (s *SubmissionService) Submit(ctx context.Context, userID, experimentID, groupID int64, up *SubmissionUpload) (*SubmissionDTO, error) {
	// 已发布文件会被重命名移出临时目录，残留临时文件在此统一清理。
	defer up.CleanupTemps(s.store)

	exp, unit, err := s.loadExperimentAndUnit(s.db.WithContext(ctx), experimentID)
	if err != nil {
		return nil, err
	}
	spec := buildSubmissionSpec(exp, unit)
	if spec == nil {
		return nil, response.BadRequest("该实验尚未配置自动评测规则，暂不可提交")
	}
	mode, err := resolveSubmissionMode(spec, up.UsedEvalMode)
	if err != nil {
		return nil, err
	}
	// 事务外一次性校验并解析上传内容（每个 CSV 只完整解析一次）。
	inspection, err := inspectUpload(spec, mode, up)
	if err != nil {
		return nil, err
	}
	// 在线凭据仅在确实可能以在线模式入库时加密。
	chEncrypted := ""
	if !spec.PureManual && strings.TrimSpace(up.CHDatabase) != "" {
		if chEncrypted, err = s.encryptCHAuth(up); err != nil {
			return nil, err
		}
	}
	// 响应所需的提交人姓名在任何写入之前读取，事务成功后不再查询。
	var submitter model.User
	if err := s.db.WithContext(ctx).Select("id", "real_name").First(&submitter, userID).Error; err != nil {
		return nil, err
	}

	var (
		created      model.Submission
		published    publishedFiles
		isFinal      bool
		myFinalScore *float64
	)
	dir := filestore.SubmissionDir{ExpID: experimentID}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked model.Experiment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, experimentID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.NotFound("实验不存在")
			}
			return err
		}
		currentSpec, err := submissionSpecTx(tx, &locked)
		if err != nil {
			return err
		}
		if err := checkSubmissionOpen(&locked, time.Now()); err != nil {
			return err
		}
		txMode, err := resolveSubmissionMode(currentSpec, up.UsedEvalMode)
		if err != nil {
			return err
		}
		// 用最新规则复核上传内容；文件已在事务外解析，这里不再读文件。
		if err := verifyUploadContent(inspection, currentSpec, txMode, up); err != nil {
			return err
		}
		encrypted := ""
		if txMode == model.EvalModeOnline && !currentSpec.PureManual {
			encrypted = chEncrypted
		}

		// 锁定上传前固定的目标小组（全局锁序：experiments → lab_groups）。
		var group model.LabGroup
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&group, groupID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return response.Conflict(response.CodeOwnershipConflict, "小组成员关系已变更，请刷新后重新提交")
			}
			return err
		}
		// 拿到组行锁后复核提交人仍属于该目标组；被调组或退组一律拒绝，绝不自动改投新组。
		var stillMember int64
		if err := tx.Model(&model.LabGroupMember{}).
			Where("group_id = ? AND user_id = ?", groupID, userID).Count(&stillMember).Error; err != nil {
			return err
		}
		if stillMember == 0 {
			return response.Conflict(response.CodeOwnershipConflict, "小组成员关系已变更，请刷新后重新提交")
		}
		// 在线模式必须存在有效 ClickHouse 端点；复用当前事务连接以免连接池饱和。
		if txMode == model.EvalModeOnline && !currentSpec.PureManual {
			if _, err := s.envs.ResolveClickHouseEndpointTx(tx, groupID); err != nil {
				return err
			}
		}

		// 完成锁等待后以同一个 now 复核截止时间并生成 created_at。
		now := time.Now()
		if err := checkDeadline(&locked, now); err != nil {
			return err
		}
		created = model.Submission{
			ExperimentID: experimentID, GroupID: groupID, SubmitterID: userID,
			UsedEvalMode: txMode, TestStatus: model.TestStatusNotTested,
			CHAuthParamsEnc: encrypted,
			OfflineFiles:    map[string]model.OfflineFile{},
			CreatedAt:       now, UpdatedAt: now,
		}
		if err := tx.Create(&created).Error; err != nil {
			return err
		}
		dir = filestore.SubmissionDir{ExpID: experimentID, GroupID: groupID, SubID: created.ID}
		if published, err = s.publishSubmissionFiles(tx, dir, created.ID, txMode, currentSpec, up); err != nil {
			return err
		}
		if err := LockGroupTx(tx, groupID); err != nil {
			return err
		}
		winnerID, err := RecomputeFinalSubmissionTx(tx, experimentID, groupID)
		if err != nil {
			return err
		}
		isFinal = winnerID == created.ID
		// 个人最终成绩按该实验已批阅正式版折算，同样在事务内完成读取。
		if myFinalScore, err = reviewedFinalScoreTx(tx, experimentID, userID, locked.ScoreCap); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		s.store.CleanupSubmission(dir)
		return nil, err
	}

	created.ReportPath, created.ReportFilename = published.ReportPath, published.ReportFilename
	created.CodePath, created.CodeFilename = published.CodePath, published.CodeFilename
	created.WatermarkPath = published.WatermarkPath
	if published.OfflineFiles != nil {
		created.OfflineFiles = published.OfflineFiles
	}
	created.IsFinal = isFinal
	dto := toSubmissionDTO(&created, submitter.RealName)
	dto.MyFinalScore = myFinalScore
	return &dto, nil
}

// GroupSubmissions 返回本组提交历史（可按实验过滤），并附带当前学生的折算最终成绩。
func (s *SubmissionService) GroupSubmissions(ctx context.Context, userID int64, experimentID *int64) ([]SubmissionDTO, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []SubmissionDTO{}, nil
	}
	if err != nil {
		return nil, err
	}
	q := s.db.WithContext(ctx).Model(&model.Submission{}).Where("group_id = ?", member.GroupID)
	if experimentID != nil {
		q = q.Where("experiment_id = ?", *experimentID)
	}
	var submissions []model.Submission
	if err := q.Order("id DESC").Find(&submissions).Error; err != nil {
		return nil, err
	}
	scoreCaps, err := s.scoreCaps(ctx, submissions)
	if err != nil {
		return nil, err
	}
	names, err := s.submitterNames(ctx, submissions)
	if err != nil {
		return nil, err
	}
	// 个人最终成绩统一按该实验当前正式且已批阅版本折算，与成绩导出保持同一口径。
	finalScores, err := s.finalScores(ctx, submissions, userID, scoreCaps)
	if err != nil {
		return nil, err
	}
	items := make([]SubmissionDTO, 0, len(submissions))
	for i := range submissions {
		sub := &submissions[i]
		dto := toSubmissionDTO(sub, names[sub.SubmitterID])
		if score, ok := finalScores[sub.ExperimentID]; ok {
			dto.MyFinalScore = score
		}
		items = append(items, dto)
	}
	return items, nil
}

// SubmissionFile 返回受控下载路径：仅本组成员或 TA/ADMIN 可读取。
func (s *SubmissionService) SubmissionFile(ctx context.Context, userID int64, staff bool, submissionID int64, kind string) (string, string, error) {
	var sub model.Submission
	err := s.db.WithContext(ctx).First(&sub, submissionID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", response.NotFound("提交记录不存在")
	}
	if err != nil {
		return "", "", err
	}
	if !staff {
		var count int64
		err := s.db.WithContext(ctx).Model(&model.LabGroupMember{}).
			Where("group_id = ? AND user_id = ?", sub.GroupID, userID).Count(&count).Error
		if err != nil {
			return "", "", err
		}
		if count == 0 {
			return "", "", response.Forbidden("无权访问其他小组的提交")
		}
	}
	switch kind {
	case "report":
		if sub.ReportPath == "" {
			return "", "", response.NotFound("该提交没有实验报告")
		}
		return sub.ReportPath, sub.ReportFilename, nil
	case "code":
		if sub.CodePath == "" {
			return "", "", response.NotFound("该提交没有源码包")
		}
		return sub.CodePath, sub.CodeFilename, nil
	default:
		return "", "", response.BadRequest("不支持的文件类型")
	}
}

// SweepOrphans 清理滞留临时文件与无数据库引用的孤立提交目录。
func (s *SubmissionService) SweepOrphans(ctx context.Context) error {
	removedTemps, err := s.store.SweepOrphanTemp(submissionOrphanAge)
	if err != nil {
		return err
	}
	removedDirs, err := s.store.SweepOrphanSubmissions(func(dir filestore.SubmissionDir) (bool, error) {
		var count int64
		err := s.db.WithContext(ctx).Model(&model.Submission{}).
			Where("id = ? AND experiment_id = ? AND group_id = ?", dir.SubID, dir.ExpID, dir.GroupID).
			Count(&count).Error
		return count > 0, err
	})
	if err != nil {
		return err
	}
	if removedTemps+removedDirs > 0 {
		slog.Info("已清理提交残留文件", "temps", removedTemps, "orphan_dirs", removedDirs)
	}
	return nil
}

// RecomputeFinalSubmissionTx 在已持小组行锁的事务内选出唯一正式计分版本，返回胜出提交 ID。
// 已手动指定或已批阅的正式版永不被自动覆盖；重测中或重测报错时保留上一次有效评测分。
func RecomputeFinalSubmissionTx(tx *gorm.DB, experimentID, groupID int64) (int64, error) {
	var pinned int64
	err := tx.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE AND (final_manual_selected = TRUE OR reviewed_at IS NOT NULL)",
			experimentID, groupID).Count(&pinned).Error
	if err != nil {
		return 0, err
	}
	if pinned > 0 {
		// 已有受保护的正式版：直接返回它，避免额外查询。
		var current model.Submission
		err := tx.Select("id").Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
			experimentID, groupID).First(&current).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
		return current.ID, nil
	}

	var exp model.Experiment
	if err := tx.Select("id", "deadline").First(&exp, experimentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	beforeDeadline := func(q *gorm.DB) *gorm.DB {
		if exp.Deadline != nil {
			return q.Where("created_at < ?", *exp.Deadline)
		}
		return q
	}

	var winner model.Submission
	err = beforeDeadline(tx.Where("experiment_id = ? AND group_id = ? AND valid_run_seq IS NOT NULL",
		experimentID, groupID)).
		Order("auto_score DESC, valid_judged_at DESC, id DESC").First(&winner).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = beforeDeadline(tx.Where("experiment_id = ? AND group_id = ?", experimentID, groupID)).
			Order("created_at DESC, id DESC").First(&winner).Error
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := setFinalSubmissionTx(tx, experimentID, groupID, winner.ID); err != nil {
		return 0, err
	}
	return winner.ID, nil
}

// setFinalSubmissionTx 清除旧的正式版并把目标提交置为唯一正式版。
func setFinalSubmissionTx(tx *gorm.DB, experimentID, groupID, winnerID int64) error {
	var current model.Submission
	err := tx.Select("id").Where("experiment_id = ? AND group_id = ? AND is_final = TRUE",
		experimentID, groupID).First(&current).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err == nil && current.ID == winnerID {
		return nil
	}
	if err := tx.Model(&model.Submission{}).
		Where("experiment_id = ? AND group_id = ? AND is_final = TRUE", experimentID, groupID).
		Update("is_final", false).Error; err != nil {
		return err
	}
	return tx.Model(&model.Submission{}).Where("id = ?", winnerID).
		Updates(map[string]any{"is_final": true, "updated_at": time.Now()}).Error
}

// reviewedFinalScoreTx 在事务内按该实验已批阅正式版折算学生个人最终成绩，未批阅返回 nil。
func reviewedFinalScoreTx(tx *gorm.DB, experimentID, userID int64, scoreCap *float64) (*float64, error) {
	var finals []model.Submission
	if err := tx.Select("id", "experiment_id", "auto_score", "graded_auto_score",
		"manual_score", "bonus_score", "member_snapshot", "reviewed_at").
		Where("experiment_id = ? AND is_final = TRUE AND reviewed_at IS NOT NULL", experimentID).
		Find(&finals).Error; err != nil {
		return nil, err
	}
	for i := range finals {
		score, err := finalScoreForStudent(&finals[i], userID, scoreCap)
		if err != nil {
			return nil, err
		}
		if score != nil {
			return score, nil
		}
	}
	return nil, nil
}

// buildSubmissionSpec 依据实验与绑定规则生成学生的脱敏提交规格。
// 纯人工实验（auto_max_score == 0 且未绑定规则）只暴露报告与源码上限；
// 有自动满分却未绑定规则的草稿实验返回 nil，表示当前不可提交。
func buildSubmissionSpec(exp *model.Experiment, unit *model.TestUnit) *SubmissionSpecDTO {
	spec := &SubmissionSpecDTO{
		ReportMaxMB: int(MaxSubmissionReportBytes >> 20),
		CodeMaxMB:   int(MaxSubmissionCodeBytes >> 20),
	}
	if exp.TestUnitID == nil {
		if exp.AutoMaxScore > 0 {
			return nil
		}
		spec.PureManual = true
		return spec
	}
	spec.EvalMode = exp.EvalMode
	spec.WatermarkMaxMB = int(MaxSubmissionWatermarkBytes >> 20)
	spec.OfflineCSVTotalMaxMB = int(MaxOfflineCSVTotalBytes >> 20)
	if unit != nil {
		spec.RequiresWatermark = unit.WatermarkRule.Score > 0
		spec.ExportScriptHint = unit.ExportScriptHint
		for _, slot := range unit.OfflineSlotsAndRules.Slots {
			spec.OfflineSlots = append(spec.OfflineSlots, SubmissionSlotDTO{
				SlotKey: slot.SlotKey, Filename: slot.Filename, Required: slot.Required,
				MaxRows: slot.MaxRows, Columns: slot.Columns,
			})
		}
	}
	return spec
}

// loadExperimentAndUnit 读取实验及其绑定的规则单元（无锁，用于上传期静态校验）。
func (s *SubmissionService) loadExperimentAndUnit(db *gorm.DB, experimentID int64) (*model.Experiment, *model.TestUnit, error) {
	var exp model.Experiment
	err := db.First(&exp, experimentID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, response.NotFound("实验不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	if exp.Archived {
		return nil, nil, response.NotFound("实验不存在")
	}
	if exp.TestUnitID == nil {
		return &exp, nil, nil
	}
	var unit model.TestUnit
	if err := db.First(&unit, *exp.TestUnitID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, response.BadRequest("实验绑定的评测规则不存在，请联系管理员")
		}
		return nil, nil, err
	}
	return &exp, &unit, nil
}

// submissionSpecTx 在事务内按当前规则生成提交规格。
func submissionSpecTx(tx *gorm.DB, exp *model.Experiment) (*SubmissionSpecDTO, error) {
	if exp.TestUnitID == nil {
		return buildSubmissionSpec(exp, nil), nil
	}
	var unit model.TestUnit
	if err := tx.First(&unit, *exp.TestUnitID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.BadRequest("实验绑定的评测规则不存在，请联系管理员")
		}
		return nil, err
	}
	return buildSubmissionSpec(exp, &unit), nil
}

// resolveSubmissionMode 解析并校验提交使用的评测模式。
func resolveSubmissionMode(spec *SubmissionSpecDTO, used string) (string, error) {
	if spec.PureManual {
		// 纯人工实验不强制评测模式，统一记为 OFFLINE。
		return model.EvalModeOffline, nil
	}
	switch used {
	case model.EvalModeOnline, model.EvalModeOffline:
	case "":
		return "", response.BadRequest("缺少 used_eval_mode 字段")
	default:
		return "", response.BadRequest("used_eval_mode 必须为 ONLINE 或 OFFLINE")
	}
	switch spec.EvalMode {
	case model.EvalModeOnline:
		if used != model.EvalModeOnline {
			return "", response.BadRequest("该实验仅支持在线评测提交")
		}
	case model.EvalModeOffline:
		if used != model.EvalModeOffline {
			return "", response.BadRequest("该实验仅支持离线评测提交")
		}
	}
	return used, nil
}

// checkSubmissionOpen 复核实验是否仍允许提交（归档、草稿、截止时间）。
// 评测模式允许性由 resolveSubmissionMode 统一负责，避免两处重复判断。
func checkSubmissionOpen(exp *model.Experiment, now time.Time) error {
	if exp.Archived {
		return response.NotFound("实验不存在")
	}
	if exp.AutoMaxScore > 0 && exp.TestUnitID == nil {
		return response.BadRequest("该实验尚未配置自动评测规则，暂不可提交")
	}
	return checkDeadline(exp, now)
}

// checkDeadline 以给定时刻判定是否已过截止时间（now 必须严格早于 deadline）。
func checkDeadline(exp *model.Experiment, now time.Time) error {
	if exp.Deadline != nil && !now.Before(*exp.Deadline) {
		return response.New(response.CodeDeadlineExceeded, http.StatusForbidden, "已超过实验截止时间")
	}
	return nil
}

// inspectUpload 在事务外一次性校验并解析上传内容：
// 报告/源码存在性、水印编码、每个 CSV 的表头与行数（每个文件只完整解析一次）。
func inspectUpload(spec *SubmissionSpecDTO, mode string, up *SubmissionUpload) (*uploadInspection, error) {
	if up.Report == nil {
		return nil, response.BadRequest("缺少实验报告 PDF")
	}
	if up.Code == nil {
		return nil, response.BadRequest("缺少源码压缩包")
	}
	inspection := &uploadInspection{Slots: make(map[string]csvInspection, len(up.OfflineCSV))}
	if spec.PureManual {
		if up.Watermark != nil {
			return nil, response.BadRequest("纯人工批阅实验不接受水印文件")
		}
		if len(up.OfflineCSV) > 0 {
			return nil, response.BadRequest("纯人工批阅实验不接受离线 CSV")
		}
		return inspection, nil
	}
	if up.Watermark != nil {
		if err := inspectWatermarkFile(up.Watermark); err != nil {
			return nil, err
		}
	}
	if mode == model.EvalModeOnline {
		if strings.TrimSpace(up.CHDatabase) == "" || strings.TrimSpace(up.CHUsername) == "" {
			return nil, response.BadRequest("在线评测必须填写 ClickHouse 数据库名与用户名")
		}
		if len(up.OfflineCSV) > 0 {
			return nil, response.BadRequest("在线提交不接受离线 CSV，请改用离线模式提交")
		}
		return inspection, nil
	}
	for slotKey, saved := range up.OfflineCSV {
		parsed, err := inspectOfflineCSVFile(slotKey, saved)
		if err != nil {
			return nil, err
		}
		inspection.Slots[slotKey] = parsed
	}
	return inspection, nil
}

// verifyUploadContent 在事务内按最新规则复核上传内容，复用事务外的解析结果。
// 覆盖模式与文件组合、必传槽位、必选列与行数上限，不再读取文件。
func verifyUploadContent(ins *uploadInspection, spec *SubmissionSpecDTO, mode string, up *SubmissionUpload) error {
	if up.Report == nil {
		return response.BadRequest("缺少实验报告 PDF")
	}
	if up.Code == nil {
		return response.BadRequest("缺少源码压缩包")
	}
	if spec.PureManual {
		if up.Watermark != nil {
			return response.BadRequest("纯人工批阅实验不接受水印文件")
		}
		if len(up.OfflineCSV) > 0 {
			return response.BadRequest("纯人工批阅实验不接受离线 CSV")
		}
		return nil
	}
	if spec.RequiresWatermark && up.Watermark == nil {
		return response.BadRequest("该实验要求提交水印文件")
	}
	if mode == model.EvalModeOnline {
		if len(up.OfflineCSV) > 0 {
			return response.BadRequest("在线提交不接受离线 CSV，请改用离线模式提交")
		}
		return nil
	}
	declared := make(map[string]SubmissionSlotDTO, len(spec.OfflineSlots))
	for _, slot := range spec.OfflineSlots {
		declared[slot.SlotKey] = slot
	}
	for slotKey := range up.OfflineCSV {
		if _, ok := declared[slotKey]; !ok {
			return response.BadRequest("上传了规则未声明的离线槽位：" + slotKey)
		}
	}
	missing := make([]string, 0, len(spec.OfflineSlots))
	for _, slot := range spec.OfflineSlots {
		if up.OfflineCSV[slot.SlotKey] == nil {
			if slot.Required {
				missing = append(missing, slot.SlotKey)
			}
			continue
		}
		parsed, ok := ins.Slots[slot.SlotKey]
		if !ok {
			return response.BadRequest(fmt.Sprintf("离线 CSV（%s）未被解析，请重新提交", slot.SlotKey))
		}
		if err := checkOfflineSlotContent(slot, parsed); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return response.BadRequest("缺少必传离线 CSV 槽位：" + strings.Join(missing, "、")).
			WithDetails(map[string]any{"missing_slots": missing})
	}
	return nil
}

// checkOfflineSlotContent 用最新规则校验已解析的表头与行数。
func checkOfflineSlotContent(slot SubmissionSlotDTO, parsed csvInspection) error {
	missing := make([]string, 0, len(slot.Columns))
	for _, column := range slot.Columns {
		if !column.Required {
			continue
		}
		if _, ok := parsed.Header[column.Name]; !ok {
			missing = append(missing, column.Name)
		}
	}
	if len(missing) > 0 {
		return response.BadRequest(fmt.Sprintf("离线 CSV（%s）缺少必选列：%s", slot.SlotKey, strings.Join(missing, "、"))).
			WithDetails(map[string]any{"slot_key": slot.SlotKey, "missing_columns": missing})
	}
	if slot.MaxRows > 0 && parsed.Rows > slot.MaxRows {
		return response.BadRequest(fmt.Sprintf("离线 CSV（%s）超过 %d 行上限", slot.SlotKey, slot.MaxRows))
	}
	return nil
}

// inspectWatermarkFile 校验水印文本为合法 UTF-8 且不含 NUL 字节（只扫描一次）。
func inspectWatermarkFile(saved *filestore.Saved) error {
	body, err := os.ReadFile(saved.TempPath)
	if err != nil {
		return err
	}
	if !utf8.Valid(body) {
		return response.BadRequest("水印文件必须是 UTF-8 文本")
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return response.BadRequest("水印文件不能包含 NUL 字节")
	}
	return nil
}

// inspectOfflineCSVFile 解析离线 CSV 一次：BOM 剥离、UTF-8、NUL、格式，返回表头与行数。
func inspectOfflineCSVFile(slotKey string, saved *filestore.Saved) (csvInspection, error) {
	body, err := os.ReadFile(saved.TempPath)
	if err != nil {
		return csvInspection{}, err
	}
	body = bytes.TrimPrefix(body, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(body) {
		return csvInspection{}, response.BadRequest(fmt.Sprintf("离线 CSV（%s）必须是 UTF-8 文本", slotKey))
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return csvInspection{}, response.BadRequest(fmt.Sprintf("离线 CSV（%s）不能包含 NUL 字节", slotKey))
	}
	reader := csv.NewReader(bytes.NewReader(body))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return csvInspection{}, response.BadRequest(fmt.Sprintf("离线 CSV（%s）为空", slotKey))
		}
		return csvInspection{}, response.BadRequest(fmt.Sprintf("离线 CSV（%s）解析失败：%v", slotKey, err))
	}
	columns := make(map[string]struct{}, len(header))
	for _, name := range header {
		columns[strings.TrimSpace(name)] = struct{}{}
	}
	rows := 0
	for {
		if _, err := reader.Read(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return csvInspection{}, response.BadRequest(fmt.Sprintf("离线 CSV（%s）解析失败：%v", slotKey, err))
		}
		rows++
	}
	return csvInspection{Header: columns, Rows: rows}, nil
}

// chCredentialPayload 是写入 ch_auth_params_enc 的明文结构。
type chCredentialPayload struct {
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *SubmissionService) encryptCHAuth(up *SubmissionUpload) (string, error) {
	body, err := json.Marshal(chCredentialPayload{
		Database: strings.TrimSpace(up.CHDatabase),
		Username: strings.TrimSpace(up.CHUsername),
		Password: up.CHPassword,
	})
	if err != nil {
		return "", err
	}
	return s.cipher.Encrypt(string(body))
}

// publishSubmissionFiles 按提交模式把允许的文件原子移入该提交的独立目录，
// 汇总所有文件列后一次 UPDATE 写回。
func (s *SubmissionService) publishSubmissionFiles(tx *gorm.DB, dir filestore.SubmissionDir,
	submissionID int64, mode string, spec *SubmissionSpecDTO, up *SubmissionUpload) (publishedFiles, error) {
	var out publishedFiles
	rel, err := s.store.PublishSubmissionFile(dir, up.Report, "report.pdf")
	if err != nil {
		return out, err
	}
	out.ReportPath, out.ReportFilename = rel, safeFilename(up.ReportName)
	rel, err = s.store.PublishSubmissionFile(dir, up.Code, submissionCodeStorageName(up.CodeName))
	if err != nil {
		return out, err
	}
	out.CodePath, out.CodeFilename = rel, safeFilename(up.CodeName)
	if up.Watermark != nil && !spec.PureManual {
		if out.WatermarkPath, err = s.store.PublishSubmissionFile(dir, up.Watermark, "watermark.txt"); err != nil {
			return out, err
		}
	}
	// 在线与纯人工提交不发布离线 CSV；离线槽位必须已在规则中声明。
	if mode == model.EvalModeOffline && !spec.PureManual && len(up.OfflineCSV) > 0 {
		declared := make(map[string]bool, len(spec.OfflineSlots))
		for _, slot := range spec.OfflineSlots {
			declared[slot.SlotKey] = true
		}
		out.OfflineFiles = make(map[string]model.OfflineFile, len(up.OfflineCSV))
		for slotKey, saved := range up.OfflineCSV {
			if !declared[slotKey] {
				return out, response.BadRequest("上传了规则未声明的离线槽位：" + slotKey)
			}
			rel, err := s.store.PublishSubmissionFile(dir, saved, "csv_"+slotKey+".csv")
			if err != nil {
				return out, err
			}
			out.OfflineFiles[slotKey] = model.OfflineFile{
				Path: rel, Filename: up.OfflineCSVName[slotKey], Size: saved.Size,
			}
		}
	}
	updates := map[string]any{
		"report_path": out.ReportPath, "report_filename": out.ReportFilename,
		"code_path": out.CodePath, "code_filename": out.CodeFilename,
		"watermark_path": out.WatermarkPath,
		"updated_at":     time.Now(),
	}
	if out.OfflineFiles != nil {
		updates["offline_files"] = out.OfflineFiles
	}
	if err := tx.Model(&model.Submission{}).Where("id = ?", submissionID).Updates(updates).Error; err != nil {
		return out, err
	}
	return out, nil
}

// submissionCodeStorageName 由原始文件名决定源码包在提交目录中的存储名。
func submissionCodeStorageName(filename string) string {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		return "code.tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		return "code.tgz"
	default:
		return "code.zip"
	}
}

// finalScores 按实验取当前正式且已批阅版本，折算该学生的个人最终成绩。
// 与成绩导出复用同一 finalScoreForStudent 口径；未批阅的实验不出现在结果中。
func (s *SubmissionService) finalScores(ctx context.Context, submissions []model.Submission,
	userID int64, scoreCaps map[int64]*float64) (map[int64]*float64, error) {
	scores := make(map[int64]*float64, len(submissions))
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].ExperimentID] {
			seen[submissions[i].ExperimentID] = true
			ids = append(ids, submissions[i].ExperimentID)
		}
	}
	if len(ids) == 0 {
		return scores, nil
	}
	var finals []model.Submission
	if err := s.db.WithContext(ctx).
		Where("experiment_id IN ? AND is_final = TRUE AND reviewed_at IS NOT NULL", ids).
		Find(&finals).Error; err != nil {
		return nil, err
	}
	for i := range finals {
		sub := &finals[i]
		score, err := finalScoreForStudent(sub, userID, scoreCaps[sub.ExperimentID])
		if err != nil {
			return nil, err
		}
		if score != nil {
			scores[sub.ExperimentID] = score
		}
	}
	return scores, nil
}

func (s *SubmissionService) submitterNames(ctx context.Context, submissions []model.Submission) (map[int64]string, error) {
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].SubmitterID] {
			seen[submissions[i].SubmitterID] = true
			ids = append(ids, submissions[i].SubmitterID)
		}
	}
	if len(ids) == 0 {
		return map[int64]string{}, nil
	}
	var users []model.User
	if err := s.db.WithContext(ctx).Select("id, real_name").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(users))
	for i := range users {
		names[users[i].ID] = users[i].RealName
	}
	return names, nil
}

func (s *SubmissionService) scoreCaps(ctx context.Context, submissions []model.Submission) (map[int64]*float64, error) {
	ids := make([]int64, 0, len(submissions))
	seen := make(map[int64]bool, len(submissions))
	for i := range submissions {
		if !seen[submissions[i].ExperimentID] {
			seen[submissions[i].ExperimentID] = true
			ids = append(ids, submissions[i].ExperimentID)
		}
	}
	if len(ids) == 0 {
		return map[int64]*float64{}, nil
	}
	var experiments []model.Experiment
	if err := s.db.WithContext(ctx).Select("id, score_cap").Where("id IN ?", ids).Find(&experiments).Error; err != nil {
		return nil, err
	}
	caps := make(map[int64]*float64, len(experiments))
	for i := range experiments {
		caps[experiments[i].ID] = experiments[i].ScoreCap
	}
	return caps, nil
}

// toSubmissionDTO 转换为视图（个人最终成绩由 finalScores 统一折算）。
func toSubmissionDTO(sub *model.Submission, submitterName string) SubmissionDTO {
	results := sub.ValidationResults
	if results == nil {
		results = []judge.CheckResultItem{}
	}
	offlineFiles := sub.OfflineFiles
	if offlineFiles == nil {
		offlineFiles = map[string]model.OfflineFile{}
	}
	return SubmissionDTO{
		ID: sub.ID, ExperimentID: sub.ExperimentID, GroupID: sub.GroupID,
		SubmitterID: sub.SubmitterID, SubmitterName: submitterName,
		UsedEvalMode: sub.UsedEvalMode, IsFinal: sub.IsFinal,
		FinalManualSelected: sub.FinalManualSelected,
		ReportFilename:      sub.ReportFilename, CodeFilename: sub.CodeFilename,
		HasWatermark: sub.WatermarkPath != "", OfflineFiles: offlineFiles,
		TestStatus: sub.TestStatus, RunSeq: sub.RunSeq, ValidRunSeq: sub.ValidRunSeq,
		LastError: sub.LastError, AutoScore: sub.AutoScore,
		GradedAutoScore: sub.GradedAutoScore, GradedRunSeq: sub.GradedRunSeq,
		ValidationResults: results,
		ManualScore:       sub.ManualScore, BonusScore: sub.BonusScore,
		ReviewComment: sub.ReviewComment, ReviewedAt: sub.ReviewedAt,
		CreatedAt: sub.CreatedAt,
	}
}

// finalScoreForStudent 按批阅固化的成员快照折算个人最终成绩，供提交历史与成绩导出复用。
// 未批阅或该学号不在快照中返回 nil；已批阅但缺少固化字段时返回错误，
// 绝不回退实时 auto_score 或默认 0 分（重测不得改变已批阅成绩）。
func finalScoreForStudent(sub *model.Submission, userID int64, scoreCap *float64) (*float64, error) {
	if sub.ReviewedAt == nil {
		return nil, nil
	}
	var member *model.MemberSnapshot
	for i := range sub.MemberSnapshot {
		if sub.MemberSnapshot[i].UserID == userID {
			member = &sub.MemberSnapshot[i]
			break
		}
	}
	if member == nil {
		return nil, nil
	}
	if sub.GradedAutoScore == nil {
		return nil, fmt.Errorf("提交 %d 已批阅但缺少固化客观分 graded_auto_score", sub.ID)
	}
	if sub.ManualScore == nil {
		return nil, fmt.Errorf("提交 %d 已批阅但缺少人工分 manual_score", sub.ID)
	}
	raw := *sub.GradedAutoScore + *sub.ManualScore + sub.BonusScore
	if scoreCap != nil && raw > *scoreCap {
		raw = *scoreCap
	}
	score := math.Round((raw*member.Weight+member.Offset)*100) / 100
	if score < 0 {
		score = 0
	}
	return &score, nil
}
