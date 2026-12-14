package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"njudilab/internal/api"
	"njudilab/internal/envprovider"
	"njudilab/internal/judge"
	"njudilab/internal/model"
	"njudilab/internal/pkg/auth"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/probe"
	"njudilab/internal/service"
	"njudilab/internal/testutil"
)

func init() { gin.SetMode(gin.TestMode) }

type testEnv struct {
	db            *gorm.DB
	router        *gin.Engine
	tokens        *auth.Manager
	authSvc       *service.AuthService
	adminSvc      *service.AdminUserService
	groupSvc      *service.GroupService
	store         *filestore.Store
	experimentSvc *service.ExperimentService
	envSvc        *service.EnvService
	adminHostSvc  *service.AdminHostService
	testUnitSvc   *service.TestUnitService
	judgeSvc      *service.JudgeService
	queue         *service.JudgeQueue
	submissionSvc *service.SubmissionService
	reviewSvc     *service.ReviewService
	cipher        *crypto.Cipher
	envRuntime    *fakeEnvRuntime
	envTransport  *fakeEnvTransport
	hostCertRoot  string
	prober        *probe.Prober
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWithDB(t, testutil.NewDB(t))
}

func newTestEnvWithDB(t *testing.T, db *gorm.DB) *testEnv {
	t.Helper()
	tokens := auth.NewManager(strings.Repeat("k", 32), 1)
	authSvc := service.NewAuthService(db, tokens, auth.NewLocalAuthProvider(db))
	adminSvc := service.NewAdminUserService(db)
	groupSvc := service.NewGroupService(db, 4, service.NewUnionGroupProtector(
		service.NewEnvGroupProtector(db), service.NewSubmissionGroupProtector(db)))
	store, err := filestore.New(t.TempDir())
	if err != nil {
		t.Fatalf("初始化测试文件存储失败: %v", err)
	}
	cipher, err := crypto.NewCipher("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatalf("初始化测试加密器失败: %v", err)
	}
	experimentSvc := service.NewExperimentService(db, store, nil, 1<<20, 2<<20)
	envRuntime := newFakeEnvRuntime()
	envTransport := newFakeEnvTransport()
	gateway := envprovider.NewStreamGateway(db, envTransport, 5*time.Second)
	managed := envprovider.NewDockerManagedProvider(db, cipher, envRuntime, gateway, 70, 5*time.Second, nil)
	envSvc := service.NewEnvService(db, cipher, managed, "")
	submissionSvc := service.NewSubmissionService(db, store, cipher, envSvc)
	reviewSvc := service.NewReviewService(db)
	gradeSvc := service.NewGradeExportService(db)
	experimentSvc = service.NewExperimentService(db, store, submissionSvc, 1<<20, 2<<20)
	certRoot := t.TempDir()
	adminHostSvc := service.NewAdminHostService(db, cipher, envRuntime, gateway, certRoot, 5*time.Second)
	testUnitSvc := service.NewTestUnitService(db)
	queue := service.NewJudgeQueue(db, store, cipher, envSvc, 2)
	judgeSvc := service.NewJudgeService(db, envSvc,
		judge.NewPinger(judge.NewClickHouseClient(), 3*time.Second), queue)
	prober := probe.NewProber("127.0.0.1:1", "127.0.0.1:1", time.Hour)
	prober.Start()
	t.Cleanup(func() {
		queue.Shutdown()
		queue.Wait()
		prober.Stop()
	})
	if err := queue.Start(); err != nil {
		t.Fatalf("启动评测队列失败: %v", err)
	}
	return &testEnv{
		db: db,
		router: api.NewRouter(db, tokens, authSvc, adminSvc, groupSvc, experimentSvc,
			envSvc, adminHostSvc, testUnitSvc, judgeSvc, submissionSvc, reviewSvc, gradeSvc, store, prober),
		tokens:        tokens,
		authSvc:       authSvc,
		adminSvc:      adminSvc,
		groupSvc:      groupSvc,
		store:         store,
		experimentSvc: experimentSvc,
		envSvc:        envSvc,
		adminHostSvc:  adminHostSvc,
		testUnitSvc:   testUnitSvc,
		judgeSvc:      judgeSvc,
		queue:         queue,
		submissionSvc: submissionSvc,
		reviewSvc:     reviewSvc,
		cipher:        cipher,
		envRuntime:    envRuntime,
		envTransport:  envTransport,
		hostCertRoot:  certRoot,
		prober:        prober,
	}
}

type apiResp struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	Details json.RawMessage `json:"details"`
}

func parseResp(t *testing.T, rec *httptest.ResponseRecorder) apiResp {
	t.Helper()
	var resp apiResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是 JSON（status=%d body=%s）: %v", rec.Code, rec.Body.String(), err)
	}
	return resp
}

func (e *testEnv) do(t *testing.T, method, path, token string, body any) (*httptest.ResponseRecorder, apiResp) {
	t.Helper()
	rec := e.doRaw(method, path, token, body)
	return rec, parseResp(t, rec)
}

func (e *testEnv) doRaw(method, path, token string, body any) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) upload(t *testing.T, path, token, filename string, content []byte) (*httptest.ResponseRecorder, apiResp) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("写入 multipart 失败: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("关闭 multipart 失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec, parseResp(t, rec)
}

func (e *testEnv) login(t *testing.T, studentID, password string) string {
	t.Helper()
	rec, resp := e.do(t, http.MethodPost, "/api/auth/login", "", map[string]string{
		"student_id": studentID,
		"password":   password,
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("登录失败 student_id=%s status=%d resp=%+v", studentID, rec.Code, resp)
	}
	var data struct {
		Token string `json:"token"`
	}
	decodeData(t, resp, &data)
	if data.Token == "" {
		t.Fatal("登录响应缺少 token")
	}
	return data.Token
}

func decodeData(t *testing.T, resp apiResp, target any) {
	t.Helper()
	if err := json.Unmarshal(resp.Data, target); err != nil {
		t.Fatalf("解析 data 失败: %v (data=%s)", err, string(resp.Data))
	}
}

func seedUser(t *testing.T, db *gorm.DB, studentID, realName, role, password string) *model.User {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatalf("生成密码哈希失败: %v", err)
	}
	now := time.Now()
	u := &model.User{
		StudentID:    studentID,
		RealName:     realName,
		Username:     realName,
		PasswordHash: &hash,
		AuthSource:   model.AuthSourceLocal,
		Role:         role,
		AuthVersion:  1,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := db.Create(u).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	return u
}

func seedRoster(t *testing.T, db *gorm.DB, studentID, realName string) {
	t.Helper()
	now := time.Now()
	if err := db.Create(&model.CourseRoster{
		StudentID: studentID,
		RealName:  realName,
		CreatedAt: now,
		UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("创建名册失败: %v", err)
	}
}

func countAdmins(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&model.User{}).Where("role = ?", model.RoleAdmin).Count(&n).Error; err != nil {
		t.Fatalf("统计管理员失败: %v", err)
	}
	return n
}
