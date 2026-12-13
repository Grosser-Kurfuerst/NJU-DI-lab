package judge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// mapFileStore 是内存文件源，实现 FileStore。
type mapFileStore map[string][]byte

// OpenRead 打开内存文件。
func (m mapFileStore) OpenRead(path string) (io.ReadCloser, error) {
	body, ok := m[path]
	if !ok {
		return nil, fmt.Errorf("文件不存在: %s", path)
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

// tableSlot 构造一个单表离线槽位。
func tableSlot(table string, columns ...OfflineColumn) OfflineSlot {
	return OfflineSlot{
		SlotKey: table, Filename: table + ".csv", TableName: table,
		Required: true, MaxRows: 100, Columns: columns,
	}
}

// eqRule 构造 eq 断言规则。
func eqRule(id, sql string, column string, expected any) CheckRule {
	return CheckRule{CheckID: id, Title: id, Score: 10, SQL: sql,
		Assertion: Assertion{Op: OpEq, Column: column, Expected: expected}}
}

// TestOfflineCsvImportsBOMNullableAndNumeric 验证 BOM 剥离、空串转 NULL 与数值解析。
func TestOfflineCsvImportsBOMNullableAndNumeric(t *testing.T) {
	slot := tableSlot("tables_summary",
		OfflineColumn{Name: "name", Type: "TEXT", Required: true},
		OfflineColumn{Name: "qty", Type: "INTEGER"},
		OfflineColumn{Name: "price", Type: "REAL"},
	)
	content := "\ufeffname,qty,price\na,5,1.5\nb,,\n"
	files := mapFileStore{"csv_tables_summary.csv": []byte(content)}
	paths := map[string]string{"tables_summary": "csv_tables_summary.csv"}

	rules := []CheckRule{
		eqRule("row_count", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(2)),
		eqRule("revenue", "SELECT price AS p FROM tables_summary WHERE name = 'a'", "p", 1.5),
		{CheckID: "null_cell", Title: "NULL 语义", Score: 10,
			SQL: "SELECT name, qty FROM tables_summary",
			Assertion: Assertion{Op: OpSetEquals, Columns: []string{"name", "qty"},
				ExpectedRows: [][]any{{"a", float64(5)}, {"b", nil}}}},
	}
	items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules, files, paths)
	if err != nil {
		t.Fatalf("离线评测失败: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("应有 3 条明细，实际 %d", len(items))
	}
	for _, item := range items {
		if item.Status != StatusPass || item.Awarded != 10 {
			t.Fatalf("检查项 %s 应通过: %+v", item.CheckID, item)
		}
	}
}

// TestOfflineCsvStructuralFailuresStayLocal 验证槽位结构错误只影响引用该表的检查项。
func TestOfflineCsvStructuralFailuresStayLocal(t *testing.T) {
	slot := tableSlot("tables_summary",
		OfflineColumn{Name: "name", Type: "TEXT", Required: true},
		OfflineColumn{Name: "qty", Type: "INTEGER", Required: true},
	)
	rules := []CheckRule{
		eqRule("from_slot", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(1)),
		eqRule("independent", "SELECT 1 AS cnt", "cnt", float64(1)),
	}

	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"缺必选列", "name\na\n", "缺少必选列 qty"},
		{"非法整数", "name,qty\na,5\nb,x\n", "第 3 行第 2 列（qty）需要整数"},
		{"超行数上限", "name,qty\n" + strings.Repeat("a,1\n", 101), "超过 100 行上限"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := mapFileStore{"csv_tables_summary.csv": []byte(tc.content)}
			items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules,
				files, map[string]string{"tables_summary": "csv_tables_summary.csv"})
			if err != nil {
				t.Fatalf("结构错误不应升级为系统故障: %v", err)
			}
			if items[0].Status != StatusFail || !strings.Contains(items[0].Message, tc.want) {
				t.Fatalf("引用该表的检查项应失败并给出诊断，实际 %+v", items[0])
			}
			if items[1].Status != StatusPass {
				t.Fatalf("不引用该表的检查项必须继续执行，实际 %+v", items[1])
			}
		})
	}
}

// TestOfflineCsvMissingRequiredSlot 验证缺必传槽位时引用该表检查项失败。
func TestOfflineCsvMissingRequiredSlot(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	rules := []CheckRule{eqRule("from_slot", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(0))}
	items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules, mapFileStore{}, map[string]string{})
	if err != nil {
		t.Fatalf("缺槽位不应升级为系统故障: %v", err)
	}
	if items[0].Status != StatusFail || !strings.Contains(items[0].Message, "缺少必传离线 CSV") {
		t.Fatalf("缺必传槽位应失败并给出诊断，实际 %+v", items[0])
	}
}

