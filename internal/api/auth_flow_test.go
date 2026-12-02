package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"njudilab/internal/config"
	"njudilab/internal/model"
	"njudilab/internal/service"
	"njudilab/internal/testutil"
)

func TestBootstrapAdminIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := testutil.NewDB(t)
	cfg := &config.Config{
		InitAdminStudentID: "admin001",
		InitAdminName:      "系统管理员",
		InitAdminPassword:  "AdminPass123!",
	}
	if err := service.EnsureInitialAdmin(ctx, db, cfg); err != nil {
		t.Fatalf("首次引导管理员失败: %v", err)
	}
	if n := countAdmins(t, db); n != 1 {
		t.Fatalf("管理员数量应为 1，实际 %d", n)
	}

	e := newTestEnvWithDB(t, db)
	oldToken := e.login(t, "admin001", "AdminPass123!")
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", oldToken, nil); rec.Code != http.StatusOK {
		t.Fatalf("管理员登录后访问 /api/user/me 失败: %d", rec.Code)
	}

	// 已有管理员时重启不覆盖，也不会被新的引导密码影响。
	cfg2 := &config.Config{
		InitAdminStudentID: "admin001",
		InitAdminName:      "另一个名字",
		InitAdminPassword:  "OtherPass123!",
	}
	if err := service.EnsureInitialAdmin(ctx, db, cfg2); err != nil {
		t.Fatalf("幂等引导失败: %v", err)
	}
	if n := countAdmins(t, db); n != 1 {
		t.Fatalf("幂等引导后管理员数量应为 1，实际 %d", n)
	}
	var admin model.User
	if err := db.Where("student_id = ?", "admin001").First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	if admin.RealName != "系统管理员" || admin.Username != "系统管理员" {
		t.Fatalf("管理员资料被覆盖: %+v", admin)
	}
	e.login(t, "admin001", "AdminPass123!")
	if rec, resp := e.do(t, http.MethodPost, "/api/auth/login", "", map[string]string{
		"student_id": "admin001", "password": "OtherPass123!",
	}); rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("新引导密码不应生效，得到 status=%d code=%d", rec.Code, resp.Code)
	}

	// 空库且未配置引导参数时 fail-fast。
	emptyDB := testutil.NewDB(t)
	if err := service.EnsureInitialAdmin(ctx, emptyDB, &config.Config{}); err == nil {
		t.Fatal("空库且无引导参数时应返回错误")
	}
}

func TestRegisterValidationAndImmutableRealName(t *testing.T) {
	e := newTestEnv(t)
	seedRoster(t, e.db, "1001", "张三")
	seedRoster(t, e.db, "1002", "李四")

	register := func(body map[string]any) (int, apiResp) {
		rec, resp := e.do(t, http.MethodPost, "/api/auth/register", "", body)
		return rec.Code, resp
	}
	base := map[string]any{
		"student_id": "1001", "real_name": "张三", "username": "小张", "email": "", "password": "Passw0rd!",
	}

	if code, resp := register(with(base, "real_name", "李四")); code != http.StatusBadRequest || resp.Code != 40002 {
		t.Fatalf("错误姓名应返回 400/40002，得到 %d/%d", code, resp.Code)
	}
	if code, resp := register(with(base, "student_id", "9999")); code != http.StatusBadRequest || resp.Code != 40002 {
		t.Fatalf("错误学号应返回 400/40002，得到 %d/%d", code, resp.Code)
	}
	// 25 个汉字 = 75 字节，超过 bcrypt 72 字节上限。
	cnPassword := strings.Repeat("密", 25)
	if code, resp := register(with(base, "password", cnPassword)); code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("超 72 字节中文密码应返回 400/40001，得到 %d/%d", code, resp.Code)
	}

	code, resp := register(base)
	if code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("合法注册应返回 201，得到 %d/%d (%s)", code, resp.Code, resp.Message)
	}
	var created service.UserSummaryDTO
	decodeData(t, resp, &created)
	if created.RealName != "张三" || created.Role != model.RoleStudent {
		t.Fatalf("注册结果不正确: %+v", created)
	}
	if code, resp := register(base); code != http.StatusConflict || resp.Code != 40904 {
		t.Fatalf("重复注册应返回 409/40904，得到 %d/%d", code, resp.Code)
	}

	token := e.login(t, "1001", "Passw0rd!")
	rec, resp := e.do(t, http.MethodPut, "/api/user/profile", token, map[string]string{
		"username": "新昵称", "email": "zhangsan@example.com", "real_name": "李四",
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("修改资料失败: %d/%d", rec.Code, resp.Code)
	}
	var updated service.UserSummaryDTO
	decodeData(t, resp, &updated)
	if updated.RealName != "张三" {
		t.Fatalf("真实姓名不可被修改，得到 %q", updated.RealName)
	}
	if updated.Username != "新昵称" || updated.Email != "zhangsan@example.com" {
		t.Fatalf("昵称/邮箱未更新: %+v", updated)
	}
}

