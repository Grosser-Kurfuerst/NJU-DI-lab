package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"njudilab/internal/api"
	"njudilab/internal/config"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/service"
	"njudilab/migrations"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	cfg, err := config.Load()
	if err != nil {
		slog.Error("配置加载失败", "error", err)
		os.Exit(1)
	}
	ctx := context.Background()

	migrateDB, err := openSimpleProtocol(cfg.DBDSN)
	if err != nil {
		slog.Error("解析 DB_DSN 失败", "error", err)
		os.Exit(1)
	}
	if err := migrations.Run(ctx, migrateDB); err != nil {
		slog.Error("数据库迁移失败", "error", err)
		os.Exit(1)
	}
	migrateDB.Close()

	db, err := gorm.Open(postgres.Open(cfg.DBDSN), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		slog.Error("连接数据库失败", "error", err)
		os.Exit(1)
	}
	if err := service.EnsureInitialAdmin(ctx, db, cfg); err != nil {
		slog.Error("首个管理员引导失败", "error", err)
		os.Exit(1)
	}

	tokens := auth.NewManager(cfg.JWTSecret, cfg.JWTTTLHours)
	authSvc := service.NewAuthService(db, tokens, auth.NewLocalAuthProvider(db))
	adminUserSvc := service.NewAdminUserService(db)
	groupSvc := service.NewGroupService(db, cfg.GroupMaxMembers, nil)
	router := api.NewRouter(db, tokens, authSvc, adminUserSvc, groupSvc)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		slog.Info("HTTP 服务启动", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP 服务异常退出", "error", err)
			os.Exit(1)
		}
	}()

	stopCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-stopCtx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP 服务优雅退出失败", "error", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	slog.Info("服务已退出")
}

// openSimpleProtocol 用 pgx simple protocol 打开迁移连接，以支持多语句脚本。
func openSimpleProtocol(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return stdlib.OpenDB(*cfg), nil
}
