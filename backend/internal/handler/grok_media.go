package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagetiming"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// GrokImages handles xAI image generation/editing through Grok groups.
func (h *OpenAIGatewayHandler) GrokImages(c *gin.Context) {
	defer imagetiming.Begin(c, "image_request")()
	endpoint := service.GrokMediaEndpointImagesGenerations
	if strings.Contains(c.Request.URL.Path, "/images/edits") {
		endpoint = service.GrokMediaEndpointImagesEdits
	}
	h.handleGrokMedia(c, endpoint, "")
}

// GrokVideoGeneration handles xAI video generation through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoGeneration(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosGenerations, "")
}

// GrokVideoEdit handles asynchronous xAI video edits through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoEdit(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosEdits, "")
}

// GrokVideoExtension handles asynchronous xAI video extensions through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoExtension(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideosExtensions, "")
}

// GrokVideoStatus handles xAI video status retrieval through Grok groups.
func (h *OpenAIGatewayHandler) GrokVideoStatus(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoStatus, c.Param("request_id"))
}

// GrokVideoContent proxies downloadable video content through the task's upstream account.
func (h *OpenAIGatewayHandler) GrokVideoContent(c *gin.Context) {
	h.handleGrokMedia(c, service.GrokMediaEndpointVideoContent, c.Param("request_id"))
}

