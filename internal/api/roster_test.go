package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/xuri/excelize/v2"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

func TestRosterImportIdempotentAndRename(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "系统管理员", model.RoleAdmin, "AdminPass123!")
	token := e.login(t, "admin001", "AdminPass123!")

	csv := "学号,姓名\n1001,张三\n1001,张三\n1002, 李四 \n"
	rec, resp := e.upload(t, "/api/admin/roster/import", token, "roster.csv", []byte(csv))
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("首次导入失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var first service.RosterImportResult
	decodeData(t, resp, &first)
	if first.Total != 2 || first.Inserted != 2 || first.Updated != 0 || first.Unchanged != 0 {
		t.Fatalf("首次导入统计不正确: %+v", first)
	}

	rec, resp = e.upload(t, "/api/admin/roster/import", token, "roster.csv", []byte(csv))
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("重复导入失败: %d/%d", rec.Code, resp.Code)
	}
	var second service.RosterImportResult
	decodeData(t, resp, &second)
	if second.Inserted != 0 || second.Updated != 0 || second.Unchanged != 2 {
		t.Fatalf("重复导入应 updated=0/unchanged=2，实际 %+v", second)
	}

	// 注册后更名重导，名册与已注册用户需同步更正。
	rec, resp = e.do(t, http.MethodPost, "/api/auth/register", "", map[string]any{
		"student_id": "1001", "real_name": "张三", "username": "小张", "password": "Passw0rd!",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("注册失败: %d/%d", rec.Code, resp.Code)
	}
	renamed := "student_id,real_name\n1001,张三丰\n1002,李四\n"
	rec, resp = e.upload(t, "/api/admin/roster/import", token, "roster.csv", []byte(renamed))
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("更名导入失败: %d/%d", rec.Code, resp.Code)
	}
	var third service.RosterImportResult
	decodeData(t, resp, &third)
	if third.Updated != 1 || third.Unchanged != 1 || third.SyncedUsers != 1 {
		t.Fatalf("更名导入统计不正确: %+v", third)
	}
	var user model.User
	if err := e.db.Where("student_id = ?", "1001").First(&user).Error; err != nil {
		t.Fatal(err)
	}
	if user.RealName != "张三丰" {
		t.Fatalf("已注册用户真名未同步: %q", user.RealName)
	}

	// 同号异名必须在导入前拦截，并给出行号。
	conflict := "student_id,real_name\n1002,王五\n1002,李四\n"
	rec, resp = e.upload(t, "/api/admin/roster/import", token, "roster.csv", []byte(conflict))
	if rec.Code != http.StatusBadRequest || resp.Code != 40004 {
		t.Fatalf("同号异名应返回 400/40004，得到 %d/%d", rec.Code, resp.Code)
	}
	var details struct {
		RowErrors []service.RowError `json:"row_errors"`
	}
	if err := json.Unmarshal(resp.Details, &details); err != nil {
		t.Fatalf("解析 details 失败: %v (%s)", err, string(resp.Details))
	}
	if len(details.RowErrors) != 1 || details.RowErrors[0].Row != 3 {
		t.Fatalf("冲突行号不正确: %+v", details.RowErrors)
	}

	// XLSX 第一工作表可导入。
	f := excelize.NewFile()
	if err := f.SetSheetRow("Sheet1", "A1", &[]any{"student_id", "real_name"}); err != nil {
		t.Fatal(err)
	}
	if err := f.SetSheetRow("Sheet1", "A2", &[]any{"1003", "王五"}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	rec, resp = e.upload(t, "/api/admin/roster/import", token, "roster.xlsx", buf.Bytes())
	if rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("XLSX 导入失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var fourth service.RosterImportResult
	decodeData(t, resp, &fourth)
	if fourth.Inserted != 1 {
		t.Fatalf("XLSX 应新增 1 行，实际 %+v", fourth)
	}
}

func TestAdminCreateStudentSyncsRoster(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "系统管理员", model.RoleAdmin, "AdminPass123!")
	token := e.login(t, "admin001", "AdminPass123!")

	rec, resp := e.do(t, http.MethodPost, "/api/admin/users", token, map[string]any{
		"student_id": "3001", "real_name": "王五", "username": "王五",
		"email": "", "password": "Passw0rd!", "role": model.RoleStudent,
	})
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("手建学生失败: %d/%d", rec.Code, resp.Code)
	}
	var roster model.CourseRoster
	if err := e.db.Where("student_id = ?", "3001").First(&roster).Error; err != nil {
		t.Fatalf("手建学生未同步名册: %v", err)
	}

	rec, resp = e.do(t, http.MethodGet, "/api/admin/roster?keyword=3001", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("名册检索失败: %d", rec.Code)
	}
	var page service.Page[service.RosterEntryDTO]
	decodeData(t, resp, &page)
	if page.Total != 1 || !page.Items[0].Registered || page.Items[0].UserID == nil {
		t.Fatalf("名册注册状态不正确: %+v", page)
	}
}

func TestConcurrentRosterRenameAndRegister(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	oldName, newName := "张三", "张三丰"

	for i := range 5 {
		studentID := fmt.Sprintf("4%03d", i)
		seedRoster(t, e.db, studentID, oldName)

		var wg sync.WaitGroup
		var importErr, registerErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			csv := fmt.Sprintf("学号,姓名\n%s,%s\n", studentID, newName)
			_, importErr = e.adminSvc.ImportRoster(ctx, "roster.csv", strings.NewReader(csv))
		}()
		go func() {
			defer wg.Done()
			<-start
			_, registerErr = e.authSvc.Register(ctx, service.RegisterRequest{
				StudentID: studentID, RealName: oldName, Username: "小张", Password: "Passw0rd!",
			})
		}()
		close(start)
		wg.Wait()
		if importErr != nil {
			t.Fatalf("第 %d 轮导入失败: %v", i, importErr)
		}

		var roster model.CourseRoster
		if err := e.db.Where("student_id = ?", studentID).First(&roster).Error; err != nil {
			t.Fatal(err)
		}
		if roster.RealName != newName {
			t.Fatalf("第 %d 轮名册更名未生效: %q", i, roster.RealName)
		}
		var user model.User
		err := e.db.Where("student_id = ?", studentID).First(&user).Error
		if registerErr != nil {
			var appErr *response.AppError
			if !errors.As(registerErr, &appErr) || appErr.Code != response.CodeRosterMismatch {
				t.Fatalf("第 %d 轮注册失败原因不正确: %v", i, registerErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("第 %d 轮注册成功但查不到用户: %v", i, err)
		}
		if user.RealName != roster.RealName {
			t.Fatalf("第 %d 轮用户名册不一致: user=%q roster=%q", i, user.RealName, roster.RealName)
		}
	}
}
