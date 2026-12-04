package handler

import (
	"net/http"

	apperrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *OpenAIGatewayHandler) UploadStudioVideoAsset(c *gin.Context) {
	key, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || key == nil {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "请使用有效的 API Key")
		return
	}
	if key.GroupID == nil || key.Group == nil || !service.IsVideoPlatform(key.Group.Platform) {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "当前分组不支持上传视频素材")
		return
	}

	c.Header("Cache-Control", "no-store")
	if c.Request.ContentLength > service.StudioVideoAssetMaxBytes {
		h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", "单个视频素材不能超过 64 MiB")
		return
	}
	body, err := httputil.ReadLimitedBodyWithBudget(c.Request.Context(), c.Request.Body, c.Request.ContentLength, service.StudioVideoAssetMaxBytes)
	if err != nil {
		reqLog := requestLogger(c, "handler.openai_gateway.studio_video_asset")
		if handleRequestBodyReadError(c, reqLog, err) {
			return
		}
		status, message := requestBodyReadFailure(reqLog, c.Request, err)
		h.errorResponse(c, status, "invalid_request_error", message)
		return
	}

	link, err := h.gatewayService.StoreStudioVideoAsset(c.Request.Context(), body, c.GetHeader("Content-Type"))
	if err != nil {
		status := apperrors.Code(err)
		errorType := "api_error"
		if status < 500 {
			errorType = "invalid_request_error"
		}
		h.errorResponse(c, status, errorType, apperrors.Message(err))
		return
	}
	c.JSON(http.StatusCreated, gin.H{"url": link})
}
