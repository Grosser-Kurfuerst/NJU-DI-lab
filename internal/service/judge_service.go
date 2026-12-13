package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// clickHousePingBudget 是单次同步预检的全链路总预算。
const clickHousePingBudget = 3 * time.Second

// PingInput 是 ClickHouse 同步预检请求体。
type PingInput struct {
	Database     string `json:"database"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	ExperimentID *int64 `json:"experiment_id"`
}

// JudgeWaker 在入队后唤醒 Worker（由队列实现）。
type JudgeWaker interface {
	Wake()
}

// JudgeService 编排 ClickHouse 同步预检、评测入队与结果查询；执行由 judge 包的策略完成。
type JudgeService struct {
	db     *gorm.DB
	envs   *EnvService
	pinger *judge.Pinger
	waker  JudgeWaker
}

// NewJudgeService 构造预检编排服务；waker 为 nil 时入队不唤醒（仅按巡检周期领取）。
func NewJudgeService(db *gorm.DB, envs *EnvService, pinger *judge.Pinger, waker JudgeWaker) *JudgeService {
	return &JudgeService{db: db, envs: envs, pinger: pinger, waker: waker}
}

// PingClickHouse 执行零写入的三阶段预检：连通 → 认证 → 表名比对。
// 端点的唯一来源是 M2 的 envprovider 解析结果。
func (s *JudgeService) PingClickHouse(ctx context.Context, userID int64, in PingInput) (*judge.PingResult, error) {
	in.Database = strings.TrimSpace(in.Database)
	in.Username = strings.TrimSpace(in.Username)
	if in.Database == "" || in.Username == "" {
		return nil, response.BadRequest("ClickHouse 数据库名与用户名不能为空")
	}
	if in.ExperimentID != nil && *in.ExperimentID <= 0 {
		return nil, response.BadRequest("experiment_id 不合法")
	}
	// 整次预检共享 3s 预算，涵盖小组解析、端点解析、连接、认证、查表与读响应全链路。
	ctx, cancel := context.WithTimeout(ctx, clickHousePingBudget)
	defer cancel()

	groupID, err := s.userGroupID(ctx, userID)
	if err != nil {
		return nil, err
	}
	// 同组 3s 冷却：先判定再解析端点，超频请求不做任何额外查询。
	if !s.pinger.Allow(groupID) {
		return nil, response.New(response.CodeRateLimited, http.StatusTooManyRequests,
			"预检请求过于频繁，请 3 秒后重试")
	}
	expectedTables, err := s.pingExpectedTables(ctx, in.ExperimentID)
	if err != nil {
		return nil, err
	}
	endpoint, err := s.envs.ResolveClickHouseEndpoint(ctx, groupID)
	if err != nil {
		return nil, err
	}

	result := s.pinger.Ping(ctx, judge.PingRequest{
		Endpoint: judge.Endpoint{Host: endpoint.Host, HTTPPort: endpoint.HTTPPort},
		Auth: judge.Auth{
			Database: in.Database, Username: in.Username, Password: in.Password,
		},
		ExpectedTables: expectedTables,
	})
	return &result, nil
}

// userGroupID 返回当前用户所属小组，未分组时直接拒绝。
func (s *JudgeService) userGroupID(ctx context.Context, userID int64) (int64, error) {
	var member model.LabGroupMember
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, response.BadRequest("你尚未加入实验小组，无法预检 ClickHouse")
	}
	if err != nil {
		return 0, err
	}
	return member.GroupID, nil
}

// pingExpectedTables 返回实验绑定规则声明的预期表名；未绑定规则时返回 nil 表示跳过表名比对。
func (s *JudgeService) pingExpectedTables(ctx context.Context, experimentID *int64) ([]string, error) {
	if experimentID == nil {
		return nil, nil
	}
	var exp model.Experiment
	err := s.db.WithContext(ctx).First(&exp, *experimentID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, response.NotFound("实验不存在")
	}
	if err != nil {
		return nil, err
	}
	if exp.Archived {
		return nil, response.NotFound("实验不存在")
	}
	if exp.TestUnitID == nil {
		return nil, nil
	}
	var unit model.TestUnit
	if err := s.db.WithContext(ctx).First(&unit, *exp.TestUnitID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, response.BadRequest("实验绑定的评测规则不存在，请联系管理员")
		}
		return nil, err
	}
	if len(unit.ExpectedTables) == 0 {
		return nil, nil
	}
	return unit.ExpectedTables, nil
}
