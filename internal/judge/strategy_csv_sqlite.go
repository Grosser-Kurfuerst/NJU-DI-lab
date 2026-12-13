package judge

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// studentDataError 标记学生数据问题（CSV 格式/类型/缺列/超行数）：
// 只让受影响的检查项失败，不影响其余检查项，也不升级为系统故障。
type studentDataError struct{ message string }

// Error 实现 error 接口。
func (e *studentDataError) Error() string { return e.message }

// dataErrorf 构造学生数据问题。
func dataErrorf(format string, args ...any) error {
	return &studentDataError{message: fmt.Sprintf(format, args...)}
}

// asStudentDataError 判断错误是否为学生数据问题。
func asStudentDataError(err error) (*studentDataError, bool) {
	var dataErr *studentDataError
	ok := errors.As(err, &dataErr)
	return dataErr, ok
}

// sqliteMissingTablePattern 匹配 SQLite 的缺表报错。
var sqliteMissingTablePattern = regexp.MustCompile(`no such table: ([^\s]+)`)

// EvaluateOfflineCSV 在每任务独立的内存 SQLite 中导入 CSV，再逐条求值断言。
// 学生数据问题（缺列/超行数/类型不符）只让引用缺失表的检查项失败，其余检查项继续执行；
// 文件丢失、SQLite 基础设施故障与管理员 SQL 语法错误升级为系统级故障。
func EvaluateOfflineCSV(ctx context.Context, slots []OfflineSlot, rules []CheckRule,
	files FileStore, paths map[string]string) ([]CheckResultItem, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("初始化内存 SQLite 失败：%w", err)
	}
	// 单连接既保证 :memory: 库在同一连接内可见，也便于逐条释放。
	db.SetMaxOpenConns(1)
	defer db.Close()

	// failures 记录无法导入的槽位原因；查询失败时按 SQLite 报出的缺表名回填诊断。
	failures := make(map[string]string, len(slots))
	for i := range slots {
		slot := &slots[i]
		relPath, ok := paths[slot.SlotKey]
		if !ok {
			if slot.Required {
				failures[strings.ToLower(slot.TableName)] = fmt.Sprintf("缺少必传离线 CSV（%s）", slot.SlotKey)
			}
			continue
		}
		if err := importSlot(ctx, db, slot, files, relPath); err != nil {
			if ctx.Err() != nil {
				return nil, ErrTaskTimeout
			}
			dataErr, isData := asStudentDataError(err)
			if !isData {
				// 文件丢失、读取失败、建表/导入事务失败都属基础设施故障：
				// 详细原因只写服务端日志，学生侧只看到安全文案。
				slog.Error("离线 CSV 处理失败", "slot_key", slot.SlotKey, "error", err)
				return nil, fmt.Errorf("离线 CSV（%s）处理失败，请联系管理员", slot.SlotKey)
			}
			failures[strings.ToLower(slot.TableName)] =
				fmt.Sprintf("离线 CSV（%s）导入失败：%v", slot.SlotKey, dataErr)
		}
	}

	items := make([]CheckResultItem, 0, len(rules))
	for i := range rules {
		rule := &rules[i]
		item := CheckResultItem{CheckID: rule.CheckID, Title: rule.Title, Score: rule.Score}
		rows, err := queryRows(ctx, db, rule.SQL)
		if err != nil {
			if ctx.Err() != nil {
				return items, ErrTaskTimeout
			}
			if errors.Is(err, context.DeadlineExceeded) {
				item.Status = StatusTimeout
				item.Message = "单条 SQL 超过 3s 预算"
				items = append(items, item)
				continue
			}
			if isSQLiteSyntaxError(err) {
				// 诊断只暴露检查项 ID，不回显规则 SQL 原文。
				return items, fmt.Errorf("检查项 %s 的 SQL 无法执行：SQL 语法错误", rule.CheckID)
			}
			item.Status = StatusFail
			item.Message = offlineQueryFailure(err, failures)
			items = append(items, item)
			continue
		}
		res := EvaluateAssertion(rule.Assertion, rows)
		if !res.Passed {
			item.Status = StatusFail
			item.Message = res.Message
			items = append(items, item)
			continue
		}
		item.Status = StatusPass
		item.Awarded = rule.Score
		items = append(items, item)
	}
	return items, nil
}

// offlineQueryFailure 用 SQLite 的实际执行结果定位问题槽位，不做规则 SQL 文本推断。
func offlineQueryFailure(err error, failures map[string]string) string {
	if matched := sqliteMissingTablePattern.FindStringSubmatch(err.Error()); matched != nil {
		table := strings.ToLower(matched[1])
		if dot := strings.LastIndex(table, "."); dot >= 0 {
			table = table[dot+1:]
		}
		if reason, ok := failures[table]; ok {
			return reason
		}
		return "查询失败：引用的离线表不存在，请确认离线 CSV 槽位是否齐全"
	}
	return "查询失败：离线 CSV 的表头与规则要求的表/列不一致"
}