// TestOfflineCsvMissingFileIsSystemError 验证 CSV 文件丢失属系统故障而非学生零分。
func TestOfflineCsvMissingFileIsSystemError(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	rules := []CheckRule{eqRule("r", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(1))}
	_, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules,
		mapFileStore{}, map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err == nil || errors.Is(err, ErrTaskTimeout) {
		t.Fatalf("文件读取失败应返回系统级错误，实际 %v", err)
	}
}

// failingReader 在读取时返回底层 I/O 错误，用于区分格式错误与读取故障。
type failingReader struct{ err error }

// Read 直接返回底层错误。
func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// headerOKThenFailReader 先读到合法表头，随后返回底层错误。
type headerOKThenFailReader struct {
	header []byte
	err    error
}

// Read 先吐出表头（正确处理短读），再返回底层 I/O 错误。
func (r *headerOKThenFailReader) Read(p []byte) (int, error) {
	if len(r.header) > 0 {
		n := copy(p, r.header)
		r.header = r.header[n:]
		return n, nil
	}
	return 0, r.err
}

// failingReadStore 返回固定底层读取错误的文件源。
type failingReadStore struct{ err error }

// OpenRead 始终返回会报错的读取器。
func (s failingReadStore) OpenRead(string) (io.ReadCloser, error) {
	return io.NopCloser(failingReader{err: s.err}), nil
}

// TestOfflineCsvReadErrorIsSystemError 验证底层 I/O 故障升级为系统故障，不当成学生零分。
func TestOfflineCsvReadErrorIsSystemError(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	rules := []CheckRule{eqRule("r", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(1))}
	ioErr := errors.New("read /data/files/submissions/1/1/1/csv_tables_summary.csv: input/output error")
	_, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules,
		failingReadStore{err: ioErr}, map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err == nil || errors.Is(err, ErrTaskTimeout) {
		t.Fatalf("底层 I/O 故障应返回系统级错误，实际 %v", err)
	}
	if strings.Contains(err.Error(), "input/output error") || strings.Contains(err.Error(), "/data/files") {
		t.Fatalf("学生可见文案不得包含底层错误或服务器路径：%q", err)
	}
}

// TestOfflineCsvDataRowReadErrorIsSystemError 验证数据行阶段的底层 I/O 故障同样升级为系统故障。
func TestOfflineCsvDataRowReadErrorIsSystemError(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	rules := []CheckRule{eqRule("r", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(1))}
	reader := &headerOKThenFailReader{
		header: []byte("name\n"), err: errors.New("read csv_tables_summary.csv: input/output error"),
	}
	store := readerStore{reader: reader}
	_, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules, store,
		map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err == nil || errors.Is(err, ErrTaskTimeout) {
		t.Fatalf("数据行读失败应返回系统级错误，实际 %v", err)
	}
	if strings.Contains(err.Error(), "input/output error") {
		t.Fatalf("学生可见文案不得包含底层错误：%q", err)
	}
}

// readerStore 返回固定 reader 的文件源。
type readerStore struct{ reader io.Reader }

// OpenRead 返回该 reader 的只读句柄。
func (s readerStore) OpenRead(string) (io.ReadCloser, error) {
	return io.NopCloser(s.reader), nil
}

// TestOfflineCsvFormatErrorStaysStudentData 验证 CSV 格式错误仍按学生数据问题处理。
func TestOfflineCsvFormatErrorStaysStudentData(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	rules := []CheckRule{
		eqRule("r", "SELECT COUNT(*) AS cnt FROM tables_summary", "cnt", float64(1)),
		eqRule("independent", "SELECT 1 AS cnt", "cnt", float64(1)),
	}
	// 引号未闭合属于 csv.ParseError。
	files := mapFileStore{"csv_tables_summary.csv": []byte("name\n\"unclosed\n")}
	items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules, files,
		map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err != nil {
		t.Fatalf("格式错误不应升级为系统故障: %v", err)
	}
	if items[0].Status != StatusFail || !strings.Contains(items[0].Message, "解析失败") {
		t.Fatalf("引用该表的检查项应失败并给出解析诊断，实际 %+v", items[0])
	}
	if items[1].Status != StatusPass {
		t.Fatalf("不引用该表的检查项必须继续执行，实际 %+v", items[1])
	}
}

