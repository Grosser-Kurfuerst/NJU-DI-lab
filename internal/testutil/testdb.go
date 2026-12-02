// Package testutil 为集成测试提供隔离 schema 的真实 PostgreSQL 连接。
package testutil

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"njudilab/migrations"
)

// NewDB 在 DB_DSN 指向的 PostgreSQL 16 上创建独立 schema 并执行全部迁移。
// 测试结束后自动关闭连接并删除 schema。
func NewDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		t.Fatal("DB_DSN 未设置：集成测试必须在真实 PostgreSQL 16 上运行")
	}
	ctx := context.Background()

	baseCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("解析 DB_DSN 失败: %v", err)
	}
	schema := newSchemaName(t)

	adminDB := stdlib.OpenDB(*baseCfg)
	if _, err := adminDB.ExecContext(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		adminDB.Close()
		t.Fatalf("创建测试 schema 失败: %v", err)
	}

	connCfg := baseCfg.Copy()
	connCfg.RuntimeParams["search_path"] = schema
	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: stdlib.OpenDB(*connCfg)}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		dropSchema(adminDB, schema)
		adminDB.Close()
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if sqlDB, err := gormDB.DB(); err == nil {
		sqlDB.SetMaxOpenConns(40)
		sqlDB.SetMaxIdleConns(20)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	}

	migrateCfg := connCfg.Copy()
	migrateCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	migrateDB := stdlib.OpenDB(*migrateCfg)
	if err := migrations.Run(ctx, migrateDB); err != nil {
		migrateDB.Close()
		closeGorm(gormDB)
		dropSchema(adminDB, schema)
		adminDB.Close()
		t.Fatalf("执行测试迁移失败: %v", err)
	}
	migrateDB.Close()

	t.Cleanup(func() {
		closeGorm(gormDB)
		dropSchema(adminDB, schema)
		adminDB.Close()
	})
	return gormDB
}

func newSchemaName(t *testing.T) string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("生成 schema 名失败: %v", err)
	}
	return "test_" + hex.EncodeToString(buf)
}

func dropSchema(db *sql.DB, schema string) {
	_, _ = db.ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
}

func closeGorm(db *gorm.DB) {
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
}
