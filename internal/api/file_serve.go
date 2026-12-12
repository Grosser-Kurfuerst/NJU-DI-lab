package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"njudilab/internal/pkg/filestore"
	"njudilab/internal/pkg/response"
)

// serveStoredFile 输出受控文件内容，支持 Range 分段与中文文件名。
func serveStoredFile(c *gin.Context, store *filestore.Store, rel, name string, inline bool, contentType string) {
	f, info, err := store.Open(rel)
	if err != nil {
		if errors.Is(err, filestore.ErrFileNotFound) || errors.Is(err, filestore.ErrUnsafePath) {
			response.Fail(c, response.NotFound("文件不存在"))
			return
		}
		slog.Error("读取受控文件失败", "path", rel, "error", err)
		response.Fail(c, err)
		return
	}
	defer f.Close()
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", filestore.ContentDisposition(name, inline))
	c.Header("X-Content-Type-Options", "nosniff")
	http.ServeContent(c.Writer, c.Request, "", info.ModTime(), f)
}
