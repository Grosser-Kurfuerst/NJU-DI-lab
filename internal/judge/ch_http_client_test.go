package judge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newMockClickHouse 构造受控 ClickHouse 假服务并返回端点。
func newMockClickHouse(t *testing.T, handler http.HandlerFunc) (Endpoint, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("解析 mock 地址失败: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("解析 mock 端口失败: %v", err)
	}
	return Endpoint{Host: parsed.Hostname(), HTTPPort: port}, server
}

func testAuth() Auth {
	return Auth{Database: "di_lab", Username: "default", Password: "secret"}
}

func TestClickHouseClientSendsControlledRequest(t *testing.T) {
	var gotMethod, gotBody, gotQuery, gotUser, gotKey, gotDatabase, gotFormat, gotContentType string
	endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		gotQuery = r.URL.RawQuery
		gotUser = r.Header.Get("X-ClickHouse-User")
		gotKey = r.Header.Get("X-ClickHouse-Key")
		gotDatabase = r.Header.Get("X-ClickHouse-Database")
		gotFormat = r.URL.Query().Get("default_format")
		gotContentType = r.Header.Get("Content-Type")
		_, _ = io.WriteString(w, "{\"name\":\"pri_cust_contact_info\"}\n{\"name\":\"dm_v_tr_etc_mx\"}\n")
	})

	client := NewClickHouseClient()
	rows, err := client.Query(context.Background(), endpoint, testAuth(),
		"SELECT name FROM system.tables WHERE database = {db:String}", map[string]string{"db": "di_lab"})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("SQL 必须走 POST，实际 %s", gotMethod)
	}
	if gotBody != "SELECT name FROM system.tables WHERE database = {db:String}" {
		t.Fatalf("SQL 必须置于请求体，实际 %q", gotBody)
	}
	if !strings.HasPrefix(gotContentType, "text/plain") {
		t.Fatalf("SQL 请求体类型应为 text/plain，实际 %q", gotContentType)
	}
	query, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatalf("解析查询参数失败: %v", err)
	}
	want := map[string]string{
		"default_format":     "JSONEachRow",
		"readonly":           "1",
		"max_execution_time": "3",
		"max_result_rows":    "1000",
		"param_db":           "di_lab",
	}
	for key, value := range want {
		if query.Get(key) != value {
			t.Fatalf("查询参数 %s 应为 %q，实际 %q（完整 %q）", key, value, query.Get(key), gotQuery)
		}
	}
	if gotUser != "default" || gotKey != "secret" || gotDatabase != "di_lab" {
		t.Fatalf("认证头不正确: user=%q key=%q db=%q", gotUser, gotKey, gotDatabase)
	}
	if gotFormat != "JSONEachRow" {
		t.Fatalf("default_format 应为 JSONEachRow，实际 %q", gotFormat)
	}
	if len(rows) != 2 || rows[0]["name"] != "pri_cust_contact_info" {
		t.Fatalf("JSONEachRow 解析结果不正确: %+v", rows)
	}
}

func TestClickHouseClientClassifiesFailures(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantStage string
		contains  string
	}{
		{
			name:      "认证失败",
			status:    http.StatusForbidden,
			body:      "Code: 516. DB::Exception: default: Authentication failed: password is incorrect",
			wantStage: StageAuth,
			contains:  "Authentication failed",
		},
		{
			name:      "只读账号拒绝设置",
			status:    http.StatusInternalServerError,
			body:      "Code: 164. DB::Exception: Cannot modify 'readonly' setting in readonly mode",
			wantStage: StageAuth,
			contains:  "readonly",
		},
		{
			name:      "SQL 语法错误",
			status:    http.StatusInternalServerError,
			body:      "Code: 62. DB::Exception: Syntax error",
			wantStage: StageQuery,
			contains:  "Syntax error",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := NewClickHouseClient().Query(context.Background(), endpoint, testAuth(), "SELECT 1", nil)
			if err == nil {
				t.Fatal("应返回错误")
			}
			chErr := asClickHouseError(err)
			if chErr == nil {
				t.Fatalf("错误应为 *ClickHouseError，实际 %T", err)
			}
			if chErr.Stage != tc.wantStage {
				t.Fatalf("阶段应为 %s，实际 %s（%s）", tc.wantStage, chErr.Stage, chErr.Message)
			}
			if !strings.Contains(chErr.Message, tc.contains) {
				t.Fatalf("诊断应包含 %q，实际 %q", tc.contains, chErr.Message)
			}
		})
	}
}