func (h *OpenAIGatewayHandler) handleGrokMedia(c *gin.Context, endpoint service.GrokMediaEndpoint, requestID string) {
	platform := service.PlatformGrok
	noAccountCode, noAccountMessage := "grok_media_no_eligible_account", "No eligible Grok media accounts"
	if endpoint.IsSeedance() {
		platform = service.PlatformOpenAI
		if videoGroupPlatform(c) == service.PlatformSeedance || c.GetBool(service.VideoUnifiedContextKey) {
			platform = service.PlatformSeedance
		}
		noAccountCode, noAccountMessage = "seedance_no_eligible_account", "No eligible Seedance accounts"
	}
	if endpoint.VideoProvider() != "" {
		platform = endpoint.VideoProvider()
		noAccountCode, noAccountMessage = "video_no_eligible_account", "No eligible video accounts"
	}
	if endpoint.IsSeedance() || endpoint.VideoProvider() != "" {
		c.Set(service.VideoCaptureResponseContextKey, true)
	}
	streamStarted := false
	defer h.recoverResponsesPanic(c, &streamStarted)

	requestStart := time.Now()
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}

	reqLog := requestLogger(
		c,
		"handler.openai_gateway.grok_media",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
		zap.String("endpoint", string(endpoint)),
	)
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}
	if !endpoint.IsVideoLookupRequest() && (endpoint.IsSeedance() || endpoint.VideoProvider() != "") {
		c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), platform))
	}

	var body []byte
	var err error
	if endpoint.RequiresRequestBody() {
		readTiming := imagetiming.Start(c.Request.Context(), "request_body_read")
		body, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		readTiming.End(err, zap.Int("body_bytes", len(body)))
		if err != nil {
			if handleRequestBodyReadError(c, reqLog, err) {
				return
			}
			status, message := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", message)
			return
		}
		if len(body) == 0 {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
			return
		}
	}

	switch {
	case c.GetBool(service.VideoUnifiedContextKey) && endpoint.IsGenerationRequest():
		// ProviderVideos already captured the original request.
	case isGrokVideoCreateEndpoint(endpoint), endpoint.IsVideoLookupRequest():
		c.Request = c.Request.WithContext(service.WithVideoDiagnosticCapture(c.Request.Context(), apiKey.UserID, c.GetHeader("Content-Type"), body))
	default:
		defer beginImageGenerationCapture(c, body)()
	}
	contentType := c.GetHeader("Content-Type")
	quoteOnly := isGrokVideoCreateEndpoint(endpoint) && c.Query("quote") == "true"
	unifiedCreate := c.GetBool(service.VideoUnifiedContextKey) && endpoint.IsGenerationRequest()
	var originalVideoInput service.VideoTaskInput
	if h.videoTasks != nil && isGrokVideoCreateEndpoint(endpoint) && !quoteOnly {
		if value, ok := c.Get(videoTaskOriginalKey); ok {
			originalVideoInput, _ = value.(service.VideoTaskInput)
		} else {
			originalVideoInput = service.ParseVideoTaskInput(contentType, body)
		}
	}
	nativeVideoCreate := !unifiedCreate && (endpoint == service.SeedanceEndpointCreate || endpoint.IsProviderVideoCreate())
	var referenceResolution string
	if nativeVideoCreate {
		resolution, resolutionErr := service.RequestVideoResolution(c, endpoint, body, contentType)
		if resolutionErr != nil {
			h.errorResponse(c, 400, "invalid_request_error", resolutionErr.Error())
			return
		}
		referenceResolution = resolution
		c.Request = c.Request.WithContext(service.WithVideoRequestedResolution(c.Request.Context(), resolution))
	}
	parseTiming := imagetiming.Start(c.Request.Context(), "request_parse")
	requestInfo := service.ParseGrokMediaRequest(contentType, body)
	parseTiming.End(nil)
	if unifiedCreate {
		requestInfo, err = service.ParseVideoAPIRoutingRequest(contentType, body)
		if err != nil {
			h.errorResponse(c, 400, "invalid_request_error", err.Error())
			return
		}
		c.Request = c.Request.WithContext(service.WithVideoRequestedResolution(c.Request.Context(), requestInfo.Resolution))
	}
	if !unifiedCreate && endpoint == service.SeedanceEndpointCreate {
		requestInfo, err = service.ParseSeedanceRequest(body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	}
	if endpoint.IsProviderVideoCreate() {
		if !unifiedCreate {
			requestInfo, err = service.ParseVideoProviderRoutingRequest(endpoint, contentType, body)
			if err != nil {
				h.errorResponse(c, 400, "invalid_request_error", err.Error())
				return
			}
		}
		if !h.gatewayService.VideoProviderPricingConfigured(c.Request.Context(), apiKey, requestInfo.Model) {
			h.errorResponse(c, 400, "video_pricing_required", "Configure per-request or per-second video pricing for this model before submitting tasks")
			return
		}
	}
	requestModel := requestInfo.Model
	routingModel := service.NormalizeGrokMediaModelForEndpoint(endpoint, requestModel, requestInfo.HasInputImage())
	if endpoint.IsGenerationRequest() && strings.TrimSpace(requestModel) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if endpoint.IsVideoLookupRequest() && strings.TrimSpace(requestID) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "request_id is required")
		return
	}

	boundLookupAccountID := int64(0)
	var tracked *service.VideoTask
	if endpoint.IsVideoLookupRequest() {
		var trackErr error
		tracked, trackErr = h.findTrackedVideoTask(c.Request.Context(), subject.UserID, apiKey.ID, requestID)
		if tracked != nil && sameVideoTaskGroup(tracked.GroupID, apiKey.GroupID) {
			boundLookupAccountID = tracked.AccountID
		} else {
			boundLookupAccountID, err = h.gatewayService.ResolveGrokMediaVideoRequestAccount(
				c.Request.Context(), apiKey.GroupID, requestID, subject.UserID, apiKey.ID,
			)
		}
		if trackErr != nil {
			reqLog.Warn("video_task.lookup_failed", zap.Error(trackErr))
		}
		if err != nil || boundLookupAccountID <= 0 {
			reqLog.Info("grok_media.video_lookup_owner_binding_missing", zap.Error(err))
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}
		if endpoint.IsSeedance() || endpoint.VideoProvider() != "" || c.GetBool(service.VideoUnifiedContextKey) {
			pending, loadErr := h.loadVideoTaskBilling(c.Request.Context(), requestID, subject.UserID, apiKey.ID)
			if loadErr != nil {
				h.errorResponse(c, 503, "video_task_storage_error", "Cannot load video task")
				return
			}
			if pending == nil {
				h.errorResponse(c, 404, "not_found_error", "Video request not found")
				return
			}
			c.Set(service.VideoPendingContextKey, pending)
			service.RestoreVideoDiagnosticSnapshot(c.Request.Context(), pending.Diagnostic)
		} else if service.HasVideoDiagnosticCapture(c.Request.Context()) {
			pending, loadErr := h.loadVideoTaskBilling(c.Request.Context(), requestID, subject.UserID, apiKey.ID)
			if loadErr != nil {
				reqLog.Warn("grok_media.video_diagnostic_load_failed", zap.Error(loadErr))
			} else if pending != nil {
				service.RestoreVideoDiagnosticSnapshot(c.Request.Context(), pending.Diagnostic)
			}
		}
		if endpoint.IsSeedance() && apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
			boundPlatform, lookupErr := h.gatewayService.BoundVideoAccountPlatform(c.Request.Context(), boundLookupAccountID)
			if lookupErr != nil || (boundPlatform != service.PlatformSeedance && boundPlatform != service.PlatformOpenAI) {
				h.errorResponse(c, 404, "not_found_error", "Video request not found")
				return
			}
			platform = boundPlatform
		}
	}
	if endpoint.IsSeedance() || endpoint.VideoProvider() != "" {
		c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), platform))
	}

	reqLog = reqLog.With(zap.String("model", requestModel))
	setOpsRequestContext(c, requestModel, false)
	setOpsEndpointContext(c, "", int16(service.RequestTypeSync))

	if endpoint.IsGenerationRequest() {
		if !service.GroupAllowsImageGeneration(apiKey.Group) {
			h.errorResponse(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
			return
		}
		{
			decision := h.checkSecurityAuditLazy(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, requestModel, len(body), requestInfo.ModerationBodyWithImages, !quoteOnly)
			if decision != nil && !decision.AllowNextStage {
				h.openAISecurityAuditError(c, decision)
				return
			}
		}
	}
	if !nativeVideoCreate {
		referenceResolution = requestInfo.Resolution
	}
	if quoteOnly {
		estimate := grokMediaInflightEstimate(endpoint, routingModel, requestInfo, body)
		h.quoteVideoRequest(c, apiKey, endpoint, requestModel, referenceResolution, estimate, body, contentType, unifiedCreate)
		return
	}
	if endpoint.IsGenerationRequest() {
		imageSlotTiming := imagetiming.Start(c.Request.Context(), "image_slot_wait")
		imageReleaseFunc, acquired := h.acquireImageGenerationSlot(c, streamStarted)
		imageSlotTiming.End(nil, zap.Bool("acquired", acquired))
		if !acquired {
			return
		}
		if imageReleaseFunc != nil {
			defer imageReleaseFunc()
		}
	}

	if h.errorPassthroughService != nil {
		service.BindErrorPassthroughService(c, h.errorPassthroughService)
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	userSlotTiming := imagetiming.Start(c.Request.Context(), "user_slot_wait")
	userReleaseFunc, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
	userSlotTiming.End(nil, zap.Bool("acquired", acquired))
	if !acquired {
		return
	}
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	if quotaPlatform == "" {
		quotaPlatform = platform
	}
	if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, quotaPlatform); err != nil {
		reqLog.Info("grok_media.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := billingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	// 余额模式在途预留（与计费同口径估算；计费任务扣减余额缓存后才释放）。
	estimate := grokMediaInflightEstimate(endpoint, routingModel, requestInfo, body)
	if isGrokVideoCreateEndpoint(endpoint) {
		estimate.ReferenceVideoBilling = h.gatewayService.VideoReferenceTariff(c.Request.Context(), apiKey, clientRequestedModel(c, requestModel), requestModel, !endpoint.IsSeedance() && !endpoint.IsProviderVideoCreate(), referenceResolution)
		if estimate.ReferenceVideoBilling != nil {
			body, contentType, err = h.gatewayService.MeasureVideoReferences(c.Request.Context(), estimate.ReferenceVideoBilling, body, contentType, unifiedCreate, false)
			if err != nil {
				if middleware2.RejectRequestBodyMemoryOverload(c, err) {
					return
				}
				h.errorResponse(c, http.StatusBadRequest, "invalid_reference_video", err.Error())
				return
			}
			if unifiedCreate {
				service.SetMeteredUnifiedVideoInput(c, body, contentType, estimate.ReferenceVideoBilling)
			}
			completeVideoReferenceEstimate(endpoint, &estimate)
			c.Set(service.VideoCaptureResponseContextKey, true)
		}
	}
	inflightDone, inflightErr := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, estimate)
	if inflightErr != nil {
		status, code, message, retryAfter := billingErrorDetails(inflightErr)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	defer inflightDone()

	sessionSeed := body
	if len(sessionSeed) == 0 && strings.TrimSpace(requestID) != "" {
		sessionSeed = []byte(requestID)
	}
	sessionHash := h.gatewayService.GenerateExplicitSessionHash(c, sessionSeed)
	if endpoint.IsVideoLookupRequest() {
		sessionHash = service.GrokMediaVideoRequestSessionHash(requestID, subject.UserID, apiKey.ID)
	}
	// Grok 媒体（图片/视频生成与视频查询）按媒体倍率计费，不在 token 利润门
	// 范围内：显式豁免，防止 service 层防御性装门按文本 D 误过滤媒体请求，
	// 也防止已计费的在途视频任务因绑定账号被门排除而查询返回伪 404。
	requestCtx := service.WithOpenAIProfitControlSuppressed(c.Request.Context())
	if apiKey.Group != nil && apiKey.Group.Platform == service.PlatformComposite {
		requestCtx = service.WithResolvedTargetPlatform(service.WithoutCompositeRouteContext(requestCtx), platform)
	}
	var task *service.VideoTask
	var captured service.VideoTaskCapture
	var taskAccepted bool
	var submitFailure string
	if h.videoTasks != nil && isGrokVideoCreateEndpoint(endpoint) {
		estimateForDisplay := estimate
		completeVideoReferenceEstimate(endpoint, &estimateForDisplay)
		task = newTrackedVideoTask(c, apiKey, subscription, clientRequestedModel(c, requestModel), requestStart, originalVideoInput)
		if cost, priced := h.gatewayService.EstimateInflightReservation(requestCtx, apiKey, estimateForDisplay); priced {
			cost = service.QuantizeUsageBillingAmount(cost)
			task.EstimatedCost = &cost
		}
		c.Set(service.VideoCaptureResponseContextKey, true)
		defer func() {
			if task.ID > 0 && !taskAccepted {
				now := time.Now()
				h.saveVideoObservation(requestCtx, reqLog, task.ID, service.VideoTaskObservation{
					Status: service.VideoTaskFailed, FinishedAt: &now, UnconfirmedSubmission: true,
					Failure: firstNonEmptyString(submitFailure, "Upstream did not return a video task ID"),
				})
			}
		}()
	}
	if h.videoTasks != nil && (task != nil || endpoint.IsVideoLookupRequest()) {
		requestCtx = service.WithVideoTaskCapture(requestCtx, &captured)
		c.Request = c.Request.WithContext(service.WithVideoTaskCapture(c.Request.Context(), &captured))
	}
	profitVetoCount := 0
	failedAccountIDs := make(map[int64]struct{})
	sameAccountRetryCount := make(map[int64]int)
	var lastFailoverErr *service.UpstreamFailoverError
	var oauth429FailoverState service.OpenAIOAuth429FailoverState
	mediaEligibilityRejected := false
	switchCount := 0
	videoCreateStartedAt := ""
	if isGrokVideoCreateEndpoint(endpoint) {
		videoCreateStartedAt = service.GrokVideoPendingCreatedAtNow()
	}
	maxAccountSwitches := h.maxAccountSwitches
	if maxAccountSwitches <= 0 {
		maxAccountSwitches = 3
	}
	routingStart := time.Now()
	requiredCapability := grokMediaRequiredCapability(endpoint)
	var accountReleaseFunc func()
	releaseAccount := func() {
		if accountReleaseFunc != nil {
			accountReleaseFunc()
			accountReleaseFunc = nil
		}
	}
	defer releaseAccount()

	for {
		releaseAccount()
		if failoverClientGone(c) {
			return
		}
		selectionTiming := imagetiming.Start(c.Request.Context(), "account_select")
		var selection *service.AccountSelectionResult
		var scheduleDecision service.OpenAIAccountScheduleDecision
		if boundLookupAccountID > 0 {
			selection, scheduleDecision, err = h.gatewayService.SelectMediaVideoRequestAccount(
				requestCtx, apiKey.GroupID, sessionHash, boundLookupAccountID, routingModel, platform,
			)
		} else {
			selection, scheduleDecision, err = h.gatewayService.SelectAccountWithSchedulerForCapability(
				requestCtx,
				apiKey.GroupID,
				"",
				sessionHash,
				routingModel,
				failedAccountIDs,
				service.OpenAIUpstreamTransportHTTPSSE,
				requiredCapability,
				false,
				false,
				false,
				platform,
			)
		}
		selectionTiming.End(err)
		// Own an eagerly acquired slot before any rejection or eligibility probe.
		// Forwarding takes over the same once-only release after admission.
		if selection != nil && selection.Acquired {
			selection.ReleaseFunc = wrapReleaseOnDone(requestCtx, selection.ReleaseFunc)
			accountReleaseFunc = selection.ReleaseFunc
		}
		if err != nil {
			if failoverClientGone(c) {
				reqLog.Info("grok_media.account_select_aborted_client_disconnected", zap.Error(err))
				return
			}
			if endpoint.IsGenerationRequest() && errors.Is(err, service.ErrNoAvailableAccounts) {
				if routeErr := h.gatewayService.VideoResolutionRoutingError(requestCtx, apiKey.GroupID, platform, routingModel); routeErr != nil {
					h.errorResponse(c, 400, "invalid_request_error", routeErr.Error())
					return
				}
			}
			if boundLookupAccountID > 0 && errors.Is(err, service.ErrNoAvailableAccounts) {
				h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
				return
			}
			reqLog.Warn("grok_media.account_select_failed",
				zap.Error(err),
				zap.Int("excluded_account_count", len(failedAccountIDs)),
			)
			if endpoint.IsGenerationRequest() && errors.Is(err, service.ErrNoAvailableAccounts) &&
				(len(failedAccountIDs) == 0 || (mediaEligibilityRejected && lastFailoverErr == nil)) {
				markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			if len(failedAccountIDs) == 0 {
				cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, requestModel, routingModel, platform)
				if !cls.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
				return
			}
			if lastFailoverErr != nil {
				h.handleFailoverExhausted(c, lastFailoverErr, false)
			} else {
				h.errorResponse(c, http.StatusBadGateway, "api_error", "Upstream request failed")
			}
			return
		}
		if selection == nil || selection.Account == nil {
			if endpoint.IsGenerationRequest() {
				markOpsRoutingCapacityLimited(c)
				h.errorResponse(c, http.StatusServiceUnavailable, noAccountCode, noAccountMessage)
				return
			}
			cls := classifyNoAccountErrorFromGin(c, h.gatewayService, apiKey, requestModel, routingModel, platform)
			if !cls.ModelNotFound {
				markOpsRoutingCapacityLimited(c)
			}
			h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		if failoverClientGone(c) {
			return
		}
		if boundLookupAccountID > 0 && selection.Account.ID != boundLookupAccountID {
			reqLog.Warn("grok_media.video_lookup_bound_account_unavailable",
				zap.Int64("bound_account_id", boundLookupAccountID),
				zap.Int64("selected_account_id", selection.Account.ID),
			)
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Video request not found")
			return
		}

		reqLog.Debug("grok_media.account_schedule_decision",
			zap.String("layer", scheduleDecision.Layer),
			zap.Bool("sticky_session_hit", scheduleDecision.StickySessionHit),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
			zap.Int("top_k", scheduleDecision.TopK),
			zap.Int64("latency_ms", scheduleDecision.LatencyMs),
			zap.Float64("load_skew", scheduleDecision.LoadSkew),
		)

		account := selection.Account
		if unifiedCreate && account.UsesVideoAPIPassthrough() {
			if pricingErr := h.gatewayService.ValidateVideoAPIPassthroughPricing(requestCtx, apiKey, account, requestInfo); pricingErr != nil {
				h.errorResponse(c, 400, "video_pricing_required", pricingErr.Error())
				return
			}
		}
		if nativeVideoCreate {
			if routeErr := service.ValidateSelectedVideoResolution(requestCtx, account, requestInfo, endpoint.IsSeedance()); routeErr != nil {
				h.errorResponse(c, 400, "invalid_request_error", routeErr.Error())
				return
			}
		}
		if endpoint.IsGenerationRequest() && !endpoint.IsSeedance() && endpoint.VideoProvider() == "" {
			eligible, eligibilityReason, eligibilityErr := h.ensureGrokMediaAccountEligibility(requestCtx, account)
			if !eligible {
				releaseAccount()
				mediaEligibilityRejected = true
				failedAccountIDs[account.ID] = struct{}{}
				reqLog.Warn("grok_media.account_eligibility_rejected",
					zap.Int64("account_id", account.ID),
					zap.String("reason", eligibilityReason),
					zap.Bool("probe_failed", eligibilityErr != nil),
				)
				if switchCount >= maxAccountSwitches {
					markOpsRoutingCapacityLimited(c)
					h.errorResponse(c, http.StatusServiceUnavailable, "grok_media_no_eligible_account", "No eligible Grok media accounts")
					return
				}
				switchCount++
				continue
			}
		}
		if failoverClientGone(c) {
			return
		}
		if rejectSelectedAccountIfModerated(c, account.ID, releaseAccount, h.openAISecurityAuditError) {
			return
		}
		sessionHash = ensureOpenAIPoolModeSessionHash(sessionHash, account)
		setOpsSelectedAccount(c, account.ID, account.Platform)

		admissionSessionHash := sessionHash
		if boundLookupAccountID > 0 {
			// Waiting must not replace the video ownership TTL with text sticky TTL.
			admissionSessionHash = ""
		}
		var slotResult openAISlotAcquireResult
		accountReleaseFunc, slotResult = h.acquireResponsesAccountSlot(c, apiKey.GroupID, admissionSessionHash, selection, false, &streamStarted, reqLog)
		if slotResult == openAISlotAcquireProfitVetoed {
			// 媒体路径已显式豁免利润门（suppress 标记），此分支仅防御性兜底，
			// 同样受否决上限约束。
			if !recordOpenAIProfitVeto(failedAccountIDs, account.ID, &profitVetoCount) {
				h.handleOpenAIProfitVetoExhausted(c, streamStarted, reqLog, profitVetoCount)
				return
			}
			continue
		}
		if slotResult != openAISlotAcquireOK {
			return
		}

		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())
		forwardStart := time.Now()
		writerSizeBeforeForward := c.Writer.Size()
		if task != nil {
			captured.Observation = service.VideoTaskObservation{}
			captured.Dispatch = func(ctx context.Context, input service.VideoTaskInput, parameters service.VideoTaskParameters) error {
				submitFailure = ""
				task.AccountID, task.Platform = account.ID, account.Platform
				task.Detail.Upstream = input
				task.Detail.UpstreamParameters = parameters
				task.BillingID = service.UsageSettlementFromContext(ctx)
				if task.ID > 0 {
					return h.videoTasks.UpdateDispatch(ctx, task)
				}
				id, err := h.videoTasks.Create(ctx, task)
				if err != nil {
					reqLog.Error("video_task.create_failed", zap.Error(err))
					return errors.New("cannot record video submission")
				}
				task.ID = id
				return nil
			}
		}
		result, err := func() (*service.OpenAIForwardResult, error) {
			defer releaseAccount()
			if c.GetBool("video_download") {
				return h.gatewayService.ForwardProviderVideoContent(requestCtx, c, account, endpoint, requestID)
			}
			if unifiedCreate || endpoint.IsVideoAPIPassthrough() {
				return h.gatewayService.ForwardUnifiedVideoAPI(requestCtx, c, account, endpoint, requestID, body, contentType)
			}
			if endpoint.IsSeedance() {
				return h.gatewayService.ForwardSeedance(requestCtx, c, account, endpoint, requestID, body)
			}
			if endpoint.VideoProvider() != "" {
				return h.gatewayService.ForwardVideoProvider(requestCtx, c, account, endpoint, requestID, body, contentType)
			}
			return h.gatewayService.ForwardGrokMedia(requestCtx, c, account, endpoint, requestID, body, contentType)
		}()
		canBillVideo := true
		if tracked != nil {
			observation := captured.Observation
			observation.ApplyResult(result)
			if observation.Status != "" || observation.Progress != nil || len(observation.ResultURLs) > 0 {
				status := h.saveVideoObservation(requestCtx, reqLog, tracked.ID, observation)
				canBillVideo = status == service.VideoTaskSucceeded && tracked.ActualCost == nil &&
					sameVideoTaskGroup(tracked.GroupID, apiKey.GroupID) && sameVideoTaskSubscription(tracked.SubscriptionID, subscription) &&
					(h.cfg == nil || h.cfg.RunMode != config.RunModeSimple)
			}
		}
		service.ObserveImageBillingResult(c.Request.Context(), result != nil && result.ImageCount > 0, result != nil && result.ClientDisconnect, err)

		forwardDurationMs := time.Since(forwardStart).Milliseconds()
		upstreamLatencyMs, _ := getContextInt64(c, service.OpsUpstreamLatencyMsKey)
		responseLatencyMs := forwardDurationMs
		if upstreamLatencyMs > 0 && forwardDurationMs > upstreamLatencyMs {
			responseLatencyMs = forwardDurationMs - upstreamLatencyMs
		}
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, responseLatencyMs)

		if err != nil {
			if task != nil && task.ID > 0 {
				submitFailure = "Upstream video submission failed"
				if c.Writer.Status() >= 400 {
					submitFailure += " (HTTP " + strconv.Itoa(c.Writer.Status()) + ")"
				}
			}
			if tracked == nil && result != nil && result.VideoFailed {
				releaseFailedVideoBillingReservation(requestCtx, h, reqLog, apiKey, subject, requestID)
			}
			var validationErr *service.GrokMediaInputValidationError
			if errors.As(err, &validationErr) {
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", validationErr.Error())
				return
			}
			var failoverErr *service.UpstreamFailoverError
			if middleware2.RejectRequestBodyMemoryOverload(c, err) {
				return
			}
			if errors.As(err, &failoverErr) {
				if failoverClientGone(c) {
					reqLog.Info("grok_media.failover_aborted_client_disconnected",
						zap.Int64("account_id", account.ID),
						zap.Int("upstream_status", failoverErr.StatusCode),
					)
					return
				}
				if failoverErr.ShouldReportAccountScheduleFailure() {
					h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil)
				}
				if c.Writer.Size() != writerSizeBeforeForward {
					h.handleFailoverExhausted(c, failoverErr, true)
					return
				}
				if !failoverErr.ShouldRetryNextAccount() {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				if endpoint.IsVideoLookupRequest() {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				if failoverErr.RetryableOnSameAccount {
					retryLimit := effectiveSameAccountRetryLimit(failoverErr, account)
					if sameAccountRetryAllowed(failoverErr, sameAccountRetryCount[account.ID], retryLimit) {
						sameAccountRetryCount[account.ID]++
						retryDelay := sameAccountRetryDelayFor(failoverErr, sameAccountRetryCount[account.ID])
						reqLog.Warn("grok_media.pool_mode_same_account_retry",
							zap.Int64("account_id", account.ID),
							zap.Int("upstream_status", failoverErr.StatusCode),
							zap.Int("retry_limit", sameAccountRetryLogLimit(failoverErr, retryLimit)),
							zap.Int("retry_count", sameAccountRetryCount[account.ID]),
							zap.Duration("retry_delay", retryDelay),
							zap.Duration("retry_budget_remaining", sameAccountRetryBudgetRemaining(failoverErr)),
						)
						retryTiming := imagetiming.Start(requestCtx, "retry_wait", zap.Int64("account_id", account.ID), zap.Int("retry_count", sameAccountRetryCount[account.ID]))
						select {
						case <-requestCtx.Done():
							retryTiming.End(requestCtx.Err())
							return
						case <-time.After(retryDelay):
						}
						retryTiming.End(nil)
						continue
					}
				}
				h.gatewayService.RecordOpenAIAccountSwitch()
				failedAccountIDs[account.ID] = struct{}{}
				lastFailoverErr = failoverErr
				if switchCount >= maxAccountSwitches {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				switchCount++
				if h.gatewayService.ShouldStopOpenAIOAuth429Failover(account, failoverErr.StatusCode, switchCount, &oauth429FailoverState) {
					h.handleFailoverExhausted(c, failoverErr, false)
					return
				}
				reqLog.Warn("grok_media.upstream_failover_switching",
					zap.Int64("account_id", account.ID),
					zap.Int("upstream_status", failoverErr.StatusCode),
					zap.Int("switch_count", switchCount),
					zap.Int("max_switches", maxAccountSwitches),
				)
				continue
			}
			h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, nil), false, nil)
			if !service.IsResponseCommitted(c) && c.Writer.Size() == writerSizeBeforeForward {
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
			}
			reqLog.Warn("grok_media.forward_failed",
				zap.Int64("account_id", account.ID),
				zap.Error(err),
			)
			return
		}

		h.gatewayService.ReportOpenAIAccountScheduleResult(account, grokMediaScheduleModel(account, routingModel, result), true, nil)
		if isGrokVideoCreateEndpoint(endpoint) && c.GetBool(service.VideoCaptureResponseContextKey) && strings.TrimSpace(result.ResponseID) == "" {
			h.errorResponse(c, http.StatusBadGateway, "video_task_id_missing", "Upstream response lacks a task ID; do not resubmit automatically")
			return
		}
		if isGrokVideoCreateEndpoint(endpoint) && strings.TrimSpace(result.ResponseID) != "" {
			videoBillingSettlementID := service.UsageSettlementFromContext(requestCtx)
			persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(requestCtx), 5*time.Second)
			defer cancelPersist()
			// Defer billing until status polling observes video.url. Persist create-time
			// model/duration/resolution so status can still price if upstream omits them.
			// Retry once: missing pending causes silent underpricing (status omits resolution).
			pending := service.GrokVideoPendingBilling{
				Model:                    requestModel,
				BillingModel:             firstNonEmptyString(result.BillingModel, requestModel),
				UpstreamModel:            result.UpstreamModel,
				VideoResolution:          result.VideoResolution,
				VideoDurationSeconds:     result.VideoDurationSeconds,
				OriginalModel:            clientRequestedModel(c, requestModel),
				VideoBillingSettlementID: videoBillingSettlementID,
				ReferenceVideoBilling:    estimate.ReferenceVideoBilling,
				Diagnostic:               service.VideoDiagnosticSnapshot(requestCtx, subject.UserID),
				// Wall-clock start for usage duration_ms: create accepted → first done discovery.
				CreatedAt: videoCreateStartedAt,
			}
			if task != nil && task.ID > 0 {
				captured.Observation.ApplyResult(result)
				acceptTrackedVideoTask(task, result.ResponseID, unifiedCreate, pending, captured.Observation)
				acceptErr := h.videoTasks.Accept(persistCtx, task)
				if acceptErr != nil && persistCtx.Err() == nil {
					acceptErr = h.videoTasks.Accept(persistCtx, task)
				}
				if acceptErr != nil {
					submitFailure = "Upstream accepted the video task but its tracking record could not be saved"
					reqLog.Error("video_task.accept_failed", zap.Int64("video_task_id", task.ID), zap.Error(acceptErr))
				} else {
					taskAccepted = true
				}
			}
			pendingStoreErr := h.gatewayService.StoreGrokVideoPendingBilling(persistCtx, result.ResponseID, subject.UserID, apiKey.ID, pending)
			if pendingStoreErr != nil && !taskAccepted {
				reqLog.Warn("grok_media.store_video_pending_billing_failed_retrying",
					zap.Int64("account_id", account.ID),
					zap.String("request_id", result.ResponseID),
					zap.Error(pendingStoreErr),
				)
				pendingStoreErr = h.gatewayService.StoreGrokVideoPendingBilling(persistCtx, result.ResponseID, subject.UserID, apiKey.ID, pending)
				if pendingStoreErr != nil {
					// The upstream task is accepted, but without the create-time snapshot
					// the reservation cannot be reconciled to the eventual status task.
					// Rejecting here lets the handler release it instead of leaving a
					// dispatched settlement frozen indefinitely.
					service.RejectVideoBillingReservation(requestCtx)
					reqLog.Error("grok_media.store_video_pending_billing_failed",
						zap.Int64("account_id", account.ID),
						zap.String("request_id", result.ResponseID),
						zap.Error(pendingStoreErr),
					)
					if c.GetBool(service.VideoCaptureResponseContextKey) {
						h.errorResponse(c, 503, "video_task_storage_error", "Upstream accepted the task but its billing snapshot could not be saved; do not resubmit automatically")
						return
					}
				}
			}
			bind := h.gatewayService.BindGrokMediaVideoRequestAccount
			if estimate.ReferenceVideoBilling != nil && endpoint.VideoProvider() == "" && !endpoint.IsSeedance() {
				bind = h.gatewayService.BindMeteredGrokVideoRequestAccount
			}
			bindingErr := bind(persistCtx, apiKey.GroupID, result.ResponseID, subject.UserID, apiKey.ID, account.ID)
			if bindingErr != nil && !taskAccepted {
				service.RejectVideoBillingReservation(requestCtx)
				reqLog.Warn("grok_media.bind_video_request_account_failed",
					zap.Int64("account_id", account.ID),
					zap.String("request_id", result.ResponseID),
					zap.Error(bindingErr),
				)
				if c.GetBool(service.VideoCaptureResponseContextKey) {
					h.errorResponse(c, 503, "video_task_storage_error", "Upstream accepted the task but its owner could not be saved; do not resubmit automatically")
					return
				}
			}
			if taskAccepted || (bindingErr == nil && pendingStoreErr == nil) {
				if result.VideoFailed {
					service.RejectVideoBillingReservation(requestCtx)
				} else {
					service.CommitVideoBillingReservation(requestCtx)
				}
			}
			if task != nil && !taskAccepted {
				h.errorResponse(c, http.StatusServiceUnavailable, "video_task_storage_error", "Upstream accepted the task but its tracking record could not be saved; do not resubmit automatically")
				return
			}
		}
		if tracked == nil && result.VideoFailed && !isGrokVideoCreateEndpoint(endpoint) {
			releaseFailedVideoBillingReservation(requestCtx, h, reqLog, apiKey, subject, requestID)
		}
		// Status poll OR content download can observe official done+video.url.
		// Both paths share the same claim key so the customer is charged once.
		if canBillVideo && endpoint == service.SeedanceEndpointStatus && result != nil && result.Usage.OutputTokens > 0 {
			if billResult := prepareSeedanceCompletionBilling(requestCtx, h, apiKey, subject, requestID, result); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, requestID)
			}
		} else if canBillVideo && (endpoint == service.SeedanceEndpointStatus || (endpoint.VideoProvider() != "" && endpoint.IsVideoLookupRequest())) {
			if billResult := prepareProviderVideoBilling(requestCtx, h, apiKey, subject, requestID, result); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, requestID)
			}
		} else if canBillVideo && (endpoint == service.GrokMediaEndpointVideoStatus || endpoint == service.GrokMediaEndpointVideoContent) {
			taskID := strings.TrimSpace(requestID)
			if billResult := prepareGrokVideoCompletionBilling(requestCtx, h, reqLog, apiKey, subject, taskID, result); billResult != nil {
				recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, billResult, billResult.Model, body, taskID)
			}
		} else if shouldRecordGrokMediaUsage(endpoint, requestModel, result) {
			recordGrokMediaUsage(c, h, reqLog, apiKey, subject, subscription, account, result, requestModel, body, requestID)
		}
		if !c.GetBool("video_download") {
			h.gatewayService.FlushVideoResponse(c)
		}
		if endpoint.IsVideoLookupRequest() && result.VideoFailed && c.Writer.Status() < 400 && service.HasVideoDiagnosticCapture(requestCtx) {
			service.MarkOpsStreamErrorValue(c, service.OpsStreamError{
				ErrType:        "upstream_error",
				Code:           "video_generation_failed",
				Message:        "Video generation ended without a result",
				IntendedStatus: http.StatusUnprocessableEntity,
				RequestScoped:  true,
				NonStream:      true,
			})
		}
		reqLog.Debug("grok_media.request_completed",
			zap.Int64("account_id", account.ID),
			zap.Int("switch_count", switchCount),
		)
		return
	}
}