func TestJWTInvalidationAndRBAC(t *testing.T) {
	e := newTestEnv(t)
	admin := seedUser(t, e.db, "admin001", "系统管理员", model.RoleAdmin, "AdminPass123!")
	adminToken := e.login(t, "admin001", "AdminPass123!")

	// 改密后旧 token 立即失效，新 token 可用。
	rec, resp := e.do(t, http.MethodPut, "/api/user/password", adminToken, map[string]string{
		"old_password": "AdminPass123!", "new_password": "AdminPass456!",
	})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("改密失败: %d/%d", rec.Code, resp.Code)
	}
	var changed struct {
		Token string `json:"token"`
	}
	decodeData(t, resp, &changed)
	if changed.Token == "" {
		t.Fatal("改密响应缺少新 token")
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", adminToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("旧 token 应返回 401，得到 %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", changed.Token, nil); rec.Code != http.StatusOK {
		t.Fatalf("新 token 应可用，得到 %d", rec.Code)
	}

	// 登出后本次 token 也立即失效。
	if rec, _ := e.do(t, http.MethodPost, "/api/auth/logout", changed.Token, nil); rec.Code != http.StatusOK {
		t.Fatalf("登出失败: %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", changed.Token, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("登出后 token 应失效，得到 %d", rec.Code)
	}

	// 管理员重置学生密码后，学生旧 token 立即失效。
	student := seedUser(t, e.db, "1001", "张三", model.RoleStudent, "StudentPass1!")
	studentToken := e.login(t, "1001", "StudentPass1!")
	adminToken = e.login(t, "admin001", "AdminPass456!")
	rec, resp = e.do(t, http.MethodPost, fmt.Sprintf("/api/admin/users/%d/reset-password", student.ID), adminToken,
		map[string]string{"new_password": "StudentPass2!"})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("重置密码失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", studentToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("重置密码后旧 token 应失效，得到 %d", rec.Code)
	}
	e.login(t, "1001", "StudentPass2!")

	// 改角色后旧 token 立即失效，且新角色生效。
	ta := seedUser(t, e.db, "ta001", "助教甲", model.RoleTA, "TaPass123!")
	taToken := e.login(t, "ta001", "TaPass123!")
	if rec, resp := e.do(t, http.MethodGet, "/api/admin/users", taToken, nil); rec.Code != http.StatusForbidden || resp.Code != 40301 {
		t.Fatalf("TA 访问 ADMIN 专属用户管理应 403/40301，得到 %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.upload(t, "/api/admin/roster/import", taToken, "r.csv", []byte("学号,姓名\n1,甲\n")); rec.Code != http.StatusForbidden {
		t.Fatalf("TA 导入名册应 403，得到 %d", rec.Code)
	}
	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/users/%d/role", ta.ID), adminToken,
		map[string]string{"role": model.RoleStudent})
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("修改角色失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.do(t, http.MethodGet, "/api/user/me", taToken, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("改角色后旧 token 应失效，得到 %d", rec.Code)
	}
	taToken = e.login(t, "ta001", "TaPass123!")
	if rec, resp := e.do(t, http.MethodGet, "/api/admin/users", taToken, nil); rec.Code != http.StatusForbidden || resp.Code != 40301 {
		t.Fatalf("降为学生后访问管理员接口应 403/40301，得到 %d/%d", rec.Code, resp.Code)
	}

	// 学生自助组队写操作在 M1-2 装配，这里只验证管理员名册接口边界。
	studentToken = e.login(t, "1001", "StudentPass2!")
	if rec, _ := e.do(t, http.MethodGet, "/api/admin/roster", studentToken, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("学生访问名册应 403，得到 %d", rec.Code)
	}
	if rec, _ := e.upload(t, "/api/admin/roster/import", studentToken, "r.csv", []byte("学号,姓名\n1,甲\n")); rec.Code != http.StatusForbidden {
		t.Fatalf("学生导入名册应 403，得到 %d", rec.Code)
	}

	// 并发降权最后两名管理员，必须至少保留一名。
	rec, resp = e.do(t, http.MethodPost, "/api/admin/users", adminToken, map[string]any{
		"student_id": "admin002", "real_name": "管理员乙", "username": "admin002",
		"email": "", "password": "AdminPass789!", "role": model.RoleAdmin,
	})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("创建第二管理员失败: %d/%d", rec.Code, resp.Code)
	}
	var adminB service.UserSummaryDTO
	decodeData(t, resp, &adminB)
	adminAToken := e.login(t, "admin001", "AdminPass456!")
	adminBToken := e.login(t, "admin002", "AdminPass789!")

	start := make(chan struct{})
	results := make(chan int, 2)
	demote := func(token string, uid int64) {
		<-start
		rec := e.doRaw(http.MethodPut, fmt.Sprintf("/api/admin/users/%d/role", uid), token,
			map[string]string{"role": model.RoleStudent})
		results <- rec.Code
	}
	go demote(adminAToken, admin.ID)
	go demote(adminBToken, adminB.ID)
	close(start)
	first, second := <-results, <-results

	success, rejected := 0, 0
	for _, code := range []int{first, second} {
		switch code {
		case http.StatusOK:
			success++
		case http.StatusConflict:
			rejected++
		}
	}
	if success != 1 || rejected != 1 {
		t.Fatalf("并发降权应恰好 1 成功 1 冲突，得到 %d/%d", first, second)
	}
	if n := countAdmins(t, e.db); n != 1 {
		t.Fatalf("并发降权后应保留 1 名管理员，实际 %d", n)
	}
}

func with(base map[string]any, key string, value any) map[string]any {
	cp := make(map[string]any, len(base))
	for k, v := range base {
		cp[k] = v
	}
	cp[key] = value
	return cp
}
