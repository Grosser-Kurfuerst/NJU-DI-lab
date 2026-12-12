package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"njudilab/internal/model"
	"njudilab/internal/service"
)

func testUnitRule(score float64) map[string]any {
	return map[string]any{
		"check_id": "tables_nonempty_count",
		"title":    "离线表存在且非空核验",
		"score":    score,
		"sql":      "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary",
		"assertion": map[string]any{
			"op": "eq", "column": "cnt", "expected": 10,
		},
	}
}

func testUnitBody(score float64) map[string]any {
	return map[string]any{
		"description": "典型作业规则",
		"payload": map[string]any{
			"expected_tables": []string{"pri_cust_contact_info", "dm_v_tr_etc_mx"},
			"watermark_rule": map[string]any{
				"check_id": "wm_group_verify", "title": "Kafka 专属水印核验", "score": 10,
			},
			"online_rules": []any{testUnitRule(score)},
			"offline_slots_and_rules": map[string]any{
				"slots": []any{map[string]any{
					"slot_key": "tables_summary", "filename": "tables_summary.csv",
					"table_name": "tables_summary", "required": true, "max_rows": 500,
					"columns": []any{map[string]any{"name": "table_name", "type": "TEXT", "required": true}},
				}},
				"rules": []any{testUnitRule(score)},
			},
			"export_script_hint": "clickhouse-client --query 'SELECT ...'",
		},
	}
}