// TestOfflineCsvTableNameOverlapStaysLocal 验证表名重叠（orders/orders_summary）互不误判。
func TestOfflineCsvTableNameOverlapStaysLocal(t *testing.T) {
	slots := []OfflineSlot{
		{SlotKey: "orders", Filename: "orders.csv", TableName: "orders", Required: true, MaxRows: 10,
			Columns: []OfflineColumn{{Name: "id", Type: "TEXT", Required: true}}},
		{SlotKey: "orders_summary", Filename: "orders_summary.csv", TableName: "orders_summary",
			Required: true, MaxRows: 10,
			Columns: []OfflineColumn{{Name: "total", Type: "INTEGER", Required: true}}},
	}
	// orders 缺必选列 id（导入失败），orders_summary 正常。
	files := mapFileStore{
		"orders.csv":         []byte("wrong\nx\n"),
		"orders_summary.csv": []byte("total\n7\n"),
	}
	rules := []CheckRule{
		eqRule("orders_rule", "SELECT COUNT(*) AS cnt FROM orders", "cnt", float64(1)),
		eqRule("summary_rule", "SELECT total AS cnt FROM orders_summary", "cnt", float64(7)),
	}
	items, err := EvaluateOfflineCSV(context.Background(), slots, rules, files,
		map[string]string{"orders": "orders.csv", "orders_summary": "orders_summary.csv"})
	if err != nil {
		t.Fatalf("学生数据问题不应升级为系统故障: %v", err)
	}
	if items[0].Status != StatusFail || !strings.Contains(items[0].Message, "缺少必选列") {
		t.Fatalf("orders 应因缺列失败并给出诊断，实际 %+v", items[0])
	}
	if items[1].Status != StatusPass {
		t.Fatalf("orders_summary 不应被 orders 的失败牵连，实际 %+v", items[1])
	}
}

// TestOfflineCsvAcceptsQuotedBOMHeaderAndCaseInsensitiveRefs 验证 BOM+引号表头与大小写引用。
func TestOfflineCsvAcceptsQuotedBOMHeaderAndCaseInsensitiveRefs(t *testing.T) {
	slot := tableSlot("tables_summary",
		OfflineColumn{Name: "table_name", Type: "TEXT", Required: true},
		OfflineColumn{Name: "row_count", Type: "INTEGER", Required: true})
	content := "\ufeff\"table_name\",\"row_count\"\n\"pri\",\"5\"\n"
	files := mapFileStore{"csv_tables_summary.csv": []byte(content)}
	rules := []CheckRule{
		eqRule("rows", "SELECT row_count AS cnt FROM TABLES_SUMMARY WHERE TABLE_NAME = 'pri'",
			"cnt", float64(5)),
	}
	items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules, files,
		map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err != nil {
		t.Fatalf("离线评测失败: %v", err)
	}
	if items[0].Status != StatusPass {
		t.Fatalf("BOM 与引号表头应正确解析、表名大小写引用应可用，实际 %+v", items[0])
	}
}

// TestOfflineCsvSyntaxErrorIsSystemError 验证管理员 SQL 语法错误升级为系统故障。
func TestOfflineCsvSyntaxErrorIsSystemError(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	files := mapFileStore{"csv_tables_summary.csv": []byte("name\na\n")}
	rules := []CheckRule{eqRule("bad", "SELEC name FROM tables_summary", "name", "a")}
	_, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, rules,
		files, map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err == nil || errors.Is(err, ErrTaskTimeout) {
		t.Fatalf("规则 SQL 语法错误应返回系统级错误，实际 %v", err)
	}
	if strings.Contains(err.Error(), "SELEC") {
		t.Fatalf("系统级诊断不得泄露规则 SQL：%v", err)
	}
}

