package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// submissionOrphanAge 是启动清理时判定临时文件滞留的阈值。
const submissionOrphanAge = time.Hour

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
// 传入 base_submission_id 时以基准版本为基础增量生成独立新版本，满足条件可免重测继承客观分。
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
	// 增量提交在解析上传内容前先读取基准版本，尽早拦截不存在/跨组/跨实验/在途基准。
	var basePre *model.Submission
	if up.BaseSubmissionID != nil {
		basePre, err = s.loadBaseSubmission(s.db.WithContext(ctx), experimentID, groupID, *up.BaseSubmissionID, false)
		if err != nil {
			return nil, err
		}
	}
	rawMode := up.UsedEvalMode
	if basePre != nil && rawMode == "" && !spec.PureManual {
		rawMode = basePre.UsedEvalMode
	}
	mode, err := resolveSubmissionMode(spec, rawMode)
	if err != nil {
		return nil, err
	}
	// 事务外一次性校验并解析上传内容（每个 CSV 只完整解析一次，含沿用基准版本的 CSV）。
	inspection, err := s.inspectUpload(spec, mode, up, basePre)
	if err != nil {
		return nil, err
	}
	// 在线凭据仅在确实以在线模式入库且客户端提供了凭据字段时加密。
	chEncrypted := ""
	if !spec.PureManual && mode == model.EvalModeOnline && up.HasCHAuth() && strings.TrimSpace(up.CHDatabase) != "" {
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
		// 先复核开放状态，避免解引用草稿实验的 nil 规格。
		if err := checkSubmissionOpen(&locked, time.Now()); err != nil {
			return err
		}
		currentSpec, currentUnit, err := loadSubmissionSpecTx(tx, &locked)
		if err != nil {
			return err
		}
		if currentSpec.PureManual != spec.PureManual {
			return response.Conflict(response.CodeOwnershipConflict, "实验评测模式已变更，请刷新后重新提交")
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
		var base *model.Submission
		if up.BaseSubmissionID != nil {
			base, err = s.loadBaseSubmission(tx, experimentID, groupID, *up.BaseSubmissionID, true)
			if err != nil {
				return err
			}
		}
		rawTxMode := up.UsedEvalMode
		if base != nil && rawTxMode == "" && !currentSpec.PureManual {
			rawTxMode = base.UsedEvalMode
		}
		txMode, err := resolveSubmissionMode(currentSpec, rawTxMode)
		if err != nil || txMode != mode {
			// 实验评测模式在上传期间发生变更：凭据与文件组合已与新模式不匹配，要求重新提交。
			return response.Conflict(response.CodeOwnershipConflict, "实验评测模式已变更，请刷新后重新提交")
		}
		changed, evalChanged := diffSubmissionChanges(base, currentSpec, txMode, up)
		if base != nil && len(changed) == 0 {
			return response.BadRequest("未修改任何材料，请至少替换一项文件、凭据或评测模式")
		}
		// 用最新规则复核上传内容；文件已在事务外解析，这里不再读文件。
		if err := verifyUploadContent(inspection, currentSpec, txMode, up, base); err != nil {
			return err
		}
		encrypted := ""
		if txMode == model.EvalModeOnline && !currentSpec.PureManual {
			if needNewCHAuth(base, up) {
				if chEncrypted == "" {
					return response.BadRequest("在线评测必须填写 ClickHouse 数据库名与用户名")
				}
				encrypted = chEncrypted
			} else {
				encrypted = base.CHAuthParamsEnc
			}
		}
		inheritScore := canInheritScore(base, &locked, currentUnit, currentSpec, &group, evalChanged)
		// 在线模式非免重测继承时必须存在有效 ClickHouse 端点；复用事务连接以免连接池饱和。
		if txMode == model.EvalModeOnline && !currentSpec.PureManual && !inheritScore {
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
			CHAuthParamsEnc:  encrypted,
			OfflineFiles:     map[string]model.OfflineFile{},
			BaseSubmissionID: up.BaseSubmissionID,
			ChangedFields:    changed,
			CreatedAt:        now, UpdatedAt: now,
		}
		if inheritScore {
			inheritedFrom := base.ID
			if base.ScoreInheritedFromID != nil {
				inheritedFrom = *base.ScoreInheritedFromID
			}
			unitID, unitVer := *base.TestUnitID, *base.TestUnitVersion
			runSeq, validRunSeq := 1, 1
			created.TestUnitID = &unitID
			created.TestUnitVersion = &unitVer
			created.WatermarkSnapshot = slices.Clone(base.WatermarkSnapshot)
			created.RunSeq = runSeq
			created.ValidRunSeq = &validRunSeq
			created.TestStatus = base.TestStatus
			created.QueuedAt = nil
			created.StartedAt = nil
			created.JudgedAt = base.JudgedAt
			created.ValidJudgedAt = base.ValidJudgedAt
			created.LastError = ""
			created.AutoScore = base.AutoScore
			created.ValidationResults = slices.Clone(base.ValidationResults)
			created.ScoreInheritedFromID = &inheritedFrom
		}
		if err := tx.Create(&created).Error; err != nil {
			return err
		}
		dir = filestore.SubmissionDir{ExpID: experimentID, GroupID: groupID, SubID: created.ID}
		if published, err = s.publishSubmissionFiles(tx, dir, created.ID, txMode, currentSpec, up, base); err != nil {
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
		// 个人最终成绩按该实验已批阅正式版折算（含截止前最高有效客观分），同样在事务内完成读取。
		meta := experimentScoringMeta{ScoreCap: locked.ScoreCap, PureManual: isPureManualExperiment(&locked)}
		if myFinalScore, err = reviewedFinalScoreTx(tx, experimentID, userID, meta); err != nil {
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

// loadBaseSubmission 读取增量更新的基准提交；lock 为真时在调用方事务内加行锁。
func (s *SubmissionService) loadBaseSubmission(db *gorm.DB, experimentID, groupID, baseID int64,
	lock bool) (*model.Submission, error) {
	query := db
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var base model.Submission
	if err := query.First(&base, baseID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.NotFound("基准提交不存在")
		}
		return nil, err
	}
	if base.GroupID != groupID {
		return nil, response.Forbidden("无权基于其他小组的提交更新")
	}
	if base.ExperimentID != experimentID {
		return nil, response.BadRequest("基准提交不属于当前实验")
	}
	if base.TestStatus == model.TestStatusQueued || base.TestStatus == model.TestStatusTesting {
		return nil, response.Conflict(response.CodeJudgeBusy, "基准提交正在排队或评测中，请等待本次评测完成后再更新")
	}
	return &base, nil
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
