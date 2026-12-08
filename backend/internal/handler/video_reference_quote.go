package handler

import (
	"net/http"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func completeVideoReferenceEstimate(endpoint service.GrokMediaEndpoint, estimate *service.InflightEstimateRequest) {
	if estimate.ReferenceVideoBilling != nil && estimate.ReferenceVideoBilling.ResolutionPending {
		estimate.VideoResolution = ""
	}
	if estimate.VideoDurationSeconds > 0 {
		return
	}
	switch endpoint.VideoProvider() {
	case service.PlatformSora:
		estimate.VideoDurationSeconds = 4
	case service.PlatformKling, service.PlatformWan:
		estimate.VideoDurationSeconds = 5
	default:
		if !endpoint.IsSeedance() {
			estimate.VideoDurationSeconds = service.NormalizeVideoBillingDurationSecondsOrDefault(0)
		}
	}
}

func (h *OpenAIGatewayHandler) quoteVideoRequest(c *gin.Context, key *service.APIKey, endpoint service.GrokMediaEndpoint, model, resolution string, estimate service.InflightEstimateRequest, body []byte, contentType string, unified bool) {
	ctx := c.Request.Context()
	snapshot := h.gatewayService.VideoReferenceTariff(ctx, key, clientRequestedModel(c, model), model, !endpoint.IsSeedance() && !endpoint.IsProviderVideoCreate(), resolution)
	quote := gin.H{
		"object": "video.quote", "model": clientRequestedModel(c, model),
		"reference_video_pricing_configured": snapshot != nil,
	}
	if snapshot != nil {
		if _, _, err := h.gatewayService.MeasureVideoReferences(ctx, snapshot, body, contentType, unified, true); err != nil {
			if !middleware.RejectRequestBodyMemoryOverload(c, err) {
				h.errorResponse(c, http.StatusBadRequest, "invalid_reference_video", err.Error())
			}
			return
		}
		_, referenceCost := snapshot.ReferenceCost()
		quote["reference_video_price_per_second"] = snapshot.PricePerSecond
		if snapshot.ResolutionPending {
			quote["reference_video_price_is_upper_bound"] = true
		}
		quote["reference_video_cost_usd"] = service.QuantizeUsageBillingAmount(referenceCost)
		quote["reference_video_rate_multiplier"] = snapshot.RateMultiplier
		if snapshot.PricePerSecond > 0 {
			quote["reference_video_duration_ms"] = snapshot.DurationMilliseconds
		}
		estimate.ReferenceVideoBilling = snapshot
	}
	completeVideoReferenceEstimate(endpoint, &estimate)
	if total, priced := h.gatewayService.EstimateInflightReservation(ctx, key, estimate); priced {
		quote["estimated_total_cost_usd"] = service.QuantizeUsageBillingAmount(total)
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, quote)
}