func (e *testEnv) createTestUnit(t *testing.T, token string, score float64) (service.TestUnitDTO, apiResp) {
	t.Helper()
	rec, resp := e.do(t, http.MethodPost, "/api/admin/test-units", token, testUnitBody(score))
	if rec.Code != http.StatusCreated || resp.Code != 0 {
		t.Fatalf("创建评测规则失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	var dto service.TestUnitDTO
	decodeData(t, resp, &dto)
	return dto, resp
}

func TestTestUnitAdminFlow(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	seedUser(t, e.db, "ta001", "助教", model.RoleTA, "TaPass123!")
	seedUser(t, e.db, "1001", "张三", model.RoleStudent, "StudentPass1!")
	adminToken := e.login(t, "admin001", "AdminPass123!")
	taToken := e.login(t, "ta001", "TaPass123!")
	studentToken := e.login(t, "1001", "StudentPass1!")

	// 仅 ADMIN 可管理规则单元。
	for _, token := range []string{taToken, studentToken} {
		if rec, _ := e.do(t, http.MethodGet, "/api/admin/test-units", token, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("非管理员读取规则应 403，得到 %d", rec.Code)
		}
		if rec, _ := e.do(t, http.MethodPost, "/api/admin/test-units", token, testUnitBody(20)); rec.Code != http.StatusForbidden {
			t.Fatalf("非管理员创建规则应 403，得到 %d", rec.Code)
		}
	}

	unit, created := e.createTestUnit(t, adminToken, 20)
	if unit.Version != 1 || unit.TotalScore != 30 {
		t.Fatalf("创建结果不正确: version=%d total=%v", unit.Version, unit.TotalScore)
	}
	if len(unit.BoundExperimentIDs) != 0 {
		t.Fatalf("新建规则不应绑定实验: %+v", unit.BoundExperimentIDs)
	}
	if !strings.Contains(string(created.Data), `"bound_experiment_ids":[]`) {
		t.Fatalf("未绑定时应返回空数组而非 null: %s", string(created.Data))
	}

	// 校验失败返回 400 且不改动版本。
	rec, resp := e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/test-units/%d", unit.ID), adminToken,
		map[string]any{"payload": map[string]any{"online_rules": []any{}}})
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("非法规则应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}
	if rec, _ := e.do(t, http.MethodPost, "/api/admin/test-units", adminToken, map[string]any{"payload": "bad"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，得到 %d", rec.Code)
	}
	if rec, _ := e.do(t, http.MethodPut, "/api/admin/test-units/999999", adminToken, testUnitBody(20)); rec.Code != http.StatusNotFound {
		t.Fatalf("更新不存在的规则应 404，得到 %d", rec.Code)
	}

	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "作业三", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 30, "manual_max_score": 40,
	})
	if exp.TestUnitID != nil {
		t.Fatalf("新建实验不应自带规则: %+v", exp.TestUnitID)
	}

	bindPath := fmt.Sprintf("/api/admin/experiments/%d/test-unit", exp.ID)
	if rec, resp := e.do(t, http.MethodPut, bindPath, adminToken, map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("绑定规则失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	// 规则列表回显绑定关系，实验详情对学生暴露 test_unit_id 但不含规则内容。
	rec, resp = e.do(t, http.MethodGet, "/api/admin/test-units", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("读取规则列表失败: %d", rec.Code)
	}
	var units []service.TestUnitDTO
	decodeData(t, resp, &units)
	if len(units) != 1 || len(units[0].BoundExperimentIDs) != 1 || units[0].BoundExperimentIDs[0] != exp.ID {
		t.Fatalf("规则列表绑定关系不正确: %+v", units)
	}
	rec, resp = e.do(t, http.MethodGet, fmt.Sprintf("/api/experiments/%d", exp.ID), studentToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("学生读取实验详情失败: %d", rec.Code)
	}
	var studentView service.ExperimentDetailDTO
	decodeData(t, resp, &studentView)
	if studentView.TestUnitID == nil || *studentView.TestUnitID != unit.ID {
		t.Fatalf("实验详情应返回 test_unit_id: %+v", studentView.TestUnitID)
	}

	// 已绑定后：满分不一致的规则更新与实验更新都被拒绝。
	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/test-units/%d", unit.ID), adminToken, testUnitBody(40))
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("已绑定实验不兼容的规则更新应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}
	var details struct {
		ConflictingExperimentIDs []int64 `json:"conflicting_experiment_ids"`
	}
	if err := decodeDetails(resp, &details); err != nil {
		t.Fatalf("冲突明细解析失败: %v", err)
	}
	if len(details.ConflictingExperimentIDs) != 1 || details.ConflictingExperimentIDs[0] != exp.ID {
		t.Fatalf("冲突明细应指明实验 %d，实际 %+v", exp.ID, details.ConflictingExperimentIDs)
	}

	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/experiments/%d", exp.ID), adminToken, map[string]any{
		"category": "阶段四", "title": "作业三", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 60, "manual_max_score": 40,
	})
	if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
		t.Fatalf("满分不兼容的实验更新应 400/40001，得到 %d/%d", rec.Code, resp.Code)
	}

	// 版本递增后旧快照仍保留原分值。
	rec, resp = e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/test-units/%d", unit.ID), adminToken, testUnitBody(20))
	if rec.Code != http.StatusOK {
		t.Fatalf("兼容的规则更新应成功: %d/%d", rec.Code, resp.Code)
	}
	var updated service.TestUnitDTO
	decodeData(t, resp, &updated)
	if updated.Version != 2 || updated.TotalScore != 30 {
		t.Fatalf("更新后版本/总分不正确: version=%d total=%v", updated.Version, updated.TotalScore)
	}
	var snapshotCount int64
	if err := e.db.Model(&model.TestUnitSnapshot{}).Where("test_unit_id = ?", unit.ID).Count(&snapshotCount).Error; err != nil {
		t.Fatal(err)
	}
	if snapshotCount != 2 {
		t.Fatalf("应保留 2 份快照，实际 %d", snapshotCount)
	}

	// 解绑后规则可自由提分。
	if rec, resp := e.do(t, http.MethodPut, bindPath, adminToken, map[string]any{"test_unit_id": nil}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("解绑失败: %d/%d", rec.Code, resp.Code)
	}
	if rec, resp := e.do(t, http.MethodPut, fmt.Sprintf("/api/admin/test-units/%d", unit.ID), adminToken, testUnitBody(40)); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("解绑后规则提分应成功: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}
	if rec, _ := e.do(t, http.MethodPut, bindPath, studentToken, map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("学生绑定规则应 403，得到 %d", rec.Code)
	}
}

// TestBindExperimentRequiresExplicitTestUnitID 校验字段缺失不得被当成解绑。
func TestBindExperimentRequiresExplicitTestUnitID(t *testing.T) {
	e := newTestEnv(t)
	seedUser(t, e.db, "admin001", "管理员", model.RoleAdmin, "AdminPass123!")
	adminToken := e.login(t, "admin001", "AdminPass123!")
	unit, _ := e.createTestUnit(t, adminToken, 20)
	exp := e.createExperiment(t, adminToken, map[string]any{
		"category": "阶段四", "title": "作业三", "eval_mode": model.EvalModeBoth,
		"auto_max_score": 30, "manual_max_score": 40,
	})

	bindPath := fmt.Sprintf("/api/admin/experiments/%d/test-unit", exp.ID)
	if rec, resp := e.do(t, http.MethodPut, bindPath, adminToken, map[string]any{"test_unit_id": unit.ID}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("显式绑定失败: %d/%d %s", rec.Code, resp.Code, resp.Message)
	}

	// 字段缺失或字段名错误一律拒绝，且不得改动已有绑定。
	for _, body := range []map[string]any{{}, {"test_unit": unit.ID}, {"test_unit_id": 0}, {"test_unit_id": "1"}} {
		rec, resp := e.do(t, http.MethodPut, bindPath, adminToken, body)
		if rec.Code != http.StatusBadRequest || resp.Code != 40001 {
			t.Fatalf("请求体 %v 应 400/40001，得到 %d/%d", body, rec.Code, resp.Code)
		}
		var current model.Experiment
		if err := e.db.First(&current, exp.ID).Error; err != nil {
			t.Fatal(err)
		}
		if current.TestUnitID == nil || *current.TestUnitID != unit.ID {
			t.Fatalf("请求体 %v 失败后不应改动绑定: %+v", body, current.TestUnitID)
		}
	}

	// 显式 null 才解绑。
	if rec, resp := e.do(t, http.MethodPut, bindPath, adminToken, map[string]any{"test_unit_id": nil}); rec.Code != http.StatusOK || resp.Code != 0 {
		t.Fatalf("显式 null 应解绑: %d/%d", rec.Code, resp.Code)
	}
	var unbound model.Experiment
	if err := e.db.First(&unbound, exp.ID).Error; err != nil {
		t.Fatal(err)
	}
	if unbound.TestUnitID != nil {
		t.Fatalf("显式 null 后应解绑，实际 %+v", unbound.TestUnitID)
	}
}

func decodeDetails(resp apiResp, target any) error {
	return json.Unmarshal(resp.Details, target)
}
