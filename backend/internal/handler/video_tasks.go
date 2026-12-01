package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const videoTaskOriginalKey = "video_task_original"

func newTrackedVideoTask(c *gin.Context, key *service.APIKey, subscription *service.UserSubscription, model string, submittedAt time.Time, input service.VideoTaskInput) *service.VideoTask {
	requestID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
	if requestID == "" {
		requestID = uuid.NewString()
	}
	task := &service.VideoTask{
		UserID: key.UserID, APIKeyID: key.ID, GroupID: key.GroupID, Model: model, TaskID: requestID, SubmittedAt: submittedAt,
		Detail: &service.VideoTaskDetail{Original: input, Results: []string{}},
	}
	if key.User != nil {
		task.Owner = firstNonEmptyString(key.User.Username, key.User.Email)
	}
	if key.Group != nil {
		task.GroupName = key.Group.Name
	}
	if subscription != nil {
		task.SubscriptionID = &subscription.ID
	}
	return task
}

func acceptTrackedVideoTask(task *service.VideoTask, key string, unified bool, pending service.GrokVideoPendingBilling, observation service.VideoTaskObservation) {
	task.TaskID, task.TaskKey = service.DisplayVideoTaskID(task.Platform, key, unified), key
	task.BillingID = firstNonEmptyString(pending.VideoBillingSettlementID, service.StableGrokVideoBillingRequestID(key))
	// Diagnostic captures have their own bounded, opt-in retention.
	pending.Diagnostic = nil
	task.Snapshot = &pending
	task.Status, task.Progress, task.FinishedAt = observation.Status, observation.Progress, observation.FinishedAt
	if observation.ResultURLs != nil {
		task.Detail.Results = observation.ResultURLs
	}
	task.Detail.Failure = observation.Failure
	task.Detail.StoredResult = observation.StoredResult
}

func sameVideoTaskGroup(left, right *int64) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func sameVideoTaskSubscription(id *int64, subscription *service.UserSubscription) bool {
	if subscription == nil {
		return id == nil
	}
	return id != nil && *id == subscription.ID
}

func (h *OpenAIGatewayHandler) findTrackedVideoTask(ctx context.Context, userID, keyID int64, key string) (*service.VideoTask, error) {
	if h.videoTasks == nil || key == "" {
		return nil, nil
	}
	return h.videoTasks.FindByKey(ctx, userID, keyID, key)
}

func (h *OpenAIGatewayHandler) loadVideoTaskBilling(ctx context.Context, key string, userID, keyID int64) (*service.GrokVideoPendingBilling, error) {
	pending, cacheErr := h.gatewayService.LoadGrokVideoPendingBilling(ctx, key, userID, keyID)
	if pending != nil {
		return pending, nil
	}
	task, err := h.findTrackedVideoTask(ctx, userID, keyID, key)
	if task != nil {
		return task.Snapshot, nil
	}
	return nil, errors.Join(err, cacheErr)
}

func (h *OpenAIGatewayHandler) saveVideoObservation(ctx context.Context, log *zap.Logger, taskID int64, obs service.VideoTaskObservation) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status, err := h.videoTasks.Observe(ctx, taskID, obs)
	if err != nil {
		log.Warn("video_task.observe_failed", zap.Int64("video_task_id", taskID), zap.Error(err))
	}
	return status
}

func (h *OpenAIGatewayHandler) VideoTaskList(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		owner, ok := h.videoTaskOwner(c, admin)
		if !ok {
			return
		}
		page, size := response.ParsePagination(c)
		params := pagination.PaginationParams{Page: page, PageSize: size}
		filter := service.VideoTaskFilter{
			UserID: owner, Limit: params.Limit(), Offset: params.Offset(),
			TaskID: strings.TrimSpace(c.Query("task_id")), Model: strings.TrimSpace(c.Query("model")),
			Status: c.Query("status"),
		}
		switch filter.Status {
		case "", service.VideoTaskInProgress, service.VideoTaskSucceeded, service.VideoTaskFailed:
		default:
			response.BadRequest(c, "Invalid video task status")
			return
		}
		if group := c.Query("group_id"); group != "" {
			id, err := strconv.ParseInt(group, 10, 64)
			if err != nil || id <= 0 {
				response.BadRequest(c, "Invalid group ID")
				return
			}
			filter.GroupID = &id
		}
		for i, field := range []string{"start_date", "end_date"} {
			if date := c.Query(field); date != "" {
				day, err := timezone.ParseInUserLocation(time.DateOnly, date, c.Query("timezone"))
				if err != nil {
					response.BadRequest(c, "Invalid date")
					return
				}
				if i == 0 {
					filter.From = &day
				} else {
					day = day.AddDate(0, 0, 1)
					filter.To = &day
				}
			}
		}
		if filter.From != nil && filter.To != nil && !filter.From.Before(*filter.To) {
			response.BadRequest(c, "Invalid date range")
			return
		}
		tasks, total, err := h.videoTasks.List(c.Request.Context(), filter)
		if err != nil {
			videoTaskQueryError(c, err)
			return
		}
		response.Paginated(c, tasks, total, page, size)
	}
}

func (h *OpenAIGatewayHandler) VideoTaskOptions(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		owner, ok := h.videoTaskOwner(c, admin)
		if !ok {
			return
		}
		options, err := h.videoTasks.Options(c.Request.Context(), owner)
		if err != nil {
			videoTaskQueryError(c, err)
			return
		}
		response.Success(c, options)
	}
}

func (h *OpenAIGatewayHandler) VideoTaskDetail(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		task := h.loadPanelVideoTask(c, admin)
		if task == nil {
			return
		}
		if task.Detail != nil && task.Status == service.VideoTaskSucceeded && task.TaskKey != "" {
			endpoint, err := service.VideoTaskStatusEndpoint(task.Platform, task.TaskKey)
			task.CanDownload = err == nil && (endpoint.VideoProvider() == service.PlatformSora || endpoint.IsVideoAPIPassthrough() || endpoint == service.GrokMediaEndpointVideoStatus)
		}
		c.Header("Cache-Control", "no-store")
		response.Success(c, task)
	}
}

func (h *OpenAIGatewayHandler) loadPanelVideoTask(c *gin.Context, admin bool) *service.VideoTask {
	owner, ok := h.videoTaskOwner(c, admin)
	if !ok {
		return nil
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid video task ID")
		return nil
	}
	task, err := h.videoTasks.Find(c.Request.Context(), id, owner)
	if err != nil {
		videoTaskQueryError(c, err)
		return nil
	}
	if task == nil {
		response.NotFound(c, "Video task not found")
	}
	return task
}

func (h *OpenAIGatewayHandler) videoTaskOwner(c *gin.Context, admin bool) (*int64, bool) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "Authentication required")
		return nil, false
	}
	if admin {
		if adminaccess.RestrictedFromContext(c.Request.Context()) != nil {
			response.Forbidden(c, "Video tasks require administrator access")
			return nil, false
		}
	}
	if h == nil || h.videoTasks == nil {
		response.Error(c, http.StatusServiceUnavailable, "Video tasks are unavailable")
		return nil, false
	}
	if admin {
		return nil, true
	}
	return &subject.UserID, true
}

func videoTaskQueryError(c *gin.Context, err error) {
	requestLogger(c, "handler.video_tasks").Error("video_task.query_failed", zap.Error(err))
	response.InternalError(c, "Cannot load video tasks")
}