// TestOfflineCsvRespectsTaskCancellation 验证整体预算耗尽返回 ErrTaskTimeout。
func TestOfflineCsvRespectsTaskCancellation(t *testing.T) {
	slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
	files := mapFileStore{"csv_tables_summary.csv": []byte("name\na\n")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := EvaluateOfflineCSV(ctx, []OfflineSlot{slot},
		[]CheckRule{eqRule("r", "SELECT 1 AS cnt", "cnt", float64(1))},
		files, map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if !errors.Is(err, ErrTaskTimeout) {
		t.Fatalf("整体取消应返回 ErrTaskTimeout，实际 %v", err)
	}
}

// fakeCH 是按 SQL 定制响应的 ClickHouse 替身。
type fakeCH struct {
	server  *httptest.Server
	mu      sync.Mutex
	queries []string
	params  []url.Values
	respond func(sql string) (int, string)
}

// newFakeCH 启动替身并返回受控端点。
func newFakeCH(t *testing.T, respond func(sql string) (int, string)) (*fakeCH, Endpoint) {
	t.Helper()
	fake := &fakeCH{respond: respond}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sqlText := string(body)
		fake.mu.Lock()
		fake.queries = append(fake.queries, sqlText)
		fake.params = append(fake.params, r.URL.Query())
		respond := fake.respond
		fake.mu.Unlock()
		status, out := respond(sqlText)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(out))
	}))
	t.Cleanup(fake.server.Close)
	parsed, err := url.Parse(fake.server.URL)
	if err != nil {
		t.Fatalf("解析替身地址失败: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("解析替身端口失败: %v", err)
	}
	return fake, Endpoint{Host: parsed.Hostname(), HTTPPort: port}
}

// TestClickHouseProbeClassifiesResults 验证在线策略的通过/失败/系统级分类。
func TestClickHouseProbeClassifiesResults(t *testing.T) {
	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		switch {
		case strings.Contains(sql, "SELECT 1 AS ok"):
			return http.StatusOK, `{"ok":1}`
		case strings.Contains(sql, "good"):
			return http.StatusOK, `{"cnt":"10"}`
		case strings.Contains(sql, "unknown"):
			return http.StatusOK, `{"cnt":"3"}`
		default:
			return http.StatusOK, `{"cnt":"0"}`
		}
	})
	probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint,
		Auth: Auth{Database: "di_lab", Username: "default"}}
	rules := []CheckRule{
		eqRule("good", "SELECT count() AS cnt FROM good", "cnt", float64(10)),
		eqRule("partial", "SELECT count() AS cnt FROM data", "cnt", float64(10)),
		eqRule("unknown", "SELECT count() AS cnt FROM unknown", "cnt", float64(10)),
	}
	items, err := probe.Evaluate(context.Background(), rules)
	if err != nil {
		t.Fatalf("在线评测不应系统级失败: %v", err)
	}
	if items[0].Status != StatusPass || items[0].Awarded != 10 {
		t.Fatalf("ClickHouse 字符串数值应按数值比较通过，实际 %+v", items[0])
	}
	if items[1].Status != StatusFail || items[2].Status != StatusFail {
		t.Fatalf("断言不符应判失败，实际 %+v %+v", items[1], items[2])
	}
}

// TestStudentQueryFailureDoesNotLeakSQL 验证学生侧 SQL 失败诊断不回显规则 SQL。
func TestStudentQueryFailureDoesNotLeakSQL(t *testing.T) {
	rules := []CheckRule{eqRule("missing", "SELECT rows FROM system_parts_secret WHERE db = 1", "rows", float64(1))}

	t.Run("ClickHouse", func(t *testing.T) {
		_, endpoint := newFakeCH(t, func(sql string) (int, string) {
			if strings.Contains(sql, "SELECT 1 AS ok") {
				return http.StatusOK, `{"ok":1}`
			}
			return http.StatusInternalServerError,
				"Code: 60. DB::Exception: Unknown table expression identifier 'system_parts_secret' in scope SELECT rows FROM system_parts_secret WHERE db = 1"
		})
		probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
		items, err := probe.Evaluate(context.Background(), rules)
		if err != nil {
			t.Fatalf("学生侧缺表不应升级为系统故障: %v", err)
		}
		if items[0].Status != StatusFail {
			t.Fatalf("缺表应判该项失败，实际 %+v", items[0])
		}
		if strings.Contains(items[0].Message, "system_parts_secret") || strings.Contains(items[0].Message, "SELECT") {
			t.Fatalf("诊断泄露了规则 SQL：%q", items[0].Message)
		}
		if !strings.Contains(items[0].Message, "60") || !strings.Contains(items[0].Message, "表不存在") {
			t.Fatalf("诊断应包含错误码与排查提示，实际 %q", items[0].Message)
		}
	})

	t.Run("SQLite", func(t *testing.T) {
		slot := tableSlot("tables_summary", OfflineColumn{Name: "name", Type: "TEXT", Required: true})
		badRules := []CheckRule{eqRule("missing", "SELECT secret_col FROM tables_summary", "secret_col", "a")}
		items, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, badRules,
			mapFileStore{"csv_tables_summary.csv": []byte("name\na\n")},
			map[string]string{"tables_summary": "csv_tables_summary.csv"})
		if err != nil {
			t.Fatalf("学生侧缺列不应升级为系统故障: %v", err)
		}
		if items[0].Status != StatusFail {
			t.Fatalf("缺列应判该项失败，实际 %+v", items[0])
		}
		if strings.Contains(items[0].Message, "secret_col") {
			t.Fatalf("诊断泄露了规则列名：%q", items[0].Message)
		}
	})
}

