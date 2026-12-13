package judge

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// slotFailure 是某个离线槽位导入失败的原因，用于把诊断归到引用该表的检查项。
type slotFailure struct {
	Table   string
	Message string
}

// EvaluateOfflineCSV 在每任务独立的内存 SQLite 中导入 CSV，再逐条求值断言。
// 槽位结构错误（缺列/超行数/类型不符）只让引用该表的检查项失败，其余检查项继续执行；
// 内存库初始化失败与管理员 SQL 语法错误属系统级故障。
func EvaluateOfflineCSV(ctx context.Context, slots []OfflineSlot, rules []CheckRule,
	files FileStore, paths map[string]string) ([]CheckResultItem, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("初始化内存 SQLite 失败：%w", err)
	}
	// 单连接既保证 :memory: 库在同一连接内可见，也便于逐条释放。
	db.SetMaxOpenConns(1)
	defer db.Close()

	failures := make([]slotFailure, 0, len(slots))
	for i := range slots {
		slot := &slots[i]
		relPath, ok := paths[slot.SlotKey]
		if !ok {
			if slot.Required {
				failures = append(failures, slotFailure{Table: slot.TableName,
					Message: fmt.Sprintf("缺少必传离线 CSV（%s）", slot.SlotKey)})
			}
			continue
		}
		if err := importSlot(ctx, db, slot, files, relPath); err != nil {
			if ctx.Err() != nil {
				return nil, ErrTaskTimeout
			}
			failures = append(failures, slotFailure{Table: slot.TableName,
				Message: fmt.Sprintf("离线 CSV（%s）导入失败：%v", slot.SlotKey, err)})
		}
	}

	items := make([]CheckResultItem, 0, len(rules))
	for i := range rules {
		rule := &rules[i]
		item := CheckResultItem{CheckID: rule.CheckID, Title: rule.Title, Score: rule.Score}
		if reason, bad := failingSlot(rule.SQL, failures); bad {
			item.Status = StatusFail
			item.Message = reason
			items = append(items, item)
			continue
		}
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
			// 不回显 SQLite 原始错误（可能包含规则 SQL 中的表名与列名）。
			item.Message = "SQL 执行失败，请检查离线 CSV 的表与列是否与作业要求一致"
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

// failingSlot 返回引用该表名的检查项应使用的失败诊断。
func failingSlot(sqlText string, failures []slotFailure) (string, bool) {
	for _, failure := range failures {
		if strings.Contains(sqlText, failure.Table) {
			return failure.Message, true
		}
	}
	return "", false
}

// importSlot 建表并用独立事务参数化导入 CSV，提交后才允许查询。
func importSlot(ctx context.Context, db *sql.DB, slot *OfflineSlot, files FileStore, relPath string) error {
	rc, err := files.OpenRead(relPath)
	if err != nil {
		return err
	}
	defer rc.Close()

	ddl := "CREATE TABLE " + slot.TableName + " (" + columnDefinitions(slot.Columns) + ")"
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return err
	}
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
	stmt, err := tx.PrepareContext(ctx, insertStatement(slot))
	if err != nil {
		return err
	}
	defer stmt.Close()

	reader := csv.NewReader(rc)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("文件为空")
		}
		return fmt.Errorf("解析失败：%w", err)
	}
	index := make(map[string]int, len(header))
	for i, name := range header {
		trimmed := strings.TrimSpace(strings.TrimPrefix(name, "\ufeff"))
		if _, dup := index[trimmed]; !dup {
			index[trimmed] = i
		}
	}
	for _, column := range slot.Columns {
		if _, ok := index[column.Name]; column.Required && !ok {
			return fmt.Errorf("缺少必选列 %s", column.Name)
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
			return fmt.Errorf("第 %d 行解析失败：%w", rowNo+2, err)
		}
		rowNo++
		if rowNo > slot.MaxRows {
			return fmt.Errorf("超过 %d 行上限", slot.MaxRows)
		}
		for i := range slot.Columns {
			column := &slot.Columns[i]
			var raw string
			if at, ok := index[column.Name]; ok && at < len(record) {
				raw = record[at]
			}
			value, err := convertCell(raw, column.Type)
			if err != nil {
				return fmt.Errorf("第 %d 行第 %d 列（%s）%v", rowNo+1, i+1, column.Name, err)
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
