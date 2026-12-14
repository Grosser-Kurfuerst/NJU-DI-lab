package judge

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

// 预检诊断提示。
const (
	hintConnect  = "请排查容器内 ClickHouse 是否已启动且配置 listen_host 0.0.0.0"
	hintReadonly = "请使用仅授予所需 SELECT 权限、且未固定 readonly 的专用评测账号；平台请求会强制 readonly=1 与查询限额，账号级固定 readonly（1 或 2）会与请求冲突"
	hintDeadline = "预检超过 3 秒预算，请确认 ClickHouse 负载与网络后重试"
	hintCanceled = "请求已取消，请重新发起预检"
)

// PingRequest 是一次同步预检的输入。
type PingRequest struct {
	Endpoint Endpoint
	Auth     Auth
	// ExpectedTables 为 nil 时只做连通与认证预检（容器控制台入口）；
	// 非 nil 时进一步比对 system.tables 中的表名。
	ExpectedTables []string
}

// PingResult 是同步预检的三阶段诊断结果。
type PingResult struct {
	OK            bool     `json:"ok"`
	Stage         string   `json:"stage"`
	Version       string   `json:"version,omitempty"`
	MatchedCount  int      `json:"matched_count"`
	TotalExpected int      `json:"total_expected"`
	MissingTables []string `json:"missing_tables,omitempty"`
	Message       string   `json:"message,omitempty"`
	Hint          string   `json:"hint,omitempty"`
}

// Pinger 提供同组冷却与三阶段同步预检，零数据库写入。
type Pinger struct {
	client   *ClickHouseClient
	cooldown time.Duration

	mu       sync.Mutex
	lastPing map[int64]time.Time
}

// NewPinger 构造预检器；cooldown 是同一小组的最小请求间隔。
func NewPinger(client *ClickHouseClient, cooldown time.Duration) *Pinger {
	return &Pinger{client: client, cooldown: cooldown, lastPing: make(map[int64]time.Time)}
}

// Allow 判定该组是否已过冷却期；命中冷却时直接拒绝且不刷新计时。
func (p *Pinger) Allow(groupID int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if last, ok := p.lastPing[groupID]; ok && now.Sub(last) < p.cooldown {
		return false
	}
	p.lastPing[groupID] = now
	return true
}

// Ping 执行版本探活与可选的表名比对；调用方负责整次请求的 ctx 预算。
func (p *Pinger) Ping(ctx context.Context, req PingRequest) PingResult {
	rows, err := p.client.Query(ctx, req.Endpoint, req.Auth, "SELECT version() AS ver", nil)
	if err != nil {
		return failureResult(err, StageAuth, "")
	}
	version := firstCellString(rows, "ver")
	if strings.TrimSpace(version) == "" {
		// HTTP 200 但无有效版本行（空响应/{}/null/缺 ver）不能算作认证成功。
		return PingResult{
			OK:      false,
			Stage:   StageAuth,
			Message: "ClickHouse 版本探测未返回有效结果（响应缺少非空 version 字段）",
			Hint:    "请确认 ClickHouse 服务版本正常且账号具备查询权限",
		}
	}
	result := PingResult{OK: true, Stage: StageAuth, Version: version}
	if req.ExpectedTables == nil {
		return result
	}
	tableRows, err := p.client.Query(ctx, req.Endpoint, req.Auth,
		"SELECT name FROM system.tables WHERE database = {db:String}", map[string]string{"db": req.Auth.Database})
	if err != nil {
		failure := failureResult(err, StageTables, result.Version)
		return failure
	}
	result.Stage = StageTables
	result.TotalExpected = len(req.ExpectedTables)
	result.MatchedCount, result.MissingTables = compareTableNames(req.ExpectedTables, tableRows)
	return result
}

// failureResult 把查询错误映射为对应阶段的诊断，并给出可操作提示。
func failureResult(err error, defaultStage, version string) PingResult {
	stage := defaultStage
	message := err.Error()
	// 取消与超时通过错误链判定，不依赖 Context 错误文本。
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		if defaultStage == StageAuth {
			// 认证探活阶段的超时通常意味着连接迟迟未建立。
			stage = StageConnect
		}
		return PingResult{OK: false, Stage: stage, Version: version, Message: message, Hint: hintDeadline}
	case errors.Is(err, context.Canceled):
		return PingResult{OK: false, Stage: stage, Version: version, Message: message, Hint: hintCanceled}
	}
	hint := ""
	if chErr := asClickHouseError(err); chErr != nil {
		if chErr.Stage == StageConnect {
			stage = StageConnect
			hint = hintConnect
		} else if isReadonlySettingFailure(chErr.Message) {
			stage = StageAuth
			hint = hintReadonly
		}
	}
	return PingResult{OK: false, Stage: stage, Version: version, Message: message, Hint: hint}
}

// compareTableNames 返回期望表的命中数量与缺失表名。
func compareTableNames(expected []string, rows []Row) (int, []string) {
	existing := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if name, ok := row["name"].(string); ok {
			existing[strings.TrimSpace(name)] = struct{}{}
		}
	}
	matched := 0
	missing := make([]string, 0, len(expected))
	for _, table := range expected {
		if _, ok := existing[table]; ok {
			matched++
			continue
		}
		missing = append(missing, table)
	}
	return matched, missing
}

// firstCellString 取首行指定列的字符串形态。
func firstCellString(rows []Row, column string) string {
	if len(rows) == 0 {
		return ""
	}
	value, ok := rows[0][column].(string)
	if !ok {
		return ""
	}
	return value
}