// TestClickHouseProbeBindsDatabaseParam 验证内置模板 {db:String} 通过 param_db 绑定数据库名。
func TestClickHouseProbeBindsDatabaseParam(t *testing.T) {
	fake, endpoint := newFakeCH(t, func(sql string) (int, string) {
		return http.StatusOK, `{"cnt":"10"}`
	})
	probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint,
		Auth: Auth{Database: "di_lab", Username: "default", Password: "secret"}}
	rule := eqRule("by_db", "SELECT count() AS cnt FROM system.parts WHERE database = {db:String}", "cnt", float64(10))
	if _, err := probe.Evaluate(context.Background(), []CheckRule{rule}); err != nil {
		t.Fatalf("评测失败: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.params) < 2 {
		t.Fatalf("探活与规则各应发起一次请求，实际 %d", len(fake.params))
	}
	ruleParams := fake.params[1]
	if got := ruleParams.Get("param_db"); got != "di_lab" {
		t.Fatalf("规则 SQL 必须绑定 param_db=di_lab，实际 %q（全部参数 %v）", got, ruleParams)
	}
	for _, key := range []string{"readonly", "max_execution_time", "max_result_rows", "default_format"} {
		if ruleParams.Get(key) == "" {
			t.Fatalf("请求必须携带 %s 参数，实际 %v", key, ruleParams)
		}
	}
	if ruleParams.Get("readonly") != "1" {
		t.Fatalf("必须强制 readonly=1，实际 %q", ruleParams.Get("readonly"))
	}
}

// TestClickHouseProbeServerTimeoutIsTimeout 验证服务端 Code 159 映射为 TIMEOUT 并继续后续项。
func TestClickHouseProbeServerTimeoutIsTimeout(t *testing.T) {
	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		if strings.Contains(sql, "SELECT 1 AS ok") {
			return http.StatusOK, `{"ok":1}`
		}
		if strings.Contains(sql, "slow_query") {
			return http.StatusInternalServerError,
				"Code: 159. DB::Exception: Timeout exceeded: elapsed 3.0 seconds, max: 3."
		}
		return http.StatusOK, `{"cnt":"10"}`
	})
	probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
	items, err := probe.Evaluate(context.Background(), []CheckRule{
		eqRule("slow", "SELECT count() AS cnt FROM slow_query", "cnt", float64(10)),
		eqRule("fast", "SELECT count() AS cnt FROM fast_query", "cnt", float64(10)),
	})
	if err != nil {
		t.Fatalf("单条服务端超时不应升级为系统故障: %v", err)
	}
	if items[0].Status != StatusTimeout || items[0].Awarded != 0 {
		t.Fatalf("Code 159 应记 TIMEOUT 且 0 分，实际 %+v", items[0])
	}
	if items[1].Status != StatusPass {
		t.Fatalf("超时后其余检查项应继续执行，实际 %+v", items[1])
	}
}

// TestClickHouseProbeSystemErrors 验证连接失败与规则语法错误升级为系统故障。
func TestClickHouseProbeSystemErrors(t *testing.T) {
	t.Run("探活失败", func(t *testing.T) {
		_, endpoint := newFakeCH(t, func(string) (int, string) {
			return http.StatusInternalServerError, "Connection refused"
		})
		probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
		if _, err := probe.Evaluate(context.Background(), nil); err == nil {
			t.Fatal("探活失败应返回系统级错误")
		}
	})

	t.Run("规则语法错误", func(t *testing.T) {
		_, endpoint := newFakeCH(t, func(sql string) (int, string) {
			if strings.Contains(sql, "SELECT 1 AS ok") {
				return http.StatusOK, `{"ok":1}`
			}
			return http.StatusInternalServerError, "Code: 62. DB::Exception: Syntax error: failed at position 1"
		})
		probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
		_, err := probe.Evaluate(context.Background(), []CheckRule{eqRule("bad", "SELEC 1", "cnt", float64(1))})
		if err == nil {
			t.Fatal("管理员规则 SQL 语法错误应返回系统级错误")
		}
		if strings.Contains(err.Error(), "SELEC") {
			t.Fatalf("系统级诊断不得泄露规则 SQL：%v", err)
		}
	})
}

