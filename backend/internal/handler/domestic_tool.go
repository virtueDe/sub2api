package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// DomesticTool handles the independent tool protocol for a domestic-provider group.
func (h *OpenAIGatewayHandler) DomesticTool(tool domain.DomesticTool) gin.HandlerFunc {
	return func(c *gin.Context) {
		streamStarted := false
		defer h.recoverResponsesPanic(c, &streamStarted)
		setOpenAIClientTransportHTTP(c)
		started := time.Now()

		apiKey, ok := middleware2.GetAPIKeyFromContext(c)
		if !ok || apiKey.Group == nil {
			h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
			return
		}
		group := apiKey.Group
		if !domain.IsCNProviderPlatform(group.Platform) {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			h.errorResponse(c, http.StatusNotFound, "not_found_error", "Tool API is not supported for this group")
			return
		}
		setting := group.DomesticToolConfig[tool]
		if setting.Price == nil {
			service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalFeatureGate)
			h.errorResponse(c, http.StatusForbidden, "permission_error", "Tool pricing is not configured for this group")
			return
		}
		subject, ok := middleware2.GetAuthSubjectFromContext(c)
		if !ok {
			h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
			return
		}
		reqLog := requestLogger(c, "handler.openai_gateway.domestic_tool", zap.String("tool", string(tool)))
		if !h.ensureResponsesDependencies(c, reqLog) {
			return
		}
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if handleRequestBodyReadError(c, reqLog, err) {
				return
			}
			status, message := requestBodyReadFailure(reqLog, c.Request, err)
			h.errorResponse(c, status, "invalid_request_error", message)
			return
		}

		ctx := c.Request.Context()
		quotaPlatform := service.QuotaPlatform(ctx, apiKey)
		model := "tool-" + string(tool)
		setOpsRequestContext(c, model, false)
		setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
		quantity, inputText := service.DomesticToolRequestUsage(tool, c.GetHeader("Content-Type"), body, c.Request.URL.Query())
		var audit *securityaudit.Decision
		if inputText != "" {
			audit = h.checkSecurityAuditLazy(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, model, len(inputText), func(bool) []byte {
				normalized, _ := json.Marshal(gin.H{"messages": []gin.H{{"role": "user", "content": inputText}}})
				return normalized
			}, true)
		} else {
			audit = h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIChat, model, body)
		}
		if audit != nil && !audit.AllowNextStage {
			h.openAISecurityAuditError(c, audit)
			return
		}
		service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
		userRelease, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &streamStarted, reqLog)
		if !acquired {
			return
		}
		if userRelease != nil {
			defer userRelease()
		}

		writeBillingError := func(err error) {
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
		}
		subscription, _ := middleware2.GetSubscriptionFromContext(c)
		if err := h.billingCacheService.CheckBillingEligibility(ctx, apiKey.User, apiKey, group, subscription, quotaPlatform); err != nil {
			writeBillingError(err)
			return
		}
		// Keep the minimum reservation separate from measured usage.
		inflightDone, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, apiKey, subscription, service.InflightEstimateRequest{
			Model: model, BodyBytes: len(body), DomesticToolUsage: &service.DomesticToolUsage{Tool: tool, Quantity: max(1, quantity)},
		})
		if err != nil {
			writeBillingError(err)
			return
		}
		defer inflightDone()
		ctx = c.Request.Context()

		routingStart := time.Now()
		selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(
			ctx, apiKey.GroupID, "", "", "", nil, service.OpenAIUpstreamTransportHTTPSSE, "", false, false, false, group.Platform,
		)
		if err != nil || selection == nil || selection.Account == nil {
			markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available upstream accounts for this group")
			return
		}
		if rejectSelectedAccountIfModerated(c, selection.Account.ID, selectionReleaseFunc(selection), h.openAISecurityAuditError) {
			return
		}
		accountRelease, slotResult := h.acquireResponsesAccountSlot(c, apiKey.GroupID, "", selection, false, &streamStarted, reqLog)
		if slotResult == openAISlotAcquireProfitVetoed {
			h.handleOpenAIProfitVetoExhausted(c, streamStarted, reqLog, 1)
			return
		}
		if slotResult != openAISlotAcquireOK {
			return
		}
		account := selection.Account
		setOpsSelectedAccount(c, account.ID, account.Platform)
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, time.Since(routingStart).Milliseconds())

		forwardStart := time.Now()
		result, upstreamPath, err := func() (*service.OpenAIForwardResult, string, error) {
			if accountRelease != nil {
				defer accountRelease()
			}
			return h.gatewayService.ForwardDomesticTool(ctx, c, account, tool, setting, body, quantity)
		}()
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, time.Since(forwardStart).Milliseconds())
		if err != nil {
			reqLog.Warn("domestic_tool.forward_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			if !c.Writer.Written() {
				message := "Upstream tool request failed"
				if errors.Is(err, service.ErrDomesticToolUsageMissing) {
					message = err.Error()
				}
				h.errorResponse(c, http.StatusBadGateway, "upstream_error", message)
			}
			return
		}
		if result == nil {
			return
		}
		h.gatewayService.ReportOpenAIAccountScheduleResult(account, "", true, nil)
		input := &service.OpenAIRecordUsageInput{
			Result:             result,
			APIKey:             apiKey,
			User:               apiKey.User,
			Account:            account,
			Subscription:       subscription,
			InboundEndpoint:    c.Request.URL.Path,
			UpstreamEndpoint:   upstreamPath,
			UserAgent:          c.GetHeader("User-Agent"),
			IPAddress:          ip.GetClientIP(c),
			RequestPayloadHash: service.HashUsageRequestPayload(body),
			APIKeyService:      h.apiKeyService,
			QuotaPlatform:      quotaPlatform,
			SessionID:          service.ExtractClientSessionID(c),
			ChannelUsageFields: clientRequestedUsageFields(c, service.ChannelMappingResult{}, model, result.UpstreamModel),
		}
		h.submitMandatoryUsageRecordTask(ctx, func(billingCtx context.Context) {
			if err := h.gatewayService.RecordUsage(billingCtx, input); err != nil {
				reqLog.Error("domestic_tool.record_usage_failed", zap.Int64("account_id", account.ID), zap.Error(err))
			}
		})
	}
}