func (h *OpenAIGatewayHandler) ensureGrokMediaAccountEligibility(ctx context.Context, account *service.Account) (bool, string, error) {
	if account == nil {
		return false, "missing_account", errors.New("grok media account is required")
	}
	eligible, reason := account.GrokMediaGenerationEligibility()
	if eligible || reason != "billing_unobserved" {
		return eligible, reason, nil
	}
	if h == nil || h.grokMediaEligibilityProber == nil {
		return false, "billing_probe_unavailable", errors.New("grok media eligibility probe is not configured")
	}
	return h.grokMediaEligibilityProber.ProbeMediaEligibility(ctx, account.ID)
}

func grokMediaRequiredCapability(endpoint service.GrokMediaEndpoint) service.OpenAIEndpointCapability {
	if endpoint.VideoProvider() != "" {
		return service.OpenAIEndpointCapability(endpoint.VideoProvider())
	}
	if endpoint.IsSeedance() {
		return service.OpenAIEndpointCapabilitySeedance
	}
	if endpoint.IsGenerationRequest() {
		return service.OpenAIEndpointCapabilityGrokMediaGeneration
	}
	return ""
}

func grokMediaScheduleModel(account *service.Account, routingModel string, result *service.OpenAIForwardResult) string {
	if result != nil && strings.TrimSpace(result.UpstreamModel) != "" {
		return result.UpstreamModel
	}
	if account == nil {
		return strings.TrimSpace(routingModel)
	}
	return account.GetMappedModel(routingModel)
}

