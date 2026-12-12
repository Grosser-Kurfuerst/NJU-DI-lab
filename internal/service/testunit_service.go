package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// TestUnitDTO 是评测规则单元视图，管理员可见完整规则。
type TestUnitDTO struct {
	ID                 int64                 `json:"id"`
	Version            int                   `json:"version"`
	Description        string                `json:"description"`
	Payload            judge.TestUnitPayload `json:"payload"`
	TotalScore         float64               `json:"total_score"`
	BoundExperimentIDs []int64               `json:"bound_experiment_ids"`
	CreatedAt          time.Time             `json:"created_at"`
	UpdatedAt          time.Time             `json:"updated_at"`
}

// TestUnitInput 是创建/更新规则单元的请求体；payload 即不可变快照内容。
type TestUnitInput struct {
	Description string                `json:"description"`
	Payload     judge.TestUnitPayload `json:"payload"`
}

// TestUnitService 负责规则单元增删改查、不可变快照与实验绑定。
type TestUnitService struct {
	db *gorm.DB
}

// NewTestUnitService 构造规则单元服务。
func NewTestUnitService(db *gorm.DB) *TestUnitService { return &TestUnitService{db: db} }

// List 返回全部规则单元及其已绑定实验。
func (s *TestUnitService) List(ctx context.Context) ([]TestUnitDTO, error) {
	var units []model.TestUnit
	if err := s.db.WithContext(ctx).Order("id ASC").Find(&units).Error; err != nil {
		return nil, err
	}
	bound, err := s.boundExperimentIDs(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]TestUnitDTO, 0, len(units))
	for i := range units {
		items = append(items, toTestUnitDTO(&units[i], bound[units[i].ID]))
	}
	return items, nil
}

// Create 校验规则结构并写入首版不可变快照。
func (s *TestUnitService) Create(ctx context.Context, in TestUnitInput) (*TestUnitDTO, error) {
	payload := in.Payload
	payload.Version = 1
	normalizeTestUnitPayload(&payload)
	if err := payload.Validate(); err != nil {
		return nil, response.BadRequest(err.Error())
	}
	now := time.Now()
	unit := model.TestUnit{
		Version:              1,
		Description:          strings.TrimSpace(in.Description),
		ExpectedTables:       payload.ExpectedTables,
		WatermarkRule:        payload.WatermarkRule,
		OnlineRules:          payload.OnlineRules,
		OfflineSlotsAndRules: payload.OfflineSlotsAndRules,
		ExportScriptHint:     payload.ExportScriptHint,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&unit).Error; err != nil {
			return err
		}
		return insertSnapshotTx(tx, unit.ID, payload)
	})
	if err != nil {
		return nil, err
	}
	return s.get(ctx, unit.ID)
}

// Update 递增版本并写入新快照；已完成快照永不被覆盖。
// 已绑定实验的满分与评测模式必须在同一事务内、按 test_units → experiments 锁序复核。
func (s *TestUnitService) Update(ctx context.Context, id int64, in TestUnitInput) (*TestUnitDTO, error) {
	payload := in.Payload
	normalizeTestUnitPayload(&payload)
	if err := payload.Validate(); err != nil {
		return nil, response.BadRequest(err.Error())
	}
	description := strings.TrimSpace(in.Description)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var unit model.TestUnit
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&unit, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("评测规则不存在")
		}
		if err != nil {
			return err
		}
		payload.Version = unit.Version + 1
		bound, err := lockBoundExperimentsTx(tx, id)
		if err != nil {
			return err
		}
		conflicts := make([]string, 0, len(bound))
		for i := range bound {
			if issue := compatibilityIssue(&payload, bound[i].ID, bound[i].EvalMode, bound[i].AutoMaxScore); issue != "" {
				conflicts = append(conflicts, issue)
			}
		}
		if len(conflicts) > 0 {
			return incompatibleTestUnitError(bound, conflicts)
		}
		if err := updateTestUnitTx(tx, id, description, payload); err != nil {
			return err
		}
		return insertSnapshotTx(tx, id, payload)
	})
	if err != nil {
		return nil, err
	}
	return s.get(ctx, id)
}

