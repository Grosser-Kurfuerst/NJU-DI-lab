package api

import (
	"github.com/gin-gonic/gin"

	"njudilab/internal/api/middleware"
	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

// GroupHandler 暴露学生侧小组接口。
type GroupHandler struct {
	svc *service.GroupService
}

func (h *GroupHandler) list(c *gin.Context) {
	onlyOpen := c.Query("only_open") == "true"
	items, err := h.svc.ListGroups(c.Request.Context(), onlyOpen)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

func (h *GroupHandler) my(c *gin.Context) {
	u := middleware.CurrentUser(c)
	group, err := h.svc.GetMyGroupByUser(c.Request.Context(), u.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, group)
}

func (h *GroupHandler) create(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	u := middleware.CurrentUser(c)
	group, err := h.svc.CreateGroup(c.Request.Context(), u.ID, req.Name)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, group)
}

func (h *GroupHandler) join(c *gin.Context) {
	var req struct {
		GroupID *int64 `json:"group_id"`
		GroupNo *int   `json:"group_no"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	var groupID *int64
	if req.GroupID != nil {
		v := *req.GroupID
		groupID = &v
	}
	var groupNo *int
	if req.GroupNo != nil {
		v := *req.GroupNo
		groupNo = &v
	}
	if (groupID == nil) == (groupNo == nil) {
		response.Fail(c, response.BadRequest("group_id 与 group_no 必须恰传一个"))
		return
	}
	u := middleware.CurrentUser(c)
	group, err := h.svc.JoinGroup(c.Request.Context(), u.ID, groupID, groupNo)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, group)
}

func (h *GroupHandler) leave(c *gin.Context) {
	u := middleware.CurrentUser(c)
	if err := h.svc.LeaveGroup(c.Request.Context(), u.ID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
