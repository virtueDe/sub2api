package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	videoTaskPollInterval = 15 * time.Second
	videoTaskPollRetry    = time.Minute
	videoTaskPollLimit    = 7 * 24 * time.Hour
)

type VideoTaskPoller struct {
	h             *OpenAIGatewayHandler
	accounts      service.AccountRepository
	groups        service.GroupRepository
	subscriptions *service.SubscriptionService
	cancel        context.CancelFunc
	wg            sync.WaitGroup
}

func StartVideoTaskPoller(h *OpenAIGatewayHandler, accounts service.AccountRepository, groups service.GroupRepository, subscriptions *service.SubscriptionService) {
	ctx, cancel := context.WithCancel(context.Background())
	p := &VideoTaskPoller{h: h, accounts: accounts, groups: groups, subscriptions: subscriptions, cancel: cancel}
	h.videoTaskPoller = p
	p.wg.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			if err := h.videoTasks.PruneDetails(ctx); err != nil && ctx.Err() == nil {
				logger.L().Warn("video_task.prune_failed", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	for range 4 {
		p.wg.Go(func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for ctx.Err() == nil {
				task, err := h.videoTasks.ClaimPoll(ctx)
				if err != nil && ctx.Err() == nil {
					logger.L().Warn("video_task.claim_failed", zap.Error(err))
				}
				if task != nil {
					p.run(ctx, task)
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}
}

func (h *OpenAIGatewayHandler) StopVideoTaskPoller() {
	if h == nil {
		return
	}
	if p := h.videoTaskPoller; p != nil {
		p.cancel()
		p.wg.Wait()
	}
}

func (p *VideoTaskPoller) run(parent context.Context, task *service.VideoTask) {
	ctx, cancel := context.WithTimeout(parent, 75*time.Second)
	defer cancel()
	ctx, release := httputil.WithRequestBodyMemoryScope(ctx)
	defer release()
	finished, cost, err := p.poll(ctx, task)
	if parent.Err() != nil {
		return
	}
	delay := videoTaskPollInterval
	if err != nil {
		logger.L().Warn("video_task.poll_failed", zap.Int64("video_task_id", task.ID), zap.Error(err))
		delay = videoTaskPollRetry
	}
	writeCtx, cancelWrite := context.WithTimeout(parent, 5*time.Second)
	defer cancelWrite()
	if err := p.h.videoTasks.EndPoll(writeCtx, task, finished, cost, delay); err != nil && parent.Err() == nil {
		logger.L().Warn("video_task.poll_update_failed", zap.Int64("video_task_id", task.ID), zap.Error(err))
	}
}

func (p *VideoTaskPoller) poll(ctx context.Context, task *service.VideoTask) (bool, *float64, error) {
	if task.Status == service.VideoTaskFailed {
		return p.releaseFailed(ctx, task)
	}
	if task.Status == service.VideoTaskSucceeded && task.ActualCost != nil {
		return true, task.ActualCost, nil
	}
	if time.Since(task.SubmittedAt) > videoTaskPollLimit {
		if task.Status == service.VideoTaskSucceeded {
			return true, nil, nil
		}
		now := time.Now()
		status, err := p.h.videoTasks.Observe(ctx, task.ID, service.VideoTaskObservation{
			Status: service.VideoTaskFailed, FinishedAt: &now, Failure: "Upstream status could not be confirmed within seven days",
		})
		if err != nil {
			return false, nil, err
		}
		if status != service.VideoTaskFailed {
			return false, nil, nil
		}
		return p.releaseFailed(ctx, task)
	}

	account, err := p.accounts.GetByID(ctx, task.AccountID)
	if err != nil {
		return false, nil, err
	}
	key, keyErr := p.loadKey(ctx, task)
	endpoint, err := service.VideoTaskStatusEndpoint(task.Platform, task.TaskKey)
	if err != nil {
		return false, nil, err
	}
	capture := service.VideoTaskCapture{BackgroundPoll: true}
	ctx = service.WithVideoTaskCapture(ctx, &capture)
	ctx = service.WithResolvedTargetPlatform(service.WithOpenAIProfitControlSuppressed(ctx), task.Platform)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	path := EndpointVideos
	if endpoint.IsSeedance() {
		path = EndpointSeedanceTasks
	}
	c.Request = httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	c.Set(service.VideoCaptureResponseContextKey, true)
	c.Set(service.VideoPendingContextKey, task.Snapshot)
	if key != nil {
		c.Set(string(middleware.ContextKeyAPIKey), key)
	}
	result, forwardErr := p.h.forwardTrackedVideoStatus(ctx, c, account, endpoint, task.TaskKey)
	observation := capture.Observation
	observation.ApplyResult(result)
	status := task.Status
	if observation.Status != "" || observation.Progress != nil || len(observation.ResultURLs) > 0 {
		status, err = p.h.videoTasks.Observe(ctx, task.ID, observation)
		if err != nil {
			return false, nil, err
		}
	}
	if status == service.VideoTaskFailed {
		return p.releaseFailed(ctx, task)
	}
	if status == service.VideoTaskSucceeded && result != nil && result.VideoCount > 0 {
		current, err := p.h.videoTasks.Find(ctx, task.ID, nil)
		if err != nil || current == nil {
			return false, nil, err
		}
		if current.ActualCost != nil {
			return true, current.ActualCost, nil
		}
	}
	if forwardErr != nil || status != service.VideoTaskSucceeded || result == nil || result.VideoCount <= 0 {
		return false, nil, forwardErr
	}
	if keyErr != nil {
		return false, nil, keyErr
	}
	var subscription *service.UserSubscription
	if task.SubscriptionID != nil {
		subscription, err = p.subscriptions.GetByID(ctx, *task.SubscriptionID)
		if err != nil {
			return false, nil, err
		}
	}
	subject := middleware.AuthSubject{UserID: task.UserID}
	log := logger.L().With(zap.Int64("video_task_id", task.ID))
	var bill *service.OpenAIForwardResult
	if endpoint == service.GrokMediaEndpointVideoStatus {
		bill = prepareGrokVideoCompletionBilling(ctx, p.h, log, key, subject, task.TaskKey, result)
	} else {
		bill = prepareProviderVideoBilling(ctx, p.h, key, subject, task.TaskKey, result)
	}
	if bill == nil {
		return false, nil, nil
	}
	if bill.VideoBillingSettlementID != "" {
		ctx = service.WithUsageSettlement(ctx, bill.VideoBillingSettlementID)
	}
	err = p.h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
		Result: bill, APIKey: key, User: key.User, Account: account, Subscription: subscription,
		InboundEndpoint: GetInboundEndpoint(c), UpstreamEndpoint: GetUpstreamEndpoint(c, task.Platform),
		RequestPayloadHash: service.HashUsageRequestPayload([]byte(task.TaskKey)),
		APIKeyService:      p.h.apiKeyService, QuotaPlatform: service.QuotaPlatform(ctx, key),
		ChannelUsageFields: service.ChannelUsageFields{OriginalModel: task.Model, ChannelMappedModel: bill.Model},
	})
	if err != nil {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return false, nil, errors.Join(err, p.h.gatewayService.ReleaseGrokVideoBilling(releaseCtx, task.TaskKey, task.UserID, task.APIKeyID))
	}
	if p.h.cfg != nil && p.h.cfg.RunMode == config.RunModeSimple {
		zero := 0.0
		return true, &zero, nil
	}
	current, err := p.h.videoTasks.Find(ctx, task.ID, nil)
	if err != nil || current == nil {
		return false, nil, err
	}
	return current.ActualCost != nil, current.ActualCost, nil
}

func (p *VideoTaskPoller) loadKey(ctx context.Context, task *service.VideoTask) (*service.APIKey, error) {
	key, err := p.h.apiKeyService.GetByID(ctx, task.APIKeyID)
	if err != nil {
		return nil, err
	}
	if key.User == nil || key.UserID != task.UserID {
		return nil, service.ErrAPIKeyNotFound
	}
	if !sameVideoTaskGroup(task.GroupID, key.GroupID) {
		key.GroupID, key.Group = task.GroupID, nil
		if task.GroupID != nil {
			key.Group, err = p.groups.GetByID(ctx, *task.GroupID)
			if err != nil {
				return nil, err
			}
		}
	}
	return key, nil
}

func (p *VideoTaskPoller) releaseFailed(ctx context.Context, task *service.VideoTask) (bool, *float64, error) {
	if task.Snapshot == nil || task.Snapshot.VideoBillingSettlementID == "" {
		return true, nil, nil
	}
	key := &service.APIKey{ID: task.APIKeyID, UserID: task.UserID, GroupID: task.GroupID}
	if task.SubscriptionID != nil {
		key.Group = &service.Group{SubscriptionType: service.SubscriptionTypeSubscription}
	}
	err := p.h.gatewayService.ReleaseVideoBillingReservation(ctx, task.Snapshot.VideoBillingSettlementID, key)
	return err == nil, nil, err
}

func (h *OpenAIGatewayHandler) forwardTrackedVideoStatus(ctx context.Context, c *gin.Context, account *service.Account, endpoint service.GrokMediaEndpoint, key string) (*service.OpenAIForwardResult, error) {
	switch {
	case endpoint == service.GrokMediaEndpointVideoStatus:
		return h.gatewayService.ForwardGrokMedia(ctx, c, account, endpoint, key, nil, "")
	case endpoint.IsVideoAPIPassthrough():
		return h.gatewayService.ForwardUnifiedVideoAPI(ctx, c, account, endpoint, key, nil, "")
	case endpoint.IsSeedance():
		return h.gatewayService.ForwardSeedance(ctx, c, account, endpoint, key, nil)
	default:
		return h.gatewayService.ForwardVideoProvider(ctx, c, account, endpoint, key, nil, "")
	}
}

func (h *OpenAIGatewayHandler) VideoTaskContent(admin bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		task := h.loadPanelVideoTask(c, admin)
		if task == nil {
			return
		}
		endpoint, downloadable := task.DownloadEndpoint(task.Detail != nil)
		if !downloadable || h.videoTaskPoller == nil {
			response.NotFound(c, "Video content is unavailable")
			return
		}
		ctx := c.Request.Context()
		c.Header("Cache-Control", "private, no-store")
		if c.Query("inline") == "1" {
			if served, err := h.gatewayService.ForwardStoredVideoTaskContent(c, task); served {
				if err != nil && !c.Writer.Written() {
					response.Error(c, http.StatusBadGateway, "Video content is unavailable")
				}
				return
			}
		}
		account, err := h.videoTaskPoller.accounts.GetByID(ctx, task.AccountID)
		if err != nil {
			response.NotFound(c, "Video content is unavailable")
			return
		}
		ctx, release := httputil.WithRequestBodyMemoryScope(ctx)
		defer release()
		if endpoint == service.GrokMediaEndpointVideoStatus {
			_, err = h.gatewayService.ForwardGrokMedia(ctx, c, account, service.GrokMediaEndpointVideoContent, task.TaskKey, nil, "")
		} else {
			_, err = h.gatewayService.ForwardProviderVideoContent(ctx, c, account, endpoint, task.TaskKey)
		}
		if err != nil && !c.Writer.Written() {
			response.Error(c, http.StatusBadGateway, "Video content is unavailable")
		}
	}
}
