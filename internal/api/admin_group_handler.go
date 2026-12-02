package api

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/response"
	"njudilab/internal/service"
)

const watermarkMaxBodyBytes = 4 << 20

// AdminGroupHandler 暴露助教/管理员小组管理接口。
type AdminGroupHandler struct {
	svc *service.GroupService
}

func (h *AdminGroupHandler) list(c *gin.Context) {
	var locked *bool
	if raw := c.Query("locked"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			response.Fail(c, response.BadRequest("locked 参数必须为布尔值"))
			return
		}
		locked = &v
	}
	result, err := h.svc.AdminListGroups(c.Request.Context(), c.Query("keyword"), locked,
		c.Query("include_candidates") == "true")
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *AdminGroupHandler) create(c *gin.Context) {
	var req struct {
		Name          string  `json:"name"`
		MemberUserIDs []int64 `json:"member_user_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	group, err := h.svc.AdminCreateGroup(c.Request.Context(), req.Name, req.MemberUserIDs)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, group)
}

func (h *AdminGroupHandler) moveMember(c *gin.Context) {
	var req struct {
		UserID        int64  `json:"user_id"`
		TargetGroupID *int64 `json:"target_group_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, response.BadRequest("请求体格式错误"))
		return
	}
	if req.UserID <= 0 {
		response.Fail(c, response.BadRequest("user_id 不合法"))
		return
	}
	if err := h.svc.AdminMoveMember(c.Request.Context(), req.UserID, req.TargetGroupID); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminGroupHandler) setLock(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	var req struct {
		Locked *bool `json:"locked"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Locked == nil {
		response.Fail(c, response.BadRequest("locked 字段必填"))
		return
	}
	group, err := h.svc.AdminSetLock(c.Request.Context(), id, *req.Locked)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, group)
}

func (h *AdminGroupHandler) delete(c *gin.Context) {
	id, ok := parsePathID(c)
	if !ok {
		return
	}
	if err := h.svc.AdminDeleteGroup(c.Request.Context(), id); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *AdminGroupHandler) importWatermarks(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, watermarkMaxBodyBytes)
	contentType := c.GetHeader("Content-Type")
	var entries []service.WatermarkEntry
	var err error
	if strings.HasPrefix(contentType, "multipart/form-data") {
		file, formErr := c.FormFile("file")
		if formErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(formErr, &maxErr) {
				response.Fail(c, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "水印文件超过大小上限"))
				return
			}
			response.Fail(c, response.BadRequest("缺少 file 文件字段"))
			return
		}
		f, formErr := file.Open()
		if formErr != nil {
			response.Fail(c, response.BadRequest("无法读取水印文件"))
			return
		}
		defer f.Close()
		entries, err = parseWatermarkCSV(f)
	} else {
		entries, err = parseWatermarkJSON(c.Request.Body)
	}
	if err != nil {
		response.Fail(c, err)
		return
	}
	if err := h.svc.ImportWatermarks(c.Request.Context(), entries); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func parsePathID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.Fail(c, response.BadRequest("小组 ID 不合法"))
		return 0, false
	}
	return id, true
}

func parseWatermarkJSON(r io.Reader) ([]service.WatermarkEntry, error) {
	var raw json.RawMessage
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(&raw); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, response.New(response.CodeFileTooLarge, http.StatusRequestEntityTooLarge, "水印数据超过大小上限")
		}
		return nil, response.BadRequest("水印 JSON 格式错误")
	}
	var entries []service.WatermarkEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, response.BadRequest("水印数据必须为 JSON 数组")
	}
	return entries, nil
}

func parseWatermarkCSV(r io.Reader) ([]service.WatermarkEntry, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, response.BadRequest("水印 CSV 为空或格式错误")
	}
	if len(header) < 2 {
		return nil, response.BadRequest("水印 CSV 表头至少需要 group_no 与 watermark 两列")
	}
	normalize := func(s string) string {
		s = strings.TrimPrefix(s, "\uFEFF")
		return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
	}
	if normalize(header[0]) != "group_no" || normalize(header[1]) != "watermark" {
		return nil, response.BadRequest("水印 CSV 表头必须为 group_no,watermark")
	}
	byGroup := make(map[int][]string)
	var order []int
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, response.BadRequest("水印 CSV 无法解析")
		}
		if len(record) < 2 {
			return nil, response.BadRequest("水印 CSV 行缺少列")
		}
		no, convErr := strconv.Atoi(strings.TrimSpace(record[0]))
		if convErr != nil || no <= 0 {
			return nil, response.BadRequest("水印 CSV 的 group_no 必须为正整数")
		}
		watermark := strings.TrimSpace(record[1])
		if watermark == "" {
			continue
		}
		if _, exists := byGroup[no]; !exists {
			order = append(order, no)
		}
		byGroup[no] = append(byGroup[no], watermark)
	}
	entries := make([]service.WatermarkEntry, 0, len(order))
	for _, no := range order {
		entries = append(entries, service.WatermarkEntry{GroupNo: no, Watermarks: byGroup[no]})
	}
	return entries, nil
}
