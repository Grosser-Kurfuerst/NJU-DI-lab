package migrations

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestUpgradeFrom0001PreservesData(t *testing.T) {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		t.Fatal("DB_DSN 未设置：迁移升级测试需要真实 PostgreSQL 16")
	}
	ctx := context.Background()
	baseCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_mig_%d", time.Now().UnixNano())
	adminDB := stdlib.OpenDB(*baseCfg)
	if _, err := adminDB.ExecContext(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(),
			"DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		adminDB.Close()
	})

	cfg := baseCfg.Copy()
	cfg.RuntimeParams["search_path"] = schema
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	db := stdlib.OpenDB(*cfg)
	defer db.Close()

	body, err := files.ReadFile("0001_phase1_auth_and_groups.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, string(body)); err != nil {
		t.Fatalf("执行 0001 失败: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version VARCHAR(64) PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ('0001_phase1_auth_and_groups.sql')`); err != nil {
		t.Fatal(err)
	}

	stmts := []string{
		`INSERT INTO course_roster (student_id, real_name) VALUES ('1001', '张三')`,
		`INSERT INTO users (student_id, real_name, username, password_hash) VALUES ('1001', '张三', '小张', 'hash')`,
		`INSERT INTO lab_groups (group_no, name, leader_id) VALUES (1, '第一组', 1)`,
		`INSERT INTO lab_group_members (group_id, user_id) VALUES (1, 1)`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("灌入 0001 数据失败: %v (%s)", err, stmt)
		}
	}

	if err := Run(ctx, db); err != nil {
		t.Fatalf("升级到 0002 失败: %v", err)
	}

	var users, members int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lab_group_members`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if users != 1 || members != 1 {
		t.Fatalf("升级后 0001 数据丢失: users=%d members=%d", users, members)
	}
	var experiments *string
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('experiments')::text`).Scan(&experiments); err != nil {
		t.Fatal(err)
	}
	if experiments == nil || *experiments == "" {
		t.Fatal("0002 未创建 experiments 表")
	}
	for _, table := range []string{"lab_hosts", "group_environments"} {
		var reg *string
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1)::text`, table).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		if reg == nil || *reg == "" {
			t.Fatalf("0003 未创建 %s 表", table)
		}
	}
	var hostID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO lab_hosts (name, ip, public_ip)
		VALUES ('h1', '192.168.0.211', '10.60.254.43') RETURNING id`).Scan(&hostID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO lab_hosts (name, ip, public_ip)
		VALUES ('h1-dup', '192.168.0.211', '10.60.254.43')`); err == nil {
		t.Fatal("(ip, docker_port) 唯一约束未生效")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO lab_groups (group_no, name) VALUES (2, 'g2'), (3, 'g3'), (4, 'g4')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO group_environments
		(group_id, host_id, container_ip, base_port, port_config_version, status)
		VALUES (2, $1, '192.168.241.2', 20040, 1, 'RUNNING')`, hostID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO group_environments
		(group_id, host_id, container_ip, base_port, port_config_version, status)
		VALUES (3, $1, '192.168.241.2', 20060, 1, 'RUNNING')`, hostID); err == nil {
		t.Fatal("同宿主机 container_ip 部分唯一索引未生效")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO group_environments
		(group_id, host_id, base_port, port_config_version, status)
		VALUES (3, $1, 20060, 1, 'BROKEN')`, hostID); err == nil {
		t.Fatal("status CHECK 约束未生效")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO group_environments
		(group_id, host_id, container_ip, base_port, port_config_version, status)
		VALUES (2, $1, '192.168.241.9', 20080, 1, 'STATIC_ONLY')`, hostID); err == nil {
		t.Fatal("group_id 唯一约束未生效")
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO group_environments
		(group_id, host_id, container_ip, base_port, port_config_version, status)
		VALUES (4, $1, '192.168.241.2', 20100, 1, 'STATIC_ONLY')`, hostID); err != nil {
		t.Fatalf("STATIC_ONLY 应豁免 container_ip 部分唯一索引: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM lab_groups WHERE id = 2`); err == nil {
		t.Fatal("group_environments 外键应阻止删除仍有环境的小组")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM lab_hosts WHERE id = $1`, hostID); err == nil {
		t.Fatal("lab_hosts 外键应阻止删除仍有环境的宿主机")
	}
	if err := Run(ctx, db); err != nil {
		t.Fatalf("重复执行迁移应幂等: %v", err)
	}
}

// TestUpgradeFrom0003AddsJudgeSchema 验证带数据的 0003 库升级到 0004 后，
// 规则快照、实验外键与提交约束全部就位且历史数据不丢失。
func TestUpgradeFrom0003AddsJudgeSchema(t *testing.T) {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		t.Fatal("DB_DSN 未设置：迁移升级测试需要真实 PostgreSQL 16")
	}
	ctx := context.Background()
	baseCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_mig4_%d", time.Now().UnixNano())
	adminDB := stdlib.OpenDB(*baseCfg)
	if _, err := adminDB.ExecContext(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(),
			"DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		adminDB.Close()
	})

	cfg := baseCfg.Copy()
	cfg.RuntimeParams["search_path"] = schema
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	db := stdlib.OpenDB(*cfg)
	defer db.Close()

	before := []string{
		"0001_phase1_auth_and_groups.sql",
		"0002_phase2_experiments.sql",
		"0003_phase3_environments.sql",
	}
	for _, name := range before {
		body, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("执行 %s 失败: %v", name, err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version VARCHAR(64) PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range before {
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}

	for _, stmt := range []string{
		`INSERT INTO course_roster (student_id, real_name) VALUES ('1001', '张三')`,
		`INSERT INTO users (student_id, real_name, username, password_hash) VALUES ('1001', '张三', '小张', 'hash')`,
		`INSERT INTO lab_groups (group_no, name, leader_id) VALUES (1, '第一组', 1)`,
		`INSERT INTO lab_group_members (group_id, user_id) VALUES (1, 1)`,
		`INSERT INTO experiments (category, title, eval_mode, auto_max_score, manual_max_score)
			VALUES ('阶段二', '作业三', 'BOTH', 60, 40)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("灌入 0003 数据失败: %v (%s)", err, stmt)
		}
	}

	if err := Run(ctx, db); err != nil {
		t.Fatalf("升级到 0004 失败: %v", err)
	}

	var experimentID int64
	var testUnitID *int64
	if err := db.QueryRowContext(ctx, `SELECT id, test_unit_id FROM experiments`).Scan(&experimentID, &testUnitID); err != nil {
		t.Fatalf("读取升级前实验失败: %v", err)
	}
	if experimentID != 1 || testUnitID != nil {
		t.Fatalf("升级后 experiments 数据异常: id=%d test_unit_id=%v", experimentID, testUnitID)
	}

	for _, table := range []string{"test_units", "test_unit_snapshots", "submissions"} {
		var reg *string
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1)::text`, table).Scan(&reg); err != nil {
			t.Fatal(err)
		}
		if reg == nil || *reg == "" {
			t.Fatalf("0004 未创建 %s 表", table)
		}
	}

	var unitID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO test_units (description) VALUES ('典型作业') RETURNING id`).Scan(&unitID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO test_unit_snapshots (test_unit_id, version, payload)
		VALUES ($1, 1, '{"version":1}'::jsonb)`, unitID); err != nil {
		t.Fatalf("写入规则快照失败: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO test_unit_snapshots (test_unit_id, version, payload)
		VALUES ($1, 1, '{"version":1}'::jsonb)`, unitID); err == nil {
		t.Fatal("(test_unit_id, version) 唯一约束未生效")
	}
	if _, err := db.ExecContext(ctx, `UPDATE experiments SET test_unit_id = $1 WHERE id = $2`, unitID, experimentID); err != nil {
		t.Fatalf("绑定规则单元失败: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM test_units WHERE id = $1`, unitID); err == nil {
		t.Fatal("experiments.test_unit_id 外键应阻止删除已绑定规则单元")
	}

	insertSubmission := func(columns, values string, args ...any) error {
		_, err := db.ExecContext(ctx, `INSERT INTO submissions
			(experiment_id, group_id, submitter_id, used_eval_mode`+columns+`) VALUES ($1, 1, 1, 'OFFLINE'`+values+`)`,
			append([]any{experimentID}, args...)...)
		return err
	}
	if err := insertSubmission("", ""); err != nil {
		t.Fatalf("未入队提交应允许空的规则对: %v", err)
	}
	if err := insertSubmission(", test_unit_id, test_unit_version", ", $2, $3", unitID, 1); err != nil {
		t.Fatalf("引用已存在快照的提交应写入成功: %v", err)
	}
	if err := insertSubmission(", test_unit_id, test_unit_version", ", $2, $3", unitID, 2); err == nil {
		t.Fatal("复合外键应拒绝引用不存在的规则快照版本")
	}
	if err := insertSubmission(", test_unit_id", ", $2", unitID); err == nil {
		t.Fatal("chk_submissions_unit_pair 应拒绝只填规则单元未填版本")
	}
	if err := insertSubmission(", test_status", ", 'BROKEN'"); err == nil {
		t.Fatal("test_status CHECK 约束未生效")
	}
	if err := insertSubmission(", is_final", ", TRUE"); err != nil {
		t.Fatal(err)
	}
	if err := insertSubmission(", is_final", ", TRUE"); err == nil {
		t.Fatal("uq_submissions_final 部分唯一索引未生效")
	}
	if err := insertSubmission(", is_final, test_status, queued_at", ", FALSE, 'QUEUED', NOW()"); err != nil {
		t.Fatal(err)
	}
	var queued int64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM submissions WHERE test_status IN ('QUEUED', 'TESTING')`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("排队索引查询结果异常: %d", queued)
	}
	if err := Run(ctx, db); err != nil {
		t.Fatalf("重复执行 0004 迁移应幂等: %v", err)
	}
}

// TestUpgradeFrom0004AddsIncrementalSchema 验证带数据的 0004 库升级到 0005 后历史数据保留、
// 3 列默认值正确且 4 条 CHECK 与外键约束均生效，重复执行迁移幂等。
func TestUpgradeFrom0004AddsIncrementalSchema(t *testing.T) {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		t.Fatal("DB_DSN 未设置：迁移升级测试需要真实 PostgreSQL 16")
	}
	ctx := context.Background()
	baseCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_mig5_%d", time.Now().UnixNano())
	adminDB := stdlib.OpenDB(*baseCfg)
	if _, err := adminDB.ExecContext(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(),
			"DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		adminDB.Close()
	})

	cfg := baseCfg.Copy()
	cfg.RuntimeParams["search_path"] = schema
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	db := stdlib.OpenDB(*cfg)
	defer db.Close()

	before := []string{
		"0001_phase1_auth_and_groups.sql",
		"0002_phase2_experiments.sql",
		"0003_phase3_environments.sql",
		"0004_phase4_5_judge_and_review.sql",
	}
	for _, name := range before {
		body, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("执行 %s 失败: %v", name, err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version VARCHAR(64) PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range before {
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}

	for _, stmt := range []string{
		`INSERT INTO course_roster (student_id, real_name) VALUES ('1001', '张三')`,
		`INSERT INTO users (student_id, real_name, username, password_hash) VALUES ('1001', '张三', '小张', 'hash')`,
		`INSERT INTO lab_groups (group_no, name, leader_id) VALUES (1, '第一组', 1)`,
		`INSERT INTO lab_group_members (group_id, user_id) VALUES (1, 1)`,
		`INSERT INTO experiments (category, title, eval_mode, auto_max_score, manual_max_score)
			VALUES ('阶段四', '增量测试实验', 'BOTH', 30, 40)`,
		`INSERT INTO submissions (experiment_id, group_id, submitter_id, used_eval_mode)
			VALUES (1, 1, 1, 'OFFLINE')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("灌入 0004 数据失败: %v (%s)", err, stmt)
		}
	}

	if err := Run(ctx, db); err != nil {
		t.Fatalf("升级到 0005 失败: %v", err)
	}

	// 历史 0004 行自动获得安全默认值。
	var (
		baseID      *int64
		changedText string
		inheritedID *int64
	)
	if err := db.QueryRowContext(ctx, `SELECT base_submission_id, changed_fields::text, score_inherited_from_id
		FROM submissions WHERE id = 1`).Scan(&baseID, &changedText, &inheritedID); err != nil {
		t.Fatalf("读取历史提交失败: %v", err)
	}
	if baseID != nil || changedText != "[]" || inheritedID != nil {
		t.Fatalf("历史提交默认值不正确: base=%v changed=%s inherited=%v", baseID, changedText, inheritedID)
	}

	insertSub := func(columns, values string, args ...any) (int64, error) {
		var id int64
		query := `INSERT INTO submissions
			(experiment_id, group_id, submitter_id, used_eval_mode` + columns + `)
			VALUES (1, 1, 1, 'OFFLINE'` + values + `) RETURNING id`
		err := db.QueryRowContext(ctx, query, args...).Scan(&id)
		return id, err
	}

	// 合法增量继承提交。
	var v2ID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO submissions
		(experiment_id, group_id, submitter_id, used_eval_mode, base_submission_id,
		 changed_fields, test_status, run_seq, valid_run_seq, score_inherited_from_id)
		VALUES (1, 1, 1, 'OFFLINE', 1, '["report"]'::jsonb, 'PASSED', 1, 1, 1) RETURNING id`).Scan(&v2ID); err != nil {
		t.Fatalf("合法增量提交应写入成功: %v", err)
	}
	var storedBase *int64
	var storedInherited *int64
	if err := db.QueryRowContext(ctx, `SELECT base_submission_id, score_inherited_from_id FROM submissions WHERE id = $1`,
		v2ID).Scan(&storedBase, &storedInherited); err != nil {
		t.Fatal(err)
	}
	if storedBase == nil || *storedBase != 1 || storedInherited == nil || *storedInherited != 1 {
		t.Fatalf("增量提交列值不正确: base=%v inherited=%v", storedBase, storedInherited)
	}

	// 自引用基准被拒绝。
	if _, err := db.ExecContext(ctx, `UPDATE submissions SET base_submission_id = id WHERE id = 1`); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_base_not_self") {
		t.Fatalf("base_submission_id 自引用应被拒绝，实际 %v", err)
	}
	// 自引用继承来源被拒绝。
	if _, err := db.ExecContext(ctx, `UPDATE submissions SET score_inherited_from_id = id WHERE id = $1`, v2ID); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_inherited_not_self") {
		t.Fatalf("score_inherited_from_id 自引用应被拒绝，实际 %v", err)
	}
	// 全新提交不得设置继承来源（即使有 valid_run_seq）。
	if _, err := insertSub(", score_inherited_from_id, valid_run_seq, test_status",
		", $1, 1, 'PASSED'", 1); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_inherited_requires_valid") {
		t.Fatalf("全新提交设置 score_inherited_from_id 应被拒绝，实际 %v", err)
	}
	// 增量提交无有效分却设置继承来源被拒绝。
	if _, err := insertSub(", base_submission_id, changed_fields, score_inherited_from_id",
		", 1, '[\"report\"]'::jsonb, 1"); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_inherited_requires_valid") {
		t.Fatalf("无有效分却设置 score_inherited_from_id 应被拒绝，实际 %v", err)
	}
	// 增量提交空 changed_fields 被拒绝。
	if _, err := insertSub(", base_submission_id, changed_fields", ", 1, '[]'::jsonb"); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_changed_fields") {
		t.Fatalf("增量提交空 changed_fields 应被拒绝，实际 %v", err)
	}
	// 全新提交非空 changed_fields 被拒绝。
	if _, err := insertSub(", changed_fields", ", '[\"report\"]'::jsonb"); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_changed_fields") {
		t.Fatalf("全新提交非空 changed_fields 应被拒绝，实际 %v", err)
	}
	// changed_fields 非数组被拒绝。
	if _, err := insertSub(", changed_fields", ", '{}'::jsonb"); err == nil ||
		!strings.Contains(err.Error(), "chk_submissions_changed_fields") {
		t.Fatalf("changed_fields 非数组应被拒绝，实际 %v", err)
	}
	// 删除被引用基准被外键拒绝。
	if _, err := db.ExecContext(ctx, `DELETE FROM submissions WHERE id = 1`); err == nil {
		t.Fatal("删除被增量提交引用的基准应被外键拒绝")
	}
	if err := Run(ctx, db); err != nil {
		t.Fatalf("重复执行 0005 迁移应幂等: %v", err)
	}
}