// BindExperiment 绑定或解绑（testUnitID 为 nil）实验的规则单元。
// 事务先按 id ASC 锁定全部规则单元，再锁实验行，保证全局锁序与规则快照读取稳定。
func (s *TestUnitService) BindExperiment(ctx context.Context, experimentID int64, testUnitID *int64) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		units, err := lockAllTestUnitsTx(tx)
		if err != nil {
			return err
		}
		var exp model.Experiment
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&exp, experimentID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return response.NotFound("实验不存在")
		}
		if err != nil {
			return err
		}
		if testUnitID != nil {
			unit, ok := units[*testUnitID]
			if !ok {
				return response.NotFound("评测规则不存在")
			}
			payload := payloadFromTestUnit(&unit)
			if issue := compatibilityIssue(&payload, exp.ID, exp.EvalMode, exp.AutoMaxScore); issue != "" {
				return response.BadRequest(issue)
			}
		}
		return tx.Model(&model.Experiment{}).Where("id = ?", experimentID).Updates(map[string]any{
			"test_unit_id": testUnitID, "updated_at": time.Now(),
		}).Error
	})
}

func (s *TestUnitService) get(ctx context.Context, id int64) (*TestUnitDTO, error) {
	var unit model.TestUnit
	err := s.db.WithContext(ctx).First(&unit, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("评测规则不存在")
	}
	if err != nil {
		return nil, err
	}
	bound, err := s.boundExperimentIDs(ctx)
	if err != nil {
		return nil, err
	}
	dto := toTestUnitDTO(&unit, bound[id])
	return &dto, nil
}

func (s *TestUnitService) boundExperimentIDs(ctx context.Context) (map[int64][]int64, error) {
	var rows []struct {
		ID         int64
		TestUnitID int64
	}
	if err := s.db.WithContext(ctx).Model(&model.Experiment{}).
		Select("id, test_unit_id").Where("test_unit_id IS NOT NULL").
		Order("id ASC").Scan(&rows).Error; err != nil {
		return nil, err
	}
	bound := make(map[int64][]int64, len(rows))
	for _, row := range rows {
		bound[row.TestUnitID] = append(bound[row.TestUnitID], row.ID)
	}
	return bound, nil
}

func toTestUnitDTO(unit *model.TestUnit, boundExperimentIDs []int64) TestUnitDTO {
	if boundExperimentIDs == nil {
		boundExperimentIDs = []int64{}
	}
	payload := payloadFromTestUnit(unit)
	return TestUnitDTO{
		ID: unit.ID, Version: unit.Version, Description: unit.Description,
		Payload: payload, TotalScore: payload.TotalScore(),
		BoundExperimentIDs: boundExperimentIDs,
		CreatedAt:          unit.CreatedAt, UpdatedAt: unit.UpdatedAt,
	}
}

func payloadFromTestUnit(unit *model.TestUnit) judge.TestUnitPayload {
	return judge.TestUnitPayload{
		Version:              unit.Version,
		ExpectedTables:       unit.ExpectedTables,
		WatermarkRule:        unit.WatermarkRule,
		OnlineRules:          unit.OnlineRules,
		OfflineSlotsAndRules: unit.OfflineSlotsAndRules,
		ExportScriptHint:     unit.ExportScriptHint,
	}
}

// normalizeTestUnitPayload 保证 JSONB 列写入空数组而不是 null。
func normalizeTestUnitPayload(p *judge.TestUnitPayload) {
	if p.ExpectedTables == nil {
		p.ExpectedTables = []string{}
	}
	if p.OnlineRules == nil {
		p.OnlineRules = []judge.CheckRule{}
	}
	if p.OfflineSlotsAndRules.Slots == nil {
		p.OfflineSlotsAndRules.Slots = []judge.OfflineSlot{}
	}
	if p.OfflineSlotsAndRules.Rules == nil {
		p.OfflineSlotsAndRules.Rules = []judge.CheckRule{}
	}
}

