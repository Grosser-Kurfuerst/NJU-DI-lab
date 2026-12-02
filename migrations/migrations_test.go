package migrations

import (
	"context"
	"fmt"
	"os"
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
	if err := Run(ctx, db); err != nil {
		t.Fatalf("重复执行迁移应幂等: %v", err)
	}
}
