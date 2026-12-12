package api

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// AdminTestUnitHandler 暴露评测规则单元管理与实验绑定接口。
type AdminTestUnitHandler struct {
	svc *service.TestUnitService
}

func (h *AdminTestUnitHandler) list(c *gin.Context) {
	items, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

func (h *AdminTestUnitHandler) create(c *gin.Context) {
	var in service.TestUnitInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	dto, err := h.svc.Create(c.Request.Context(), in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, dto)
}

func (h *AdminTestUnitHandler) update(c *gin.Context) {
	id, ok := parseTestUnitID(c)
	if !ok {
		return
	}
	var in service.TestUnitInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	dto, err := h.svc.Update(c.Request.Context(), id, in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, dto)
}

// bindExperiment 处理 PUT /api/admin/experiments/:id/test-unit。
// 必须显式传 test_unit_id（解绑传 null），字段缺失直接拒绝，避免误操作解绑实验。
func (h *AdminTestUnitHandler) bindExperiment(c *gin.Context) {
	experimentID, ok := parseExperimentID(c)
	if !ok {
		return
	}
	var in struct {
		TestUnitID json.RawMessage `json:"test_unit_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	if len(in.TestUnitID) == 0 {
		response.Fail(c, response.BadRequest("缺少 test_unit_id 字段，解绑请显式传 null"))
		return
	}
	var testUnitID *int64
	if strings.TrimSpace(string(in.TestUnitID)) != "null" {
		var id int64
		if err := json.Unmarshal(in.TestUnitID, &id); err != nil || id <= 0 {
			response.Fail(c, response.BadRequest("test_unit_id 不合法"))
			return
		}
		testUnitID = &id
	}
	if err := h.svc.BindExperiment(c.Request.Context(), experimentID, testUnitID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func parseTestUnitID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("评测规则 ID 不合法"))
		return 0, false
	}
	return id, true
}
