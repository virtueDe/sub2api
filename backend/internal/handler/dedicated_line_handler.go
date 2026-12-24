package handler

import (
	"net/http"
	"strconv"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

type DedicatedLineHandler struct {
	lines  *service.DedicatedLineService
	upload sync.Mutex
}

func NewDedicatedLineHandler(lines *service.DedicatedLineService) *DedicatedLineHandler {
	return &DedicatedLineHandler{lines: lines}
}

func (h *DedicatedLineHandler) RequireAdmin(c *gin.Context) {
	role, _ := middleware.GetUserRoleFromContext(c)
	if role != service.RoleAdmin || adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Forbidden(c, "Administrator access required")
		c.Abort()
	}
}

func lineSubject(c *gin.Context) int64 {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "Authentication required")
		return 0
	}
	return subject.UserID
}

func lineID(c *gin.Context) int64 {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		response.BadRequest(c, "Invalid ID")
		return 0
	}
	return id
}

func lineBody(c *gin.Context, body any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(body); err != nil {
		response.BadRequest(c, "Invalid dedicated line request")
		return false
	}
	return true
}

func lineRespond(c *gin.Context, data any, err error) {
	c.Header("Cache-Control", "no-store")
	if !response.ErrorFrom(c, err) {
		response.Success(c, data)
	}
}

func (h *DedicatedLineHandler) Mine(c *gin.Context) {
	id := lineSubject(c)
	if id == 0 {
		return
	}
	view, err := h.lines.Mine(c.Request.Context(), id)
	lineRespond(c, view, err)
}

func (h *DedicatedLineHandler) BillingSummary(c *gin.Context) {
	id := lineSubject(c)
	if id == 0 {
		return
	}
	view, err := h.lines.BillingSummary(c.Request.Context(), id)
	lineRespond(c, view, err)
}

func (h *DedicatedLineHandler) MyBills(c *gin.Context) {
	userID := lineSubject(c)
	if userID == 0 {
		return
	}
	var query service.UserRunpayBillQuery
	if err := c.ShouldBindQuery(&query); err != nil {
		response.BadRequest(c, "Invalid bill query")
		return
	}
	view, err := h.lines.UserRunpayBills(c.Request.Context(), userID, query)
	lineRespond(c, view, err)
}

func (h *DedicatedLineHandler) Transfer(c *gin.Context) {
	var input struct {
		LineID   int64           `json:"line_id"`
		Revision int64           `json:"revision"`
		Balance  decimal.Decimal `json:"balance"`
	}
	id := lineSubject(c)
	if id == 0 || !lineBody(c, &input) {
		return
	}
	middleware.SetAuditAction(c, "user.dedicated_line.transfer")
	lineRespond(c, nil, h.lines.Transfer(c.Request.Context(), id, input.LineID, input.Revision, input.Balance))
}

func (h *DedicatedLineHandler) Admin(c *gin.Context) {
	id := lineID(c)
	if id == 0 {
		return
	}
	view, err := h.lines.Admin(c.Request.Context(), id)
	lineRespond(c, view, err)
}

func (h *DedicatedLineHandler) Bills(c *gin.Context) {
	userID := lineID(c)
	if userID == 0 {
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		response.BadRequest(c, "Invalid page")
		return
	}
	pageSize, err := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if err != nil || pageSize < 1 || pageSize > 100 {
		response.BadRequest(c, "Invalid page size")
		return
	}
	view, err := h.lines.RunpayBills(c.Request.Context(), userID, page, pageSize)
	lineRespond(c, view, err)
}

func (h *DedicatedLineHandler) SettleBill(c *gin.Context) {
	adminID := lineSubject(c)
	userID := lineID(c)
	billID, err := strconv.ParseInt(c.Param("billID"), 10, 64)
	if adminID == 0 || userID == 0 {
		return
	}
	if err != nil || billID < 1 {
		response.BadRequest(c, "Invalid bill ID")
		return
	}
	count, err := strconv.ParseInt(c.DefaultQuery("usage_count", "0"), 10, 64)
	if err != nil || count < 0 {
		response.BadRequest(c, "Invalid bill usage count")
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line.bill.settle")
	lineRespond(c, nil, h.lines.SettleRunpayBill(c.Request.Context(), userID, billID, adminID, count))
}

func (h *DedicatedLineHandler) Configure(c *gin.Context) {
	var input service.LineInput
	id := lineID(c)
	if id == 0 {
		return
	}
	// A configuration can contain a model price list, unlike the other actions.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "Invalid dedicated line configuration")
		return
	}
	save := c.Request.Method == http.MethodPut
	preview, err := h.lines.Configure(c.Request.Context(), id, input, save)
	lineRespond(c, preview, err)
}

func (h *DedicatedLineHandler) Models(c *gin.Context) {
	var input service.LineInput
	id := lineID(c)
	if id == 0 || !lineBody(c, &input) {
		return
	}
	models, err := h.lines.LineModels(c.Request.Context(), id, input)
	lineRespond(c, models, err)
}

func (h *DedicatedLineHandler) Disable(c *gin.Context) {
	var input struct {
		LineID   int64 `json:"line_id"`
		Revision int64 `json:"revision"`
	}
	id := lineID(c)
	if id == 0 || !lineBody(c, &input) {
		return
	}
	lineRespond(c, nil, h.lines.Disable(c.Request.Context(), id, input.LineID, input.Revision))
}

func (h *DedicatedLineHandler) Pending(c *gin.Context) {
	data, err := h.lines.Pending(c.Request.Context())
	lineRespond(c, data, err)
}

func (h *DedicatedLineHandler) Resolve(c *gin.Context) {
	adminID := lineSubject(c)
	if adminID == 0 {
		return
	}
	var input struct {
		Action string `json:"action"`
	}
	id := lineID(c)
	if id == 0 || !lineBody(c, &input) {
		return
	}
	if input.Action != "complete" && input.Action != "return" {
		response.BadRequest(c, "Invalid transfer action")
		return
	}
	middleware.SetAuditAction(c, "admin.dedicated_line."+input.Action)
	lineRespond(c, nil, h.lines.Resolve(c.Request.Context(), id, adminID, input.Action == "complete"))
}
