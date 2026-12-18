package service

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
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

// chCredentialPayload 是写入和读取 ch_auth_params_enc 的凭据结构。
type chCredentialPayload struct {
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// SubmissionUpload 是 handler 流式落盘后的提交输入。
type SubmissionUpload struct {
	UsedEvalMode     string
	BaseSubmissionID *int64
	CHAuthProvided   bool
	CHDatabase       string
	CHUsername       string
	CHPassword       string
	Report           *filestore.Saved
	ReportName       string
	Code             *filestore.Saved
	CodeName         string
	Watermark        *filestore.Saved
	OfflineCSV       map[string]*filestore.Saved
	OfflineCSVName   map[string]string
}

// HasCHAuth 判断客户端本次是否显式提供了 ClickHouse 凭据字段（含显式空串）。
func (up *SubmissionUpload) HasCHAuth() bool {
	return up.CHAuthProvided || up.CHDatabase != "" || up.CHUsername != "" || up.CHPassword != ""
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

// loadSubmissionSpecTx 在事务内按当前规则生成提交规格并返回绑定的规则单元。
// 读取 test_units 必须使用普通 First（严禁 FOR UPDATE / FOR SHARE），避免与
// TestUnit.Update / BindExperiment 的 test_units → experiments 锁序相反导致死锁。
func loadSubmissionSpecTx(tx *gorm.DB, exp *model.Experiment) (*SubmissionSpecDTO, *model.TestUnit, error) {
	if exp.TestUnitID == nil {
		return buildSubmissionSpec(exp, nil), nil, nil
	}
	var unit model.TestUnit
	if err := tx.First(&unit, *exp.TestUnitID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, response.BadRequest("实验绑定的评测规则不存在，请联系管理员")
		}
		return nil, nil, err
	}
	return buildSubmissionSpec(exp, &unit), &unit, nil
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

// inspectUpload 在事务外一次性校验并解析上传内容：
// 报告/源码存在性（增量允许沿用基准版本）、水印编码、每个新上传或沿用 CSV 的表头与行数。
func (s *SubmissionService) inspectUpload(spec *SubmissionSpecDTO, mode string, up *SubmissionUpload,
	base *model.Submission) (*uploadInspection, error) {
	if base == nil {
		if up.Report == nil {
			return nil, response.BadRequest("缺少实验报告 PDF")
		}
		if up.Code == nil {
			return nil, response.BadRequest("缺少源码压缩包")
		}
	} else {
		if up.Report == nil && base.ReportPath == "" {
			return nil, response.BadRequest("缺少实验报告 PDF")
		}
		if up.Code == nil && base.CodePath == "" {
			return nil, response.BadRequest("缺少源码压缩包")
		}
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
		if needNewCHAuth(base, up) {
			if strings.TrimSpace(up.CHDatabase) == "" || strings.TrimSpace(up.CHUsername) == "" {
				return nil, response.BadRequest("在线评测必须填写 ClickHouse 数据库名与用户名")
			}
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
	// 离线增量更新：沿用基准版本仍被最新规则声明、且本次未新上传的 CSV，
	// 事务外一次读取解析；已从规则删除的旧槽位直接忽略。
	if base != nil && base.UsedEvalMode == model.EvalModeOffline {
		baseDir := filestore.SubmissionDir{ExpID: base.ExperimentID, GroupID: base.GroupID, SubID: base.ID}
		for _, slot := range spec.OfflineSlots {
			if up.OfflineCSV[slot.SlotKey] != nil {
				continue
			}
			prev, ok := base.OfflineFiles[slot.SlotKey]
			if !ok {
				continue
			}
			parsed, err := s.inspectReusedCSV(baseDir, slot.SlotKey, prev.Path)
			if err != nil {
				return nil, err
			}
			inspection.Slots[slot.SlotKey] = parsed
		}
	}
	return inspection, nil
}

// needNewCHAuth 判断本次在线提交是否需要提供新的 ClickHouse 凭据：
// 仅当没有可复用的基准在线凭据或客户端显式提供了 ch_* 字段时。
func needNewCHAuth(base *model.Submission, up *SubmissionUpload) bool {
	return base == nil || up.HasCHAuth() || base.UsedEvalMode != model.EvalModeOnline ||
		base.CHAuthParamsEnc == ""
}

// inspectReusedCSV 读取并解析基准提交的沿用 CSV；每个文件读完立即关闭句柄。
func (s *SubmissionService) inspectReusedCSV(baseDir filestore.SubmissionDir, slotKey, relPath string) (csvInspection, error) {
	rc, err := s.store.OpenSubmissionFile(baseDir, relPath)
	if err != nil {
		return csvInspection{}, err
	}
	defer rc.Close()
	return inspectOfflineCSVReader(slotKey, rc)
}

// diffSubmissionChanges 计算本次增量提交相对基准版本的改动字段（固定顺序）。
// base 为 nil 表示全新提交，返回空改动与 evalChanged=true。
func diffSubmissionChanges(base *model.Submission, spec *SubmissionSpecDTO, mode string,
	up *SubmissionUpload) ([]string, bool) {
	if base == nil {
		return []string{}, true
	}
	changed := make([]string, 0, 4+len(up.OfflineCSV))
	if up.Report != nil {
		changed = append(changed, "report")
	}
	if up.Code != nil {
		changed = append(changed, "code")
	}
	evalChanged := false
	if !spec.PureManual {
		if mode != base.UsedEvalMode {
			changed = append(changed, "mode")
			evalChanged = true
		}
		if up.Watermark != nil {
			changed = append(changed, "watermark")
			evalChanged = true
		}
		if mode == model.EvalModeOnline && up.HasCHAuth() {
			changed = append(changed, "ch_auth")
			evalChanged = true
		}
		if mode == model.EvalModeOffline {
			slotKeys := make([]string, 0, len(up.OfflineCSV))
			for slotKey := range up.OfflineCSV {
				slotKeys = append(slotKeys, slotKey)
			}
			slices.Sort(slotKeys)
			for _, slotKey := range slotKeys {
				changed = append(changed, "csv:"+slotKey)
				evalChanged = true
			}
		}
	}
	return changed, evalChanged
}

// verifyUploadContent 在事务内按最新规则复核上传内容，复用事务外的解析结果。
// 覆盖模式与文件组合、水印沿用、凭据复用、必传槽位、必选列、行数上限与合并大小，不再读取文件。
func verifyUploadContent(ins *uploadInspection, spec *SubmissionSpecDTO, mode string, up *SubmissionUpload,
	base *model.Submission) error {
	if base == nil {
		if up.Report == nil {
			return response.BadRequest("缺少实验报告 PDF")
		}
		if up.Code == nil {
			return response.BadRequest("缺少源码压缩包")
		}
	} else {
		if up.Report == nil && base.ReportPath == "" {
			return response.BadRequest("缺少实验报告 PDF")
		}
		if up.Code == nil && base.CodePath == "" {
			return response.BadRequest("缺少源码压缩包")
		}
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
	hasWatermark := up.Watermark != nil || (base != nil && base.WatermarkPath != "")
	if spec.RequiresWatermark && !hasWatermark {
		return response.BadRequest("该实验要求提交水印文件")
	}
	if mode == model.EvalModeOnline {
		if len(up.OfflineCSV) > 0 {
			return response.BadRequest("在线提交不接受离线 CSV，请改用离线模式提交")
		}
		if needNewCHAuth(base, up) {
			if strings.TrimSpace(up.CHDatabase) == "" || strings.TrimSpace(up.CHUsername) == "" {
				return response.BadRequest("在线评测必须填写 ClickHouse 数据库名与用户名")
			}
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
	effectiveTotal := int64(0)
	for _, slot := range spec.OfflineSlots {
		saved := up.OfflineCSV[slot.SlotKey]
		if saved != nil {
			effectiveTotal += saved.Size
		} else if base != nil && base.UsedEvalMode == model.EvalModeOffline {
			if prev, ok := base.OfflineFiles[slot.SlotKey]; ok {
				effectiveTotal += prev.Size
			} else if slot.Required {
				missing = append(missing, slot.SlotKey)
				continue
			} else {
				continue
			}
		} else if slot.Required {
			missing = append(missing, slot.SlotKey)
			continue
		} else {
			continue
		}
		parsed, ok := ins.Slots[slot.SlotKey]
		if !ok {
			// 并发期间规则新增了该槽位且基准恰好有同名旧文件未被预解析：
			// 严禁持锁重新读文件，要求刷新后重新提交。
			return response.Conflict(response.CodeOwnershipConflict, "评测规则已更新，请刷新后重新提交")
		}
		if err := checkOfflineSlotContent(slot, parsed); err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		return response.BadRequest("缺少必传离线 CSV 槽位：" + strings.Join(missing, "、")).
			WithDetails(map[string]any{"missing_slots": missing})
	}
	if effectiveTotal > MaxOfflineCSVTotalBytes {
		return response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge,
			"离线 CSV 合计超过 20MB 上限")
	}
	return nil
}

// sameWatermarks 以无序多重集比较预期水印，不修改入参切片。
func sameWatermarks(a, b []string) bool {
	left, right := slices.Clone(a), slices.Clone(b)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

// canInheritScore 判断本次增量更新能否免重测继承基准版本的有效客观分。
func canInheritScore(base *model.Submission, exp *model.Experiment, unit *model.TestUnit,
	spec *SubmissionSpecDTO, group *model.LabGroup, evalChanged bool) bool {
	if base == nil || evalChanged || spec.PureManual {
		return false
	}
	if base.ValidRunSeq == nil {
		return false
	}
	switch base.TestStatus {
	case model.TestStatusPassed, model.TestStatusPartialPassed, model.TestStatusFailed:
	default:
		return false
	}
	if base.TestUnitID == nil || base.TestUnitVersion == nil || exp.TestUnitID == nil ||
		unit == nil || *base.TestUnitID != *exp.TestUnitID || *base.TestUnitVersion != unit.Version {
		return false
	}
	if spec.RequiresWatermark && (group == nil || !sameWatermarks(base.WatermarkSnapshot, group.ExpectedWatermarks)) {
		return false
	}
	return true
}

// checkOfflineSlotContent 用最新规则校验已解析的表头与行数。// checkOfflineSlotContent 用最新规则校验已解析的表头与行数。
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

// inspectOfflineCSVFile 读取上传的临时 CSV 并解析。
func inspectOfflineCSVFile(slotKey string, saved *filestore.Saved) (csvInspection, error) {
	f, err := os.Open(saved.TempPath)
	if err != nil {
		return csvInspection{}, err
	}
	defer f.Close()
	return inspectOfflineCSVReader(slotKey, f)
}

// inspectOfflineCSVReader 解析离线 CSV 一次：读取上限、BOM 剥离、UTF-8、NUL、格式，
// 返回表头与行数。超过合计上限立即返回 41301。
func inspectOfflineCSVReader(slotKey string, r io.Reader) (csvInspection, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxOfflineCSVTotalBytes+1))
	if err != nil {
		return csvInspection{}, err
	}
	if int64(len(body)) > MaxOfflineCSVTotalBytes {
		return csvInspection{}, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge,
			"离线 CSV 合计超过 20MB 上限")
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

func (s *SubmissionService) encryptCHAuth(up *SubmissionUpload) (string, error) {
	// 数据库名与用户名已在 HTTP 入口规范化，密码保持原始值。
	body, err := json.Marshal(chCredentialPayload{
		Database: up.CHDatabase,
		Username: up.CHUsername,
		Password: up.CHPassword,
	})
	if err != nil {
		return "", err
	}
	return s.cipher.Encrypt(string(body))
}

// publishSubmissionFiles 按提交模式把允许的文件原子移入该提交的独立目录，
// 增量提交时通过硬链接/同目录原子复制复用基准版本未改动文件，汇总后一次 UPDATE 写回。
func (s *SubmissionService) publishSubmissionFiles(tx *gorm.DB, dir filestore.SubmissionDir,
	submissionID int64, mode string, spec *SubmissionSpecDTO, up *SubmissionUpload,
	base *model.Submission) (publishedFiles, error) {
	var out publishedFiles
	var baseDir filestore.SubmissionDir
	if base != nil {
		baseDir = filestore.SubmissionDir{ExpID: base.ExperimentID, GroupID: base.GroupID, SubID: base.ID}
	}
	if up.Report != nil {
		rel, err := s.store.PublishSubmissionFile(dir, up.Report, "report.pdf")
		if err != nil {
			return out, err
		}
		out.ReportPath, out.ReportFilename = rel, safeFilename(up.ReportName)
	} else if base != nil && base.ReportPath != "" {
		rel, err := s.store.CloneSubmissionFile(dir, baseDir, base.ReportPath, "report.pdf")
		if err != nil {
			return out, err
		}
		out.ReportPath, out.ReportFilename = rel, base.ReportFilename
	} else {
		return out, response.BadRequest("缺少实验报告 PDF")
	}
	if up.Code != nil {
		rel, err := s.store.PublishSubmissionFile(dir, up.Code, submissionCodeStorageName(up.CodeName))
		if err != nil {
			return out, err
		}
		out.CodePath, out.CodeFilename = rel, safeFilename(up.CodeName)
	} else if base != nil && base.CodePath != "" {
		// 使用源路径基名可正确保留 .tar.gz / .tgz / .zip 存储扩展名。
		rel, err := s.store.CloneSubmissionFile(dir, baseDir, base.CodePath, filepath.Base(base.CodePath))
		if err != nil {
			return out, err
		}
		out.CodePath, out.CodeFilename = rel, base.CodeFilename
	} else {
		return out, response.BadRequest("缺少源码压缩包")
	}
	if !spec.PureManual {
		if up.Watermark != nil {
			rel, err := s.store.PublishSubmissionFile(dir, up.Watermark, "watermark.txt")
			if err != nil {
				return out, err
			}
			out.WatermarkPath = rel
		} else if base != nil && base.WatermarkPath != "" {
			rel, err := s.store.CloneSubmissionFile(dir, baseDir, base.WatermarkPath, "watermark.txt")
			if err != nil {
				return out, err
			}
			out.WatermarkPath = rel
		}
	}
	// 在线与纯人工提交不发布离线 CSV；离线槽位必须已在规则中声明，未改动的槽位复用基准版本文件。
	if mode == model.EvalModeOffline && !spec.PureManual {
		// 这里的白名单是路径安全兜底：slotKey 参与正式文件路径拼接，
		// 即使规则复核遗漏也绝不允许客户端自造槽位名落到磁盘。
		declared := make(map[string]bool, len(spec.OfflineSlots))
		for _, slot := range spec.OfflineSlots {
			declared[slot.SlotKey] = true
		}
		for slotKey := range up.OfflineCSV {
			if !declared[slotKey] {
				return out, response.BadRequest("上传了规则未声明的离线槽位：" + slotKey)
			}
		}
		out.OfflineFiles = make(map[string]model.OfflineFile, len(spec.OfflineSlots))
		for _, slot := range spec.OfflineSlots {
			slotKey := slot.SlotKey
			name := "csv_" + slotKey + ".csv"
			if saved := up.OfflineCSV[slotKey]; saved != nil {
				rel, err := s.store.PublishSubmissionFile(dir, saved, name)
				if err != nil {
					return out, err
				}
				out.OfflineFiles[slotKey] = model.OfflineFile{
					Path: rel, Filename: up.OfflineCSVName[slotKey], Size: saved.Size,
				}
				continue
			}
			if base == nil || base.UsedEvalMode != model.EvalModeOffline {
				continue
			}
			prev, ok := base.OfflineFiles[slotKey]
			if !ok {
				continue
			}
			rel, err := s.store.CloneSubmissionFile(dir, baseDir, prev.Path, name)
			if err != nil {
				return out, err
			}
			out.OfflineFiles[slotKey] = model.OfflineFile{
				Path: rel, Filename: prev.Filename, Size: prev.Size,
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
