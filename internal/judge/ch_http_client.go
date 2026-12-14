package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// 受控 ClickHouse HTTP 客户端的固定安全上限。
const (
	// chMaxResponseBytes 是单条查询响应体上限，防止失控响应撑爆内存。
	chMaxResponseBytes = 4 * 1024 * 1024
	// chErrorExcerptBytes 是非 200 响应截断上报的字节数。
	chErrorExcerptBytes = 512
	// chQueryTimeLimitSec 是单条查询的服务端执行上限（秒）。
	chQueryTimeLimitSec = 3
	// chMaxResultRows 是单条查询的扫描行数上限。
	chMaxResultRows = 1000
)

// 预检与查询失败阶段。
const (
	StageConnect = "CONNECT"
	StageAuth    = "AUTH"
	StageTables  = "TABLES"
	// StageQuery 表示已通过连通与认证，但 SQL 执行本身失败。
	StageQuery = "QUERY"
)

// Endpoint 是受控 ClickHouse HTTP 端点，唯一来源为 M2 的 envprovider 端点解析。
type Endpoint struct {
	Host     string
	HTTPPort int
}

// Auth 是学生填写的只读 ClickHouse 凭据。
type Auth struct {
	Database string
	Username string
	Password string
}

// ClickHouseError 描述受控查询的失败阶段与截断后的诊断原文。
// 底层错误（连接、读写、context 取消等）通过 Unwrap 保留，便于 errors.Is 判定。
type ClickHouseError struct {
	Stage   string
	Status  int
	Message string
	err     error
}

// Error 实现 error 接口。
func (e *ClickHouseError) Error() string { return e.Message }

// Unwrap 暴露底层错误，保留 context.Canceled / context.DeadlineExceeded 等错误链。
func (e *ClickHouseError) Unwrap() error { return e.err }

// ClickHouseClient 是仅走锁定 HTTP 端口的受控只读客户端：
// 禁用代理与长连接、拒绝 3xx 跳转、限制响应字节数并强制 readonly=1。
type ClickHouseClient struct {
	http *http.Client
}

// NewClickHouseClient 构造受控 ClickHouse HTTP 客户端。
func NewClickHouseClient() *ClickHouseClient {
	return &ClickHouseClient{http: &http.Client{
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// 超时完全由调用方 ctx 预算控制，避免与 15s/3s 预算冲突。
	}}
}

// Query 执行单条只读 SQL，按 JSONEachRow 解析结果行。
// SQL 置于请求体，绑定参数经 param_<name> 传递；执行失败返回 *ClickHouseError。
func (c *ClickHouseClient) Query(ctx context.Context, endpoint Endpoint, auth Auth,
	sql string, params map[string]string) ([]Row, error) {
	values := url.Values{}
	values.Set("default_format", "JSONEachRow")
	values.Set("readonly", "1")
	values.Set("max_execution_time", strconv.Itoa(chQueryTimeLimitSec))
	values.Set("max_result_rows", strconv.Itoa(chMaxResultRows))
	for name, value := range params {
		values.Set("param_"+name, value)
	}
	target := url.URL{
		Scheme:   "http",
		Host:     net.JoinHostPort(endpoint.Host, strconv.Itoa(endpoint.HTTPPort)),
		RawQuery: values.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), strings.NewReader(sql))
	if err != nil {
		return nil, &ClickHouseError{Stage: StageConnect, Message: "构造 ClickHouse 请求失败：" + err.Error(), err: err}
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("X-ClickHouse-User", auth.Username)
	req.Header.Set("X-ClickHouse-Key", auth.Password)
	if auth.Database != "" {
		req.Header.Set("X-ClickHouse-Database", auth.Database)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &ClickHouseError{Stage: StageConnect, Message: "无法连接 ClickHouse：" + err.Error(), err: err}
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, chMaxResponseBytes+1))
	if err != nil {
		return nil, &ClickHouseError{
			Stage: StageConnect, Status: resp.StatusCode,
			Message: "读取 ClickHouse 响应失败：" + err.Error(), err: err,
		}
	}
	if len(body) > chMaxResponseBytes {
		return nil, &ClickHouseError{
			Stage:   StageQuery,
			Status:  resp.StatusCode,
			Message: fmt.Sprintf("ClickHouse 响应超过 %dMB 上限", chMaxResponseBytes/(1024*1024)),
		}
	}
	if resp.StatusCode != http.StatusOK {
		message := strings.TrimSpace(string(body))
		if len(message) > chErrorExcerptBytes {
			message = message[:chErrorExcerptBytes] + "…"
		}
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return nil, &ClickHouseError{
			Stage:   classifyFailure(resp.StatusCode, message),
			Status:  resp.StatusCode,
			Message: message,
		}
	}
	return parseJSONEachRow(body)
}

// classifyFailure 依据状态码与错误原文判定失败阶段。
func classifyFailure(status int, message string) string {
	if isReadonlySettingFailure(message) {
		return StageAuth
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return StageAuth
	}
	return StageQuery
}

// isReadonlySettingFailure 识别账号级固定 readonly 时拒绝平台请求设置的 ClickHouse 错误
// （Code 164：账号固定 readonly=2 拒绝 readonly=1；固定 readonly=1 拒绝 max_execution_time）。
func isReadonlySettingFailure(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "readonly") && strings.Contains(lower, "setting")
}

// parseJSONEachRow 逐行解析 JSONEachRow，忽略空行。
func parseJSONEachRow(body []byte) ([]Row, error) {
	rows := make([]Row, 0, 16)
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row Row
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, &ClickHouseError{Stage: StageQuery, Message: "解析 ClickHouse JSONEachRow 失败：" + err.Error()}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// asClickHouseError 提取 *ClickHouseError，非该类型时返回 nil。
func asClickHouseError(err error) *ClickHouseError {
	var chErr *ClickHouseError
	if errors.As(err, &chErr) {
		return chErr
	}
	return nil
}