// updateTestUnitTx 以显式 jsonb 转换写回规则列，避免 map 更新绕过 JSON 序列化。
func updateTestUnitTx(tx *gorm.DB, id int64, description string, payload judge.TestUnitPayload) error {
	expectedTables, err := json.Marshal(payload.ExpectedTables)
	if err != nil {
		return err
	}
	watermarkRule, err := json.Marshal(payload.WatermarkRule)
	if err != nil {
		return err
	}
	onlineRules, err := json.Marshal(payload.OnlineRules)
	if err != nil {
		return err
	}
	offlineRules, err := json.Marshal(payload.OfflineSlotsAndRules)
	if err != nil {
		return err
	}
	return tx.Exec(`UPDATE test_units SET version = ?, description = ?, expected_tables = ?::jsonb,
		watermark_rule = ?::jsonb, online_rules = ?::jsonb, offline_slots_and_rules = ?::jsonb,
		export_script_hint = ?, updated_at = NOW() WHERE id = ?`,
		payload.Version, description, string(expectedTables), string(watermarkRule),
		string(onlineRules), string(offlineRules), payload.ExportScriptHint, id).Error
}

func insertSnapshotTx(tx *gorm.DB, unitID int64, payload judge.TestUnitPayload) error {
	return tx.Create(&model.TestUnitSnapshot{
		TestUnitID: unitID, Version: payload.Version, Payload: payload, CreatedAt: time.Now(),
	}).Error
}

// lockAllTestUnitsTx 按 id ASC 锁定全部规则单元，满足全局锁序第一步。
// 实验侧写操作无法在加锁前安全预读绑定关系，因此统一锁定整表（规则单元为管理员维护的小表），
// 从而在持有实验行锁时读到稳定的规则快照。
func lockAllTestUnitsTx(tx *gorm.DB) (map[int64]model.TestUnit, error) {
	var units []model.TestUnit
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id ASC").Find(&units).Error; err != nil {
		return nil, err
	}
	result := make(map[int64]model.TestUnit, len(units))
	for i := range units {
		result[units[i].ID] = units[i]
	}
	return result, nil
}

// lockBoundExperimentsTx 在已持 test_units 行锁后按 id ASC 锁定全部已绑定实验。
func lockBoundExperimentsTx(tx *gorm.DB, unitID int64) ([]model.Experiment, error) {
	var experiments []model.Experiment
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("test_unit_id = ?", unitID).Order("id ASC").Find(&experiments).Error
	return experiments, err
}

// compatibilityIssue 复核规则的评测模式覆盖与满分一致性，返回空串表示兼容。
func compatibilityIssue(payload *judge.TestUnitPayload, experimentID int64, evalMode string, autoMaxScore float64) string {
	switch evalMode {
	case model.EvalModeOnline:
		if !payload.HasOnlineRules() {
			return fmt.Sprintf("实验 %d 为在线评测，但规则未声明在线检查项", experimentID)
		}
	case model.EvalModeOffline:
		if !payload.HasOfflineRules() {
			return fmt.Sprintf("实验 %d 为离线评测，但规则未声明离线检查项", experimentID)
		}
	case model.EvalModeBoth:
		if !payload.HasOnlineRules() || !payload.HasOfflineRules() {
			return fmt.Sprintf("实验 %d 为双模评测，规则必须同时声明在线与离线检查项", experimentID)
		}
	}
	if math.Abs(payload.TotalScore()-autoMaxScore) > judge.ScoreEpsilon {
		return fmt.Sprintf("实验 %d 的自动评测满分 %.2f 与规则总分 %.2f 不一致", experimentID, autoMaxScore, payload.TotalScore())
	}
	return ""
}

func incompatibleTestUnitError(experiments []model.Experiment, issues []string) *response.AppError {
	ids := make([]int64, 0, len(experiments))
	for i := range experiments {
		ids = append(ids, experiments[i].ID)
	}
	return response.BadRequest("规则与已绑定实验不兼容：" + strings.Join(issues, "；")).
		WithDetails(map[string]any{"conflicting_experiment_ids": ids, "issues": issues})
}
