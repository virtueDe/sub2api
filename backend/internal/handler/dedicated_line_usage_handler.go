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

func lineUsageUpload(c *gin.Context, preview bool) (service.LineUsageUpload, bool) {
	var in service.LineUsageUpload
	in.AdminID = lineSubject(c)
	if in.AdminID == 0 {
		return in, false
	}
	in.UserID = lineID(c)
	if in.UserID == 0 {
		return in, false
	}
	// Only one bounded part is held in RAM. Never spill unfiltered multipart
	// data to disk, and do not raise the global body limit for other routes.
	maxBody := int64(64 << 10)
	if preview {
		maxBody += service.LineUsageChunkBytes
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.Request.ParseMultipartForm(maxBody); err != nil {
		response.BadRequest(c, "CSV 分片上传失败，请刷新后重新选择文件")
		return in, false
	}
	form := c.Request.MultipartForm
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
	if !preview {
		if len(form.File) != 0 || in.PreviewToken == "" {
			response.BadRequest(c, "请使用已确认的专线使用记录预览")
			return in, false
		}
		return in, true
	}
	if len(form.File) != 1 || len(form.File["file"]) != 1 {
		response.BadRequest(c, "请仅上传一个专线 CSV 文件")
		return in, false
	}
	header := form.File["file"][0]
	if !strings.EqualFold(filepath.Ext(header.Filename), ".csv") || header.Size <= 0 || header.Size > service.LineUsageChunkBytes {
		response.BadRequest(c, "请选择非空的 CSV 文件并分片上传")
		return in, false
	}
	in.UploadID = c.PostForm("upload_id")
	in.TotalBytes, err = strconv.ParseInt(c.DefaultPostForm("total_bytes", strconv.FormatInt(header.Size, 10)), 10, 64)
	if err != nil || in.TotalBytes <= 0 || len(in.UploadID) > 64 {
		response.BadRequest(c, "CSV 分片参数无效")
		return in, false
	}
	in.Offset, err = strconv.ParseInt(c.DefaultPostForm("offset", "0"), 10, 64)
	if err != nil || in.Offset < 0 {
		response.BadRequest(c, "CSV 分片位置无效")
		return in, false
	}
	f, err := header.Open()
	if err != nil {
		response.BadRequest(c, "无法打开 CSV 文件")
		return in, false
	}
	defer func() { _ = f.Close() }()
	in.File = make([]byte, header.Size)
	_, err = io.ReadFull(f, in.File)
	if err != nil {
		response.BadRequest(c, "无法读取 CSV 文件")
		return in, false
	}
	return in, true
}

func (h *DedicatedLineHandler) AdminUsageDates(c *gin.Context) {
	userID := lineID(c)
	if userID == 0 {
		return
	}
	var query struct {
		LineID   int64 `form:"line_id" binding:"gt=0"`
		Revision int64 `form:"revision" binding:"gt=0"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		response.BadRequest(c, "请重新打开专线配置")
		return
	}
	dates, err := h.lines.AdminUsageDates(c.Request.Context(), userID, query.LineID, query.Revision)
	lineRespond(c, dates, err)
}

func (h *DedicatedLineHandler) PreviewUsage(c *gin.Context) {
	if !h.upload.TryLock() {
		response.Error(c, http.StatusTooManyRequests, "专线导入繁忙，请稍后重试")
		return
	}
	defer h.upload.Unlock()
	in, ok := lineUsageUpload(c, true)
	if !ok {
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.usage.preview")
	data, err := h.lines.PreviewUsage(c.Request.Context(), in)
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) ImportUsage(c *gin.Context) {
	in, ok := lineUsageUpload(c, false)
	if !ok {
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.usage.import")
	data, err := h.lines.StartUsageImport(c.Request.Context(), in)
	if err == nil {
		middleware.SetAuditExtra(c, map[string]any{"result": "queued", "event_id": data.UploadID})
	}
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) UsageImportStatus(c *gin.Context) {
	admin := lineSubject(c)
	if admin == 0 {
		return
	}
	user := lineID(c)
	if user == 0 {
		return
	}
	data, err := h.lines.UsageImportStatus(admin, user, c.Param("upload"))
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) DiscardUsagePreview(c *gin.Context) {
	admin := lineSubject(c)
	if admin == 0 {
		return
	}
	user := lineID(c)
	if user == 0 {
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.usage.discard")
	lineRespond(c, nil, h.lines.DiscardUsagePreview(admin, user, c.Param("upload")))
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
