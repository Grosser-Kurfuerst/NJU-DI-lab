package api

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/model"
	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/probe"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// ExperimentHandler 暴露实验读取与数据源探活接口。
type ExperimentHandler struct {
	svc    *service.ExperimentService
	store  *filestore.Store
	groups *service.GroupService
	prober *probe.Prober
}

func (h *ExperimentHandler) list(c *gin.Context) {
	staff := isStaff(c)
	includeArchived := staff && c.Query("include_archived") == "true"
	items, err := h.svc.List(c.Request.Context(), c.Query("category"), includeArchived, staff)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

func (h *ExperimentHandler) get(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	detail, err := h.svc.Get(c.Request.Context(), id, isStaff(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, detail)
}

func (h *ExperimentHandler) pdf(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	rel, name, err := h.svc.PDFFile(c.Request.Context(), id, isStaff(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.serveFile(c, rel, name, true, "application/pdf")
}

func (h *ExperimentHandler) attachment(c *gin.Context) {
	id, ok := parseExperimentID(c)
	if !ok {
		return
	}
	rel, name, err := h.svc.AttachmentFile(c.Request.Context(), id, isStaff(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.serveFile(c, rel, name, false, "application/octet-stream")
}

func (h *ExperimentHandler) status(c *gin.Context) {
	items := h.prober.Snapshot()
	var groupNo *int
	var kafkaGroupID *string
	u := middleware.CurrentUser(c)
	group, err := h.groups.GetMyGroupByUser(c.Request.Context(), u.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	if group != nil {
		no := group.GroupNo
		groupNo = &no
		kafka := group.KafkaGroupID
		kafkaGroupID = &kafka
	}
	response.OK(c, gin.H{
		"hive":           items[0],
		"kafka":          items[1],
		"group_no":       groupNo,
		"kafka_group_id": kafkaGroupID,
	})
}

func (h *ExperimentHandler) serveFile(c *gin.Context, rel, name string, inline bool, contentType string) {
	serveStoredFile(c, h.store, rel, name, inline, contentType)
}

func isStaff(c *gin.Context) bool { return staffOf(middleware.CurrentUser(c)) }

// staffOf 判断该用户是否为助教或管理员。
func staffOf(u *model.User) bool {
	return u != nil && (u.Role == model.RoleTA || u.Role == model.RoleAdmin)
}

func parseExperimentID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("实验 ID 不合法"))
		return 0, false
	}
	return id, true
}