func TestClickHouseClientRejectsRedirect(t *testing.T) {
	endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/steal", http.StatusFound)
	})
	_, err := NewClickHouseClient().Query(context.Background(), endpoint, testAuth(), "SELECT 1", nil)
	if err == nil {
		t.Fatal("3xx 跳转必须被拒绝")
	}
	if chErr := asClickHouseError(err); chErr == nil || chErr.Status != http.StatusFound {
		t.Fatalf("应上报 302 状态，实际 %+v", chErr)
	}
}

func TestClickHouseClientLimitsResponseBytes(t *testing.T) {
	endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
		chunk := strings.Repeat("x", 1<<20)
		for i := 0; i < 5; i++ {
			if _, err := io.WriteString(w, "{\"pad\":\""+chunk+"\"}\n"); err != nil {
				return
			}
		}
	})
	_, err := NewClickHouseClient().Query(context.Background(), endpoint, testAuth(), "SELECT 1", nil)
	if err == nil {
		t.Fatal("超过 4MB 响应必须被拒绝")
	}
	if !strings.Contains(err.Error(), "4MB") {
		t.Fatalf("应提示响应上限，实际 %q", err.Error())
	}
}

func TestClickHouseClientReportsConnectFailure(t *testing.T) {
	// 127.0.0.1:1 无监听，必然连接失败。
	endpoint := Endpoint{Host: "127.0.0.1", HTTPPort: 1}
	_, err := NewClickHouseClient().Query(context.Background(), endpoint, testAuth(), "SELECT 1", nil)
	if err == nil {
		t.Fatal("连接失败应返回错误")
	}
	chErr := asClickHouseError(err)
	if chErr == nil || chErr.Stage != StageConnect {
		t.Fatalf("应判定为 CONNECT 阶段，实际 %+v", chErr)
	}
}

func TestClickHouseClientPreservesContextErrors(t *testing.T) {
	t.Run("已取消返回 context.Canceled", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		defer cancel()
		_, err := NewClickHouseClient().Query(ctx, endpoint, testAuth(), "SELECT 1", nil)
		if err == nil {
			t.Fatal("取消后应返回错误")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("应保留 context.Canceled 错误链，实际 %v", err)
		}
	})

	t.Run("超时返回 context.DeadlineExceeded", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		_, err := NewClickHouseClient().Query(ctx, endpoint, testAuth(), "SELECT 1", nil)
		if err == nil {
			t.Fatal("超时应返回错误")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("应保留 context.DeadlineExceeded 错误链，实际 %v", err)
		}
		if chErr := asClickHouseError(err); chErr == nil || chErr.Stage != StageConnect {
			t.Fatalf("连接/读取阶段的超时应归为 CONNECT，实际 %+v", chErr)
		}
	})

	t.Run("取消时预检给出取消提示", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()
		defer cancel()
		result := NewPinger(NewClickHouseClient(), 3*time.Second).
			Ping(ctx, PingRequest{Endpoint: endpoint, Auth: testAuth()})
		if result.OK || !strings.Contains(result.Hint, "取消") {
			t.Fatalf("取消应给出取消提示，实际 %+v", result)
		}
	})
}

