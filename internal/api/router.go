// Package api 装配 Gin 路由与中间件。
package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"njudilab/internal/api/middleware"
	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/probe"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// NewRouter 装配全部 M1 HTTP 路由。
func NewRouter(db *gorm.DB, tokens *auth.Manager, authSvc *service.AuthService, adminUserSvc *service.AdminUserService,
	groupSvc *service.GroupService, experimentSvc *service.ExperimentService,
	envSvc *service.EnvService, adminHostSvc *service.AdminHostService,
	testUnitSvc *service.TestUnitService, judgeSvc *service.JudgeService,
	submissionSvc *service.SubmissionService, reviewSvc *service.ReviewService,
	gradeSvc *service.GradeExportService, store *filestore.Store, prober *probe.Prober) *gin.Engine {
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(gin.CustomRecovery(func(c *gin.Context, _ any) {
		response.Fail(c, response.New(response.CodeInternal, http.StatusInternalServerError, "服务器内部错误"))
		c.Abort()
	}))
	r.Use(cors())
	r.NoRoute(func(c *gin.Context) {
		response.Fail(c, response.NotFound("接口不存在"))
	})
	r.NoMethod(func(c *gin.Context) {
		response.Fail(c, response.New(response.CodeBadRequest, http.StatusMethodNotAllowed, "请求方法不支持"))
	})

	authH := &AuthHandler{svc: authSvc, groups: groupSvc}
	adminH := &AdminUserHandler{svc: adminUserSvc}
	groupH := &GroupHandler{svc: groupSvc}
	adminGroupH := &AdminGroupHandler{svc: groupSvc}
	expH := &ExperimentHandler{svc: experimentSvc, store: store, groups: groupSvc, prober: prober}
	envH := &EnvHandler{svc: envSvc}
	adminHostH := &AdminHostHandler{svc: adminHostSvc}
	testUnitH := &AdminTestUnitHandler{svc: testUnitSvc}
	reviewH := &AdminReviewHandler{svc: reviewSvc, grades: gradeSvc}
	judgeH := &JudgeHandler{svc: judgeSvc, subs: submissionSvc, store: store}
	adminExpH := &AdminExperimentHandler{
		svc:                experimentSvc,
		maxPDFBytes:        experimentSvc.MaxPDFBytes(),
		maxAttachmentBytes: experimentSvc.MaxAttachmentBytes(),
	}

	api := r.Group("/api")
	api.POST("/auth/register", authH.register)
	api.POST("/auth/login", authH.login)
	api.GET("/auth/sso/login", authH.ssoDisabled)
	api.GET("/auth/sso/callback", authH.ssoDisabled)

	authed := api.Group("")
	authed.Use(middleware.RequireAuth(db, tokens))
	authed.POST("/auth/logout", authH.logout)
	authed.GET("/user/me", authH.me)
	authed.PUT("/user/profile", authH.updateProfile)
	authed.PUT("/user/password", authH.changePassword)
	authed.GET("/groups", groupH.list)
	authed.GET("/groups/my", groupH.my)
	authed.POST("/groups/create", middleware.RequireRoles(model.RoleStudent), groupH.create)
	authed.POST("/groups/join", middleware.RequireRoles(model.RoleStudent), groupH.join)
	authed.POST("/groups/leave", middleware.RequireRoles(model.RoleStudent), groupH.leave)
	authed.GET("/experiments", expH.list)
	authed.GET("/experiments/:id", expH.get)
	authed.GET("/experiments/:id/pdf", expH.pdf)
	authed.GET("/experiments/:id/attachment", expH.attachment)
	authed.GET("/datasource/status", expH.status)

	envRoutes := authed.Group("/env")
	envRoutes.Use(middleware.RequireRoles(model.RoleStudent))
	envRoutes.GET("/my", envH.my)
	envRoutes.POST("/provision", envH.provision)
	envRoutes.POST("/start", envH.start)
	envRoutes.POST("/stop", envH.stop)
	envRoutes.POST("/reset", envH.reset)
	envRoutes.PUT("/ports", envH.updatePorts)

	// 预检仍仅限学生；触发评测与查询结果对学生、TA 与管理员开放（服务层按角色校验归属）。
	authed.POST("/judge/ping-clickhouse", middleware.RequireRoles(model.RoleStudent), judgeH.pingClickHouse)
	authed.POST("/judge/run", judgeH.runJudge)
	authed.GET("/judge/result/:submissionId", judgeH.judgeResult)

	authed.POST("/experiments/:id/submit", middleware.RequireRoles(model.RoleStudent), judgeH.submit)
	authed.GET("/submissions/group", middleware.RequireRoles(model.RoleStudent), judgeH.groupSubmissions)
	authed.GET("/submissions/my-grades", middleware.RequireRoles(model.RoleStudent), judgeH.myGrades)
	authed.GET("/submissions/:id/report", judgeH.submissionReport)
	authed.GET("/submissions/:id/code", judgeH.submissionCode)

	adminGroups := authed.Group("/admin/groups")
	adminGroups.Use(middleware.RequireRoles(model.RoleTA, model.RoleAdmin))
	adminGroups.GET("", adminGroupH.list)
	adminGroups.POST("", adminGroupH.create)
	adminGroups.POST("/move-member", adminGroupH.moveMember)
	adminGroups.PUT("/:id/lock", adminGroupH.setLock)
	adminGroups.DELETE("/:id", adminGroupH.delete)
	adminGroups.POST("/watermarks/import", adminGroupH.importWatermarks)

	adminHosts := authed.Group("/admin/hosts")
	adminHosts.Use(middleware.RequireRoles(model.RoleAdmin))
	adminHosts.GET("", adminHostH.list)
	adminHosts.POST("", adminHostH.create)
	adminHosts.PUT("/:id", adminHostH.update)
	adminHosts.POST("/:id/ping", adminHostH.ping)
	adminHosts.POST("/:id/reconcile-gateway", adminHostH.reconcile)
	authed.GET("/admin/hosts/:id/environments", middleware.RequireRoles(model.RoleTA, model.RoleAdmin), adminHostH.environments)
	authed.PUT("/admin/groups/:id/static-env", middleware.RequireRoles(model.RoleAdmin), adminHostH.setStaticEnv)

	adminExperiments := authed.Group("/admin/experiments")
	adminExperiments.Use(middleware.RequireRoles(model.RoleAdmin))
	adminExperiments.POST("", adminExpH.create)
	adminExperiments.PUT("/:id", adminExpH.update)
	adminExperiments.DELETE("/:id", adminExpH.delete)
	adminExperiments.POST("/:id/pdf", adminExpH.uploadPDF)
	adminExperiments.DELETE("/:id/pdf", adminExpH.deletePDF)
	adminExperiments.POST("/:id/attachment", adminExpH.uploadAttachment)
	adminExperiments.DELETE("/:id/attachment", adminExpH.deleteAttachment)
	adminExperiments.PUT("/:id/test-unit", testUnitH.bindExperiment)

	// 批阅与成绩：TA 与 ADMIN 均可访问（不复用仅 ADMIN 的 adminExperiments 组）。
	staffReview := authed.Group("/admin")
	staffReview.Use(middleware.RequireRoles(model.RoleTA, model.RoleAdmin))
	staffReview.GET("/experiments/:id/submissions", reviewH.progress)
	staffReview.POST("/submissions/:id/set-final", reviewH.setFinal)
	staffReview.POST("/submissions/:id/review", reviewH.review)
	staffReview.GET("/experiments/:id/export-grades", reviewH.exportGrades)

	adminTestUnits := authed.Group("/admin/test-units")
	adminTestUnits.Use(middleware.RequireRoles(model.RoleAdmin))
	adminTestUnits.GET("", testUnitH.list)
	adminTestUnits.POST("", testUnitH.create)
	adminTestUnits.PUT("/:id", testUnitH.update)

	admin := authed.Group("/admin")
	admin.Use(middleware.RequireRoles(model.RoleAdmin))
	admin.POST("/roster/import", adminH.importRoster)
	admin.GET("/roster", adminH.listRoster)
	admin.GET("/users", adminH.listUsers)
	admin.POST("/users", adminH.createUser)
	admin.PUT("/users/:id/role", adminH.changeRole)
	admin.POST("/users/:id/reset-password", adminH.resetPassword)

	return r
}

func cors() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
		}
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, Range")
		c.Header("Access-Control-Expose-Headers", "Content-Disposition, Content-Range, Accept-Ranges")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