func isGrokVideoCreateEndpoint(endpoint service.GrokMediaEndpoint) bool {
	if endpoint.IsProviderVideoCreate() {
		return true
	}
	switch endpoint {
	case service.SeedanceEndpointCreate, service.GrokMediaEndpointVideosGenerations,
		service.GrokMediaEndpointVideosEdits,
		service.GrokMediaEndpointVideosExtensions:
		return true
	default:
		return false
	}
}

// shouldRecordGrokMediaUsage gates usage writes for immediate (image) generation.
// Async video create never bills here — status polling does on official
// status=done with video.url (docs.x.ai Video Generation).
// Status/content polls, empty model, and failed generations with zero billable
// image units never bill via this helper.
func shouldRecordGrokMediaUsage(endpoint service.GrokMediaEndpoint, requestModel string, result *service.OpenAIForwardResult) bool {
	if result == nil {
		return false
	}
	if isGrokVideoCreateEndpoint(endpoint) || endpoint.IsVideoLookupRequest() {
		return false
	}
	if !endpoint.IsGenerationRequest() || strings.TrimSpace(requestModel) == "" {
		return false
	}
	return result.ImageCount > 0
}

// prepareGrokVideoCompletionBilling claims one-shot billing for official done+video.url
// observations (status poll or content download). Duration/model prefer status body;
// resolution uses create-time request (status response does not document resolution).
func prepareGrokVideoCompletionBilling(
	ctx context.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	taskRequestID string,
	statusResult *service.OpenAIForwardResult,
) *service.OpenAIForwardResult {
	if h == nil || h.gatewayService == nil || apiKey == nil || statusResult == nil {
		return nil
	}
	// Forward already set VideoCount only when status=done && video.url (official).
	if statusResult.VideoCount <= 0 {
		return nil
	}
	taskRequestID = strings.TrimSpace(firstNonEmptyString(taskRequestID, statusResult.ResponseID))
	if taskRequestID == "" {
		return nil
	}
	// Load create-time snapshot before claim so we can fail-closed without burning the claim
	// when Redis lost pending and status cannot price the job.
	pending, loadErr := h.loadVideoTaskBilling(ctx, taskRequestID, subject.UserID, apiKey.ID)
	if loadErr != nil {
		reqLog.Warn("grok_media.video_pending_billing_load_failed", zap.String("request_id", taskRequestID), zap.Error(loadErr))
		return nil
	}
	if pending == nil {
		metered, err := h.gatewayService.IsMeteredGrokVideoRequest(ctx, apiKey.GroupID, taskRequestID, subject.UserID, apiKey.ID)
		if err != nil || metered || statusResult.VideoDurationSeconds <= 0 {
			reqLog.Error("grok_media.video_billing_skipped_missing_pending", zap.String("request_id", taskRequestID), zap.Bool("metered", metered), zap.Error(err))
			return nil
		}
		reqLog.Warn("grok_media.video_billing_without_pending", zap.String("request_id", taskRequestID))
	}
	// Re-merge with pending: resolution is request-only; model/duration fill gaps.
	merged := *statusResult
	service.ApplyVideoReferenceBilling(&merged, pending)
	if pending != nil {
		merged.VideoBillingSettlementID = strings.TrimSpace(pending.VideoBillingSettlementID)
		if strings.TrimSpace(merged.Model) == "" {
			merged.Model = firstNonEmptyString(pending.BillingModel, pending.Model, pending.OriginalModel)
		}
		if strings.TrimSpace(merged.BillingModel) == "" {
			merged.BillingModel = firstNonEmptyString(pending.BillingModel, pending.Model, merged.Model)
		}
		if strings.TrimSpace(merged.UpstreamModel) == "" {
			merged.UpstreamModel = pending.UpstreamModel
		}
		// Official status omits resolution — always prefer create request.
		if strings.TrimSpace(pending.VideoResolution) != "" {
			merged.VideoResolution = pending.VideoResolution
		}
		if merged.VideoDurationSeconds <= 0 {
			merged.VideoDurationSeconds = pending.VideoDurationSeconds
		}
		if strings.TrimSpace(merged.ResponseID) == "" {
			merged.ResponseID = taskRequestID
		}
	}
	if strings.TrimSpace(merged.Model) == "" {
		merged.Model = "grok-imagine-video"
	}
	if strings.TrimSpace(merged.BillingModel) == "" {
		merged.BillingModel = merged.Model
	}
	// Always force durable task id so usage_billing_dedup survives multi-poll +
	// context-local request ids (do not prefer empty-only fill).
	merged.RequestID = service.StableGrokVideoBillingRequestID(taskRequestID)
	if merged.VideoBillingSettlementID != "" {
		merged.RequestID = merged.VideoBillingSettlementID
	}
	merged.ResponseID = firstNonEmptyString(merged.ResponseID, taskRequestID)
	merged.VideoCount = 1
	// Pure video: do not keep legacy ImageCount (avoids image-path heuristics).
	merged.ImageCount = 0
	// Official default resolution is 480p when the create request omitted it.
	merged.VideoResolution = service.NormalizeVideoBillingResolutionOrDefault(merged.VideoResolution)
	// Official default duration is 8s when neither status nor create provided it.
	merged.VideoDurationSeconds = service.NormalizeVideoBillingDurationSecondsOrDefault(merged.VideoDurationSeconds)
	if merged.ReferenceVideoBilling != nil && !h.gatewayService.ProviderVideoBillingReady(ctx, apiKey, &merged) {
		return nil
	}
	claimed, err := h.gatewayService.ClaimGrokVideoBilling(ctx, taskRequestID, subject.UserID, apiKey.ID)
	if err != nil {
		reqLog.Warn("grok_media.video_billing_claim_failed", zap.String("request_id", taskRequestID), zap.Error(err))
		return nil
	}
	if !claimed {
		return nil
	}
	// E2E latency for async video: create accept → this discovery of done+url.
	// Bill on discovery (status/content), not after further client polls; duration
	// must not be only the single discovery hop (~hundreds of ms).
	if pending != nil {
		if e2e := service.GrokVideoE2EDuration(pending.CreatedAt, time.Now()); e2e > 0 {
			merged.Duration = e2e
		}
	}
	return &merged
}

