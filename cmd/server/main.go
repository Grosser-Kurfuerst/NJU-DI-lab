package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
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
	"njudilab/internal/envprovider"
	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/probe"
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
		Logger: logger.New(log.New(os.Stdout, "", log.LstdFlags), logger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
		}),
	})
	if err != nil {
		slog.Error("连接数据库失败", "error", err)
		os.Exit(1)
	}
	sqlDB, err := db.DB()
	if err != nil {
		slog.Error("获取数据库连接池失败", "error", err)
		os.Exit(1)
	}
	sqlDB.SetMaxOpenConns(50)
	sqlDB.SetMaxIdleConns(25)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	if err := service.EnsureInitialAdmin(ctx, db, cfg); err != nil {
		slog.Error("首个管理员引导失败", "error", err)
		os.Exit(1)
	}

	cipher, err := crypto.NewCipher(cfg.CredentialEncKey)
	if err != nil {
		slog.Error("初始化凭据加密失败", "error", err)
		os.Exit(1)
	}
	dockerTimeout := time.Duration(cfg.DockerTLSTimeoutSec) * time.Second
	runtime := envprovider.NewDockerRuntime()
	transport := envprovider.NewDockerGatewayTransport(runtime)
	gateway := envprovider.NewStreamGateway(db, transport, dockerTimeout)
	managedProvider := envprovider.NewDockerManagedProvider(db, cipher, runtime, gateway,
		cfg.MaxManagedGroupNo, dockerTimeout, service.LockGroupTx)

	tokens := auth.NewManager(cfg.JWTSecret, cfg.JWTTTLHours)
	authSvc := service.NewAuthService(db, tokens, auth.NewLocalAuthProvider(db))
	adminUserSvc := service.NewAdminUserService(db)
	groupSvc := service.NewGroupService(db, cfg.GroupMaxMembers, service.NewUnionGroupProtector(
		service.NewEnvGroupProtector(db), service.NewSubmissionGroupProtector(db)))
	store, err := filestore.New(cfg.FileStorageDir)
	if err != nil {
		slog.Error("初始化文件存储失败", "error", err)
		os.Exit(1)
	}
	prober := probe.NewProber(cfg.HiveAddr, cfg.KafkaAddr, time.Duration(cfg.ProbeIntervalSec)*time.Second)
	prober.Start()
	envSvc := service.NewEnvService(db, cipher, managedProvider, cfg.LocalDockerHostAddr)
	submissionSvc := service.NewSubmissionService(db, store, cipher, envSvc)
	experimentSvc := service.NewExperimentService(db, store, submissionSvc,
		int64(cfg.MaxPDFSizeMB)<<20, int64(cfg.MaxAttachmentSizeMB)<<20)
	adminHostSvc := service.NewAdminHostService(db, cipher, runtime, gateway, cfg.DockerCertRoot, dockerTimeout)
	testUnitSvc := service.NewTestUnitService(db)
	// 评测队列：PostgreSQL 是唯一任务事实来源，Worker 启动时先把残留 TESTING 恢复为 QUEUED。
	queue := service.NewJudgeQueue(db, store, cipher, envSvc, cfg.JudgeWorkers)
	judgeSvc := service.NewJudgeService(db, envSvc,
		judge.NewPinger(judge.NewClickHouseClient(), 3*time.Second), queue)
	reviewSvc := service.NewReviewService(db)
	gradeSvc := service.NewGradeExportService(db)
	if err := submissionSvc.SweepOrphans(context.Background()); err != nil {
		slog.Error("清理提交残留文件失败", "error", err)
	}
	if err := queue.Start(); err != nil {
		slog.Error("启动评测队列失败", "error", err)
		os.Exit(1)
	}
	router := api.NewRouter(db, tokens, authSvc, adminUserSvc, groupSvc, experimentSvc,
		envSvc, adminHostSvc, testUnitSvc, judgeSvc, submissionSvc, reviewSvc, gradeSvc, store, prober)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		managedProvider.ReconcileIncompleteEnvironments(ctx)
		var hosts []model.LabHost
		if err := db.WithContext(ctx).Find(&hosts).Error; err != nil {
			slog.Error("加载宿主机对账列表失败", "error", err)
			return
		}
		for i := range hosts {
			if !hosts[i].Managed {
				continue
			}
			if err := gateway.ReconcileHostOnStartup(ctx, &hosts[i]); err != nil {
				slog.Error("宿主机启动对账失败", "host", hosts[i].Name, "error", err)
			}
		}
	}()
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

	// 优雅停机顺序：取消 Worker → HTTP Shutdown → Worker Wait → prober.Stop → sqlDB.Close，
	// 确保在途 Worker 先识别停机（保留 TESTING 不写超时终态）并且终态写回不会与关库竞态。
	queue.Shutdown()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP 服务优雅退出失败", "error", err)
	}
	queue.Wait()
	prober.Stop()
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
