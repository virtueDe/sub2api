package handler

import (
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func lineUsageUpload(c *gin.Context) (service.LineUsageUpload, bool) {
	var in service.LineUsageUpload
	in.AdminID = lineSubject(c)
	if in.AdminID == 0 {
		return in, false
	}
	in.UserID = lineID(c)
	if in.UserID == 0 {
		return in, false
	}
	const maxBody = service.LineUsageMaxBytes + (64 << 10)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.Request.ParseMultipartForm(maxBody); err != nil {
		response.BadRequest(c, "请上传不超过 16 MB 的 CSV 文件")
		return in, false
	}
	form := c.Request.MultipartForm
	if len(form.File) != 1 || len(form.File["file"]) != 1 {
		response.BadRequest(c, "请仅上传一个专线 CSV 文件")
		return in, false
	}
	header := form.File["file"][0]
	if !strings.EqualFold(filepath.Ext(header.Filename), ".csv") || header.Size <= 0 || header.Size > service.LineUsageMaxBytes {
		response.BadRequest(c, "请选择非空的 CSV 文件，大小不超过 16 MB")
		return in, false
	}
	in.Start = c.PostForm("start")
	in.End = c.PostForm("end")
	in.PreviewToken = c.PostForm("preview_token")
	lineID, err := strconv.ParseInt(c.PostForm("line_id"), 10, 64)
	if err != nil || lineID <= 0 {
		response.BadRequest(c, "请重新选择专线")
		return in, false
	}
	in.LineID = lineID
	revision, err := strconv.ParseInt(c.PostForm("revision"), 10, 64)
	if err != nil || revision <= 0 {
		response.BadRequest(c, "请重新打开专线配置")
		return in, false
	}
	in.Revision = revision
	f, err := header.Open()
	if err != nil {
		response.BadRequest(c, "无法打开 CSV 文件")
		return in, false
	}
	defer func() { _ = f.Close() }()
	in.File, err = io.ReadAll(f)
	if err != nil {
		response.BadRequest(c, "无法读取 CSV 文件")
		return in, false
	}
	return in, true
}

func (h *DedicatedLineHandler) PreviewUsage(c *gin.Context) {
	in, ok := lineUsageUpload(c)
	if !ok {
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.usage.preview")
	data, err := h.lines.PreviewUsage(c.Request.Context(), in)
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) ImportUsage(c *gin.Context) {
	in, ok := lineUsageUpload(c)
	if !ok {
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.usage.import")
	data, err := h.lines.ImportUsage(c.Request.Context(), in)
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) UsageBatches(c *gin.Context) {
	id := lineSubject(c)
	if id == 0 {
		return
	}
	data, err := h.lines.UsageBatches(c.Request.Context(), id)
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) UsageRecords(c *gin.Context) {
	userID := lineSubject(c)
	if userID == 0 {
		return
	}
	batchID := lineID(c)
	if batchID == 0 {
		return
	}
	page, size := response.ParsePagination(c)
	c.Header("Cache-Control", "no-store")
	rows, total, err := h.lines.UsageRecords(c.Request.Context(), userID, batchID, page, size)
	if !response.ErrorFrom(c, err) {
		response.Paginated(c, rows, total, page, size)
	}
}