func releaseFailedVideoBillingReservation(
	ctx context.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	taskID string,
) {
	if h == nil || h.gatewayService == nil || apiKey == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	pending, err := h.loadVideoTaskBilling(loadCtx, taskID, subject.UserID, apiKey.ID)
	if err != nil {
		reqLog.Warn("grok_media.video_pending_billing_load_failed_for_release", zap.String("request_id", taskID), zap.Error(err))
		return
	}
	if pending == nil || strings.TrimSpace(pending.VideoBillingSettlementID) == "" {
		return
	}
	if err := h.gatewayService.ReleaseVideoBillingReservation(context.WithoutCancel(ctx), pending.VideoBillingSettlementID, apiKey); err != nil {
		reqLog.Warn("grok_media.video_reservation_release_failed", zap.String("request_id", taskID), zap.Error(err))
	}
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func recordGrokMediaUsage(
	c *gin.Context,
	h *OpenAIGatewayHandler,
	reqLog *zap.Logger,
	apiKey *service.APIKey,
	subject middleware2.AuthSubject,
	subscription *service.UserSubscription,
	account *service.Account,
	result *service.OpenAIForwardResult,
	requestModel string,
	body []byte,
	requestID string,
) {
	userAgent := c.GetHeader("User-Agent")
	clientIP := ip.GetClientIP(c)
	sessionID := service.ExtractClientSessionID(c)
	payloadForHash := body
	if len(payloadForHash) == 0 && strings.TrimSpace(requestID) != "" {
		payloadForHash = []byte(requestID)
	}
	inboundEndpoint := GetInboundEndpoint(c)
	upstreamEndpoint := GetUpstreamEndpoint(c, account.Platform)
	quotaPlatform := service.QuotaPlatform(c.Request.Context(), apiKey)
	// OriginalModel 记录客户端请求的模型：composite 分组下 body 已被改写为具体模型，
	// 公开别名需从 context 取回，与其他端点的用量归因口径一致（计费不受影响：
	// BillingModelSource 为空不会触发来源覆盖）。
	channelUsageFields := service.ChannelUsageFields{
		OriginalModel:      clientRequestedModel(c, requestModel),
		ChannelMappedModel: requestModel,
	}
	if result != nil && result.VideoCount > 0 {
		if pending, err := h.loadVideoTaskBilling(c.Request.Context(), requestID, subject.UserID, apiKey.ID); err == nil && pending != nil {
			channelUsageFields.OriginalModel = firstNonEmptyString(pending.OriginalModel, channelUsageFields.OriginalModel)
		}
	}
	// Async video: force durable task request id and release claim if billing fails.
	videoTaskID := ""
	if result != nil && (result.VideoCount > 0 || strings.HasPrefix(result.ResponseID, "seedance:")) {
		videoTaskID = strings.TrimSpace(firstNonEmptyString(requestID, result.ResponseID))
		if settlementID := strings.TrimSpace(result.VideoBillingSettlementID); settlementID != "" {
			result.RequestID = settlementID
		} else if stable := service.StableGrokVideoBillingRequestID(videoTaskID); stable != "" {
			result.RequestID = stable
		}
		// Prefer task id hash for payload fingerprint stability across status/content.
		if len(body) == 0 && videoTaskID != "" {
			payloadForHash = []byte(videoTaskID)
		}
	}
	requestPayloadHash := service.HashUsageRequestPayload(payloadForHash)
	usageCtx := c.Request.Context()
	if result != nil && strings.TrimSpace(result.VideoBillingSettlementID) != "" {
		usageCtx = service.WithUsageSettlement(usageCtx, result.VideoBillingSettlementID)
	}
	// This path only submits generated images and claimed video completions.
	// Seedance bills completion tokens with VideoCount == 0, so the generic
	// media-count check would silently drop a claimed task on queue overflow.
	h.submitMandatoryUsageRecordTask(usageCtx, func(ctx context.Context) {
		if err := h.gatewayService.RecordUsage(ctx, &service.OpenAIRecordUsageInput{
			Result:             result,
			APIKey:             apiKey,
			User:               apiKey.User,
			Account:            account,
			Subscription:       subscription,
			InboundEndpoint:    inboundEndpoint,
			UpstreamEndpoint:   upstreamEndpoint,
			UserAgent:          userAgent,
			IPAddress:          clientIP,
			RequestPayloadHash: requestPayloadHash,
			APIKeyService:      h.apiKeyService,
			QuotaPlatform:      quotaPlatform,
			SessionID:          sessionID,
			ChannelUsageFields: channelUsageFields,
		}); err != nil {
			if videoTaskID != "" {
				// A detached billing write can outlive the worker's deadline.
				// Give claim cleanup its own short, bounded retry window.
				releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				defer cancel()
				if releaseErr := h.gatewayService.ReleaseGrokVideoBilling(releaseCtx, videoTaskID, subject.UserID, apiKey.ID); releaseErr != nil {
					reqLog.Warn("grok_media.video_billing_claim_release_failed",
						zap.String("request_id", videoTaskID),
						zap.Error(releaseErr),
					)
				}
			}
			logger.L().With(
				zap.String("component", "handler.openai_gateway.grok_media"),
				zap.Int64("user_id", subject.UserID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.Any("group_id", apiKey.GroupID),
				zap.String("model", requestModel),
				zap.Int64("account_id", account.ID),
			).Error("grok_media.record_usage_failed", zap.Error(err))
			reqLog.Debug("grok_media.record_usage_failed", zap.Error(err))
		}
	})
}