// TestClickHouseProbeSingleRuleTimeout 验证单条 SQL 超时只影响该项并继续。
func TestClickHouseProbeSingleRuleTimeout(t *testing.T) {
	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		if strings.Contains(sql, "slow") {
			time.Sleep(PerSQLBudget + 300*time.Millisecond)
			return http.StatusOK, `{"cnt":"1"}`
		}
		if strings.Contains(sql, "SELECT 1 AS ok") {
			return http.StatusOK, `{"ok":1}`
		}
		return http.StatusOK, `{"cnt":"10"}`
	})
	probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
	items, err := probe.Evaluate(context.Background(), []CheckRule{
		eqRule("slow", "SELECT slow", "cnt", float64(1)),
		eqRule("fast", "SELECT count() AS cnt FROM parts", "cnt", float64(10)),
	})
	if err != nil {
		t.Fatalf("单条超时不应升级为系统故障: %v", err)
	}
	if items[0].Status != StatusTimeout || items[0].Awarded != 0 {
		t.Fatalf("超时项应记 TIMEOUT 且 0 分，实际 %+v", items[0])
	}
	if items[1].Status != StatusPass {
		t.Fatalf("超时后其余检查项应继续执行，实际 %+v", items[1])
	}
}

// TestDualModeScoresAreIdentical 验证同构规则在在线与离线两种模式下得分完全一致。
func TestDualModeScoresAreIdentical(t *testing.T) {
	// 离线：10 张表，2 张空表；在线：ClickHouse 返回同样的 10/2。
	var csv strings.Builder
	csv.WriteString("table_name,row_count\n")
	for i := 0; i < 10; i++ {
		rows := 5
		if i >= 8 {
			rows = 0
		}
		fmt.Fprintf(&csv, "t%d,%d\n", i, rows)
	}
	slot := tableSlot("tables_summary",
		OfflineColumn{Name: "table_name", Type: "TEXT", Required: true},
		OfflineColumn{Name: "row_count", Type: "INTEGER", Required: true})
	offlineRules := []CheckRule{
		eqRule("tables_total", "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary", "cnt", float64(10)),
		eqRule("tables_nonempty", "SELECT COUNT(*) AS cnt FROM tables_summary WHERE row_count > 0", "cnt", float64(8)),
	}
	offlineItems, err := EvaluateOfflineCSV(context.Background(), []OfflineSlot{slot}, offlineRules,
		mapFileStore{"csv_tables_summary.csv": []byte(csv.String())},
		map[string]string{"tables_summary": "csv_tables_summary.csv"})
	if err != nil {
		t.Fatalf("离线评测失败: %v", err)
	}

	_, endpoint := newFakeCH(t, func(sql string) (int, string) {
		if strings.Contains(sql, "SELECT 1 AS ok") {
			return http.StatusOK, `{"ok":1}`
		}
		if strings.Contains(sql, "sum(rows) > 0") {
			return http.StatusOK, `{"cnt":"8"}`
		}
		return http.StatusOK, `{"cnt":"10"}`
	})
	onlineRules := []CheckRule{
		eqRule("tables_total", "SELECT count() AS cnt FROM tables", "cnt", float64(10)),
		eqRule("tables_nonempty", "SELECT count() AS cnt FROM parts WHERE sum(rows) > 0", "cnt", float64(8)),
	}
	probe := &ClickHouseProbe{Client: NewClickHouseClient(), Endpoint: endpoint, Auth: Auth{Username: "default"}}
	onlineItems, err := probe.Evaluate(context.Background(), onlineRules)
	if err != nil {
		t.Fatalf("在线评测失败: %v", err)
	}

	if len(offlineItems) != len(onlineItems) {
		t.Fatalf("双模检查项数量应一致: %d vs %d", len(offlineItems), len(onlineItems))
	}
	for i := range offlineItems {
		if offlineItems[i].CheckID != onlineItems[i].CheckID ||
			offlineItems[i].Status != onlineItems[i].Status ||
			offlineItems[i].Awarded != onlineItems[i].Awarded {
			t.Fatalf("双模结果必须一致：离线 %+v 在线 %+v", offlineItems[i], onlineItems[i])
		}
	}
}