func TestClickHouseClientHonorsContextDeadline(t *testing.T) {
	endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := NewClickHouseClient().Query(ctx, endpoint, testAuth(), "SELECT sleep(3)", nil)
	if err == nil {
		t.Fatal("预算耗尽应返回错误")
	}
	if errors.Is(err, context.DeadlineExceeded) == false && !strings.Contains(err.Error(), "deadline") &&
		!strings.Contains(err.Error(), "context") {
		t.Fatalf("应体现上下文超时，实际 %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("必须由 ctx 预算打断，实际耗时 %s", time.Since(started))
	}
}

func TestPingerStagesAndCooldown(t *testing.T) {
	t.Run("无 experiment_id 只做到认证阶段", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "version()") {
				_, _ = io.WriteString(w, "{\"ver\":\"23.8.1.1\"}\n")
				return
			}
			t.Fatalf("未传 experiment_id 时不应查询表名，实际 SQL: %s", body)
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).
			Ping(context.Background(), PingRequest{Endpoint: endpoint, Auth: testAuth()})
		if !result.OK || result.Stage != StageAuth || result.Version != "23.8.1.1" {
			t.Fatalf("预检结果不正确: %+v", result)
		}
	})

	t.Run("版本响应无效时判定失败", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"空响应", ""},
			{"空对象", "{}\n"},
			{"null", "null\n"},
			{"缺少 ver 字段", "{\"uptime\":\"1\"}\n"},
			{"ver 为空串", "{\"ver\":\"  \"}\n"},
			{"ver 非字符串", "{\"ver\":123}\n"},
		}
		for _, tc := range cases {
			endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			})
			result := NewPinger(NewClickHouseClient(), 3*time.Second).
				Ping(context.Background(), PingRequest{Endpoint: endpoint, Auth: testAuth()})
			if result.OK || result.Stage != StageAuth {
				t.Fatalf("%s 应判定 AUTH 阶段失败，实际 %+v", tc.name, result)
			}
			if !strings.Contains(result.Message, "版本探测") {
				t.Fatalf("%s 应给出明确诊断，实际 %q", tc.name, result.Message)
			}
		}
	})

	t.Run("授权版本响应通过", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "{\"ver\":\"ClickHouse 23.8.1.1\"}\n")
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).
			Ping(context.Background(), PingRequest{Endpoint: endpoint, Auth: testAuth()})
		if !result.OK || result.Version != "ClickHouse 23.8.1.1" {
			t.Fatalf("合法版本应通过: %+v", result)
		}
	})

	t.Run("查表结果为空仍属合法业务结果", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "version()") {
				_, _ = io.WriteString(w, "{\"ver\":\"23.8.1.1\"}\n")
				return
			}
			// 表名查询返回空结果集：库中没有任何表。
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(context.Background(), PingRequest{
			Endpoint: endpoint, Auth: testAuth(),
			ExpectedTables: []string{"pri_cust_contact_info"},
		})
		if !result.OK || result.Stage != StageTables {
			t.Fatalf("空表结果应通过且停在 TABLES 阶段: %+v", result)
		}
		if result.MatchedCount != 0 || len(result.MissingTables) != 1 {
			t.Fatalf("空表结果应报告缺失表: %+v", result)
		}
	})

	t.Run("比对预期表名", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "version()") {
				_, _ = io.WriteString(w, "{\"ver\":\"23.8.1.1\"}\n")
				return
			}
			if r.URL.Query().Get("param_db") != "di_lab" {
				t.Fatalf("应参数化传递数据库名，实际 %q", r.URL.Query().Get("param_db"))
			}
			_, _ = io.WriteString(w, "{\"name\":\"pri_cust_contact_info\"}\n")
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(context.Background(), PingRequest{
			Endpoint: endpoint, Auth: testAuth(),
			ExpectedTables: []string{"pri_cust_contact_info", "dm_v_tr_etc_mx"},
		})
		if !result.OK || result.Stage != StageTables {
			t.Fatalf("预检结果不正确: %+v", result)
		}
		if result.MatchedCount != 1 || result.TotalExpected != 2 {
			t.Fatalf("命中数量不正确: %+v", result)
		}
		if len(result.MissingTables) != 1 || result.MissingTables[0] != "dm_v_tr_etc_mx" {
			t.Fatalf("缺失表名不正确: %+v", result.MissingTables)
		}
	})

	t.Run("连接失败提示容器排查", func(t *testing.T) {
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(context.Background(), PingRequest{
			Endpoint: Endpoint{Host: "127.0.0.1", HTTPPort: 1}, Auth: testAuth(),
		})
		if result.OK || result.Stage != StageConnect || !strings.Contains(result.Hint, "listen_host") {
			t.Fatalf("连接失败诊断不正确: %+v", result)
		}
	})

	t.Run("账号固定 readonly=2 提示改用仅授 SELECT 的专用账号", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "Code: 164. DB::Exception: Cannot modify 'readonly' setting in readonly mode")
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(context.Background(), PingRequest{
			Endpoint: endpoint, Auth: testAuth(),
		})
		if result.OK || result.Stage != StageAuth {
			t.Fatalf("应停留 AUTH 阶段: %+v", result)
		}
		if !strings.Contains(result.Hint, "专用评测账号") || !strings.Contains(result.Hint, "未固定 readonly") {
			t.Fatalf("提示应引导使用未固定 readonly 的专用账号，实际 %q", result.Hint)
		}
		if strings.Contains(result.Hint, "设为 2") || strings.Contains(result.Hint, "default 账号") {
			t.Fatalf("提示不得再建议 readonly=2 或 default 账号，实际 %q", result.Hint)
		}
	})

	t.Run("账号固定 readonly=1 拒绝设置 max_execution_time", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "Code: 164. DB::Exception: Cannot modify 'max_execution_time' setting in readonly mode")
		})
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(context.Background(), PingRequest{
			Endpoint: endpoint, Auth: testAuth(),
		})
		if result.OK || result.Stage != StageAuth {
			t.Fatalf("应停留 AUTH 阶段: %+v", result)
		}
		if !strings.Contains(result.Hint, "仅授予所需 SELECT 权限") {
			t.Fatalf("提示应引导使用最小 SELECT 权限的专用账号，实际 %q", result.Hint)
		}
	})

	t.Run("预算耗尽给出预算提示", func(t *testing.T) {
		endpoint, _ := newMockClickHouse(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		result := NewPinger(NewClickHouseClient(), 3*time.Second).Ping(ctx, PingRequest{
			Endpoint: endpoint, Auth: testAuth(),
		})
		if result.OK || result.Stage != StageConnect {
			t.Fatalf("预算耗尽应判定为连接阶段失败: %+v", result)
		}
		if !strings.Contains(result.Hint, "3 秒预算") {
			t.Fatalf("应提示预算耗尽，实际 %q", result.Hint)
		}
		if strings.Contains(result.Hint, "listen_host") {
			t.Fatalf("预算耗尽不应提示排查 listen_host，实际 %q", result.Hint)
		}
	})

	t.Run("同组 3s 冷却", func(t *testing.T) {
		pinger := NewPinger(NewClickHouseClient(), 3*time.Second)
		if !pinger.Allow(7) {
			t.Fatal("首次请求应放行")
		}
		if pinger.Allow(7) {
			t.Fatal("冷却期内同组请求应被拒绝")
		}
		if !pinger.Allow(8) {
			t.Fatal("不同小组互不影响")
		}
	})
}

func TestCompareTableNames(t *testing.T) {
	matched, missing := compareTableNames(
		[]string{"a", "b", "c"},
		[]Row{{"name": "c"}, {"name": "a"}, {"name": "other"}},
	)
	if matched != 2 || fmt.Sprint(missing) != "[b]" {
		t.Fatalf("表名比对结果不正确: matched=%d missing=%v", matched, missing)
	}
}
