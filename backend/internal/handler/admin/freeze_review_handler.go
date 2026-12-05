package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type FreezeReviewHandler struct {
	service *service.FreezeReviewService
}

func NewFreezeReviewHandler(svc *service.FreezeReviewService) *FreezeReviewHandler {
	return &FreezeReviewHandler{service: svc}
}

func (h *FreezeReviewHandler) RequireAdmin(c *gin.Context) {
	role, _ := middleware.GetUserRoleFromContext(c)
	if role != service.RoleAdmin || adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
		response.Forbidden(c, "Freeze review requires administrator access")
		c.Abort()
	}
}

func (h *FreezeReviewHandler) List(c *gin.Context) {
	page, size := response.ParsePagination(c)
	params := pagination.PaginationParams{Page: page, PageSize: size}
	filter := service.FreezeReviewFilter{
		User: strings.TrimSpace(c.Query("user")), Status: c.Query("status"),
		Limit: params.Limit(), Offset: params.Offset(),
	}
	if utf8.RuneCountInString(filter.User) > 256 || strings.ContainsRune(filter.User, 0) {
		response.BadRequest(c, "Invalid user search")
		return
	}
	switch filter.Status {
	case "", service.FreezeReviewPending, service.FreezeReviewReleasing, service.FreezeReviewReleased:
	default:
		response.BadRequest(c, "Invalid release status")
		return
	}
	if value := c.Query("group_id"); value != "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid group ID")
			return
		}
		filter.GroupID = &id
	}
	for i, key := range []string{"start_date", "end_date"} {
		if value := c.Query(key); value != "" {
			day, err := timezone.ParseInUserLocation(time.DateOnly, value, c.Query("timezone"))
			if err != nil {
				response.BadRequest(c, "Invalid request date")
				return
			}
			if i == 0 {
				filter.From = &day
			} else {
				next := day.AddDate(0, 0, 1)
				filter.To = &next
			}
		}
	}
	if filter.From != nil && filter.To != nil && !filter.From.Before(*filter.To) {
		response.BadRequest(c, "Invalid date range")
		return
	}
	rows, total, err := h.service.List(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, rows, total, page, size)
}

func (h *FreezeReviewHandler) Groups(c *gin.Context) {
	groups, err := h.service.Groups(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, groups)
}

func (h *FreezeReviewHandler) Release(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "Authentication required")
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid freeze review ID")
		return
	}
	var input struct {
		Reason string `json:"reason"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "A valid release reason is required")
		return
	}
	middleware.SetAuditAction(c, "admin.freeze_review.release")
	if err := h.service.Release(c.Request.Context(), id, subject.UserID, input.Reason); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, nil)
}

func (h *FreezeReviewHandler) BatchRelease(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "Authentication required")
		return
	}
	var input struct {
		IDs    []int64 `json:"ids"`
		Reason string  `json:"reason"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "A valid list of IDs and release reason are required")
		return
	}
	middleware.SetAuditAction(c, "admin.freeze_review.batch_release")
	middleware.SetAuditExtra(c, map[string]any{"requested_count": len(input.IDs)})
	results, err := h.service.BatchRelease(c.Request.Context(), input.IDs, subject.UserID, input.Reason)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, results)
}