// importSlot 在同一事务内建表并参数化导入 CSV，提交后才允许查询。
// 任一行失败都会回滚，绝不残留空表。
func importSlot(ctx context.Context, db *sql.DB, slot *OfflineSlot, files FileStore, relPath string) error {
	rc, err := files.OpenRead(relPath)
	if err != nil {
		return err
	}
	defer rc.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	ddl := "CREATE TABLE " + slot.TableName + " (" + columnDefinitions(slot.Columns) + ")"
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("建表失败：%w", err)
	}
	stmt, err := tx.PrepareContext(ctx, insertStatement(slot))
	if err != nil {
		return err
	}
	defer stmt.Close()

	reader := csv.NewReader(stripBOM(rc))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return dataErrorf("文件为空")
		}
		if parseErr := asCSVParseError(err); parseErr != nil {
			return dataErrorf("第 1 行解析失败：%v", parseErr)
		}
		// 底层读取故障（磁盘/文件句柄异常）交回调用方按系统故障处理。
		return err
	}
	index := make(map[string]int, len(header))
	for i, name := range header {
		trimmed := strings.TrimSpace(name)
		if _, dup := index[trimmed]; !dup {
			index[trimmed] = i
		}
	}
	for _, column := range slot.Columns {
		if _, ok := index[column.Name]; column.Required && !ok {
			return dataErrorf("缺少必选列 %s", column.Name)
		}
	}

	values := make([]any, len(slot.Columns))
	rowNo := 0
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if parseErr := asCSVParseError(err); parseErr != nil {
				return dataErrorf("第 %d 行解析失败：%v", rowNo+2, parseErr)
			}
			// 底层读取故障交回调用方按系统故障处理，绝不覆盖学生已有成绩。
			return err
		}
		rowNo++
		if rowNo > slot.MaxRows {
			return dataErrorf("超过 %d 行上限", slot.MaxRows)
		}
		for i := range slot.Columns {
			column := &slot.Columns[i]
			var raw string
			if at, ok := index[column.Name]; ok && at < len(record) {
				raw = record[at]
			}
			value, err := convertCell(raw, column.Type)
			if err != nil {
				return dataErrorf("第 %d 行第 %d 列（%s）%v", rowNo+1, i+1, column.Name, err)
			}
			values[i] = value
		}
		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return fmt.Errorf("第 %d 行写入失败：%w", rowNo+1, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// asCSVParseError 识别 CSV 格式错误（学生数据问题）；底层读取故障返回 nil。
func asCSVParseError(err error) *csv.ParseError {
	var parseErr *csv.ParseError
	if errors.As(err, &parseErr) {
		return parseErr
	}
	return nil
}

// stripBOM 在 CSV 解析前剥离 UTF-8 BOM，与上传期校验口径一致。
func stripBOM(r io.Reader) io.Reader {
	reader := bufio.NewReader(r)
	if head, err := reader.Peek(3); err == nil && bytes.Equal(head, []byte{0xEF, 0xBB, 0xBF}) {
		_, _ = reader.Discard(3)
	}
	return reader
}

// columnDefinitions 生成建表列定义。
func columnDefinitions(columns []OfflineColumn) string {
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		parts = append(parts, column.Name+" "+column.Type)
	}
	return strings.Join(parts, ", ")
}

// insertStatement 生成参数化插入语句。
func insertStatement(slot *OfflineSlot) string {
	names := make([]string, 0, len(slot.Columns))
	marks := make([]string, 0, len(slot.Columns))
	for _, column := range slot.Columns {
		names = append(names, column.Name)
		marks = append(marks, "?")
	}
	return "INSERT INTO " + slot.TableName + " (" + strings.Join(names, ", ") +
		") VALUES (" + strings.Join(marks, ", ") + ")"
}

// convertCell 按列类型转换单元格：数值列空串记为 NULL，非法数值报具体诊断。
func convertCell(raw, columnType string) (any, error) {
	switch columnType {
	case "INTEGER":
		text := strings.TrimSpace(raw)
		if text == "" {
			return nil, nil
		}
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("需要整数，实际为 %q", text)
		}
		return value, nil
	case "REAL":
		text := strings.TrimSpace(raw)
		if text == "" {
			return nil, nil
		}
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("需要数值，实际为 %q", text)
		}
		return value, nil
	default:
		return raw, nil
	}
}

// queryRows 执行单条查询并读完结果，确保立即释放唯一连接。
func queryRows(ctx context.Context, db *sql.DB, sqlText string) ([]Row, error) {
	sqlCtx, cancel := context.WithTimeout(ctx, PerSQLBudget)
	defer cancel()
	rows, err := db.QueryContext(sqlCtx, sqlText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, 16)
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := make(Row, len(columns))
		for i, name := range columns {
			row[name] = normalizeCell(values[i])
		}
		out = append(out, row)
		if len(out) > chMaxResultRows {
			return nil, fmt.Errorf("查询结果超过 %d 行上限", chMaxResultRows)
		}
	}
	return out, rows.Err()
}

// normalizeCell 把驱动返回的 []byte 统一成字符串，便于与断言期望值比对。
func normalizeCell(v any) any {
	if raw, ok := v.([]byte); ok {
		return string(raw)
	}
	return v
}

// isSQLiteSyntaxError 识别管理员规则 SQL 的语法错误，属系统级故障。
func isSQLiteSyntaxError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "syntax error") || strings.Contains(message, "incomplete input")
}
