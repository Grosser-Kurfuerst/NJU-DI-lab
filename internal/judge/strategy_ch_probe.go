package judge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// chErrorCodePattern 提取 ClickHouse 错误文本中的错误码（形如 "Code: 60."）。
var chErrorCodePattern = regexp.MustCompile(`Code:\s*(\d+)`)

// chTimeoutErrorCode 是 ClickHouse 服务端执行超时（TIMEOUT_EXCEEDED）错误码。
const chTimeoutErrorCode = "159"

// PerSQLBudget 是单条 SQL 的执行预算。
const PerSQLBudget = 3 * time.Second

// ErrTaskTimeout 表示整体 15s 执行预算耗尽（区别于 SYSTEM_ERROR，需按已完成项计分）。
var ErrTaskTimeout = errors.New("评测整体预算耗尽")

// ClickHouseProbe 是在线评测策略：用受控只读客户端逐条执行规则 SQL。
type ClickHouseProbe struct {
	Client   *ClickHouseClient
	Endpoint Endpoint
	Auth     Auth
}

// Evaluate 先探活再逐条执行规则：探活失败、认证失败与规则 SQL 语法错误属系统级故障，
// 单条超时或学生侧数据问题只影响该项并继续执行。
func (p *ClickHouseProbe) Evaluate(ctx context.Context, rules []CheckRule) ([]CheckResultItem, error) {
	if err := p.alive(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ErrTaskTimeout
		}
		return nil, systemError("ClickHouse 探活失败", err)
	}
	items := make([]CheckResultItem, 0, len(rules))
	for i := range rules {
		item, err := p.evaluateRule(ctx, &rules[i])
		if err != nil {
			return items, err
		}
		items = append(items, item)
	}
	return items, nil
}

// alive 执行前置 SELECT 1 探活，区分连接/认证故障。
func (p *ClickHouseProbe) alive(ctx context.Context) error {
	sqlCtx, cancel := context.WithTimeout(ctx, PerSQLBudget)
	defer cancel()
	if _, err := p.Client.Query(sqlCtx, p.Endpoint, p.Auth, "SELECT 1 AS ok", nil); err != nil {
		return err
	}
	return nil
}

// evaluateRule 执行单条规则并求值断言。
func (p *ClickHouseProbe) evaluateRule(ctx context.Context, rule *CheckRule) (CheckResultItem, error) {
	item := CheckResultItem{CheckID: rule.CheckID, Title: rule.Title, Score: rule.Score}
	sqlCtx, cancel := context.WithTimeout(ctx, PerSQLBudget)
	defer cancel()
	rows, err := p.Client.Query(sqlCtx, p.Endpoint, p.Auth, rule.SQL, p.queryParams())
	if err != nil {
		// 整体预算耗尽优先判定，避免误记成学生侧超时。
		if ctx.Err() != nil {
			return item, ErrTaskTimeout
		}
		// 客户端 ctx 超时与服务端 max_execution_time 超时（Code 159）统一记 TIMEOUT。
		if errors.Is(err, context.DeadlineExceeded) || chErrorCode(err) == chTimeoutErrorCode {
			item.Status = StatusTimeout
			item.Message = "单条 SQL 超过 3s 预算"
			return item, nil
		}
		if isSystemLevelQueryError(err) {
			return item, systemError("检查项 "+rule.CheckID+" 的 SQL 无法执行", err)
		}
		item.Status = StatusFail
		item.Message = studentQueryFailure(err)
		return item, nil
	}
	res := EvaluateAssertion(rule.Assertion, rows)
	if !res.Passed {
		item.Status = StatusFail
		item.Message = res.Message
		return item, nil
	}
	item.Status = StatusPass
	item.Awarded = rule.Score
	return item, nil
}

// queryParams 绑定内置模板参数 {db:String}，取学生填写的 ClickHouse 数据库名。
func (p *ClickHouseProbe) queryParams() map[string]string {
	if p.Auth.Database == "" {
		return nil
	}
	return map[string]string{"db": p.Auth.Database}
}

// chErrorCode 提取 ClickHouse 错误码，非 ClickHouse 错误返回空串。
func chErrorCode(err error) string {
	chErr := asClickHouseError(err)
	if chErr == nil {
		return ""
	}
	if matched := chErrorCodePattern.FindStringSubmatch(chErr.Message); matched != nil {
		return matched[1]
	}
	return ""
}

// studentQueryFailure 生成学生可见的 SQL 失败诊断：只暴露错误类别与 ClickHouse 错误码，
// 绝不回显响应体原文（ClickHouse 的缺表/缺列报错会内嵌规则 SQL）。
func studentQueryFailure(err error) string {
	chErr := asClickHouseError(err)
	if chErr == nil {
		return "SQL 执行失败，请检查离线表与列是否与作业要求一致"
	}
	code := chErrorCode(err)
	if code == "" {
		return "SQL 执行失败，请检查离线表与列是否与作业要求一致"
	}
	return fmt.Sprintf("SQL 执行失败（ClickHouse 错误码 %s）：%s", code, queryFailureHint(code))
}

// queryFailureHint 按 ClickHouse 错误码给出学生可执行的排查提示。
func queryFailureHint(code string) string {
	switch code {
	case "60":
		return "表不存在，请确认作业要求的表已建好"
	case "47":
		return "列不存在，请确认表结构与作业要求一致"
	case "81":
		return "数据库不存在，请确认 ClickHouse 数据库名"
	default:
		return "请检查表与列是否与作业要求一致"
	}
}

// systemError 生成可写给学生看的系统级诊断：只保留失败阶段与状态码，
// 绝不包含规则 SQL、连接凭据等敏感内容（详细原因由运维排查）。
func systemError(label string, err error) error {
	chErr := asClickHouseError(err)
	if chErr == nil {
		return fmt.Errorf("%s", label)
	}
	if chErr.Stage == StageConnect || chErr.Stage == StageAuth {
		return fmt.Errorf("%s：ClickHouse %s 阶段失败", label, chErr.Stage)
	}
	return fmt.Errorf("%s：SQL 语法错误（HTTP %d）", label, chErr.Status)
}

// isSystemLevelQueryError 判定系统级故障：连接/认证失败或管理员规则 SQL 语法错误。
// 学生侧数据问题（缺表、缺列、类型不符等）不属于系统级故障。
func isSystemLevelQueryError(err error) bool {
	chErr := asClickHouseError(err)
	if chErr == nil {
		return false
	}
	if chErr.Stage == StageConnect || chErr.Stage == StageAuth {
		return true
	}
	// ClickHouse 语法错误固定带 "Code: 62."，属管理员规则缺陷。
	return strings.Contains(chErr.Message, "Code: 62.")
}
