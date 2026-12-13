package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/imagetiming"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// GeminiImages adapts the public OpenAI-compatible image contract to Gemini's
// native generateContent request. Account selection, failover, billing and
// auditing remain in GeminiV1BetaModels.
func (h *GatewayHandler) GeminiImages(c *gin.Context) {
	defer imagetiming.Begin(c, "image_request")()
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil {
		geminiImageError(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	readTiming := imagetiming.Start(c.Request.Context(), "request_body_read")
	body, err := readImageRequestBody(c)
	readTiming.End(err, zap.Int("body_bytes", len(body)))
	if err != nil {
		if middleware2.RejectRequestBodyReadError(c, "gemini_images", err) {
			return
		}
		geminiImageError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	finishCapture := beginImageGenerationCapture(c, body)
	defer finishCapture()
	if !service.GroupAllowsImageGeneration(apiKey.Group) {
		geminiImageError(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
		return
	}
	if h.openAIGatewayService == nil {
		geminiImageError(c, http.StatusServiceUnavailable, "api_error", "image gateway is unavailable")
		return
	}
	prepared := submittedGeminiImage(c)
	if prepared == nil {
		buildTiming := imagetiming.Start(c.Request.Context(), "prepare_image_request")
		prepared, err = prepareGeminiImage(c, h.openAIGatewayService, body)
		buildTiming.End(err)
		if err != nil {
			if !middleware2.RejectRequestBodyMemoryOverload(c, err) {
				geminiImageError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			}
			return
		}
	}
	count := prepared.count
	if count > 1 {
		queue := &imageGenerationUsageQueue{}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), imageGenerationUsageQueueKey{}, queue))
		defer queue.flush()
	}
	images := make([]map[string]string, 0, count)
	var summaries []map[string]any
	var passthroughItems []bool
	for i := 0; i < count; i++ {
		imageCtx := imagetiming.WithFields(c.Request.Context(), zap.Int("image_index", i))
		imageTiming := imagetiming.Start(imageCtx, "generate_image")
		status, responseBody := h.forwardGeminiImage(c, imageTiming.Context(imageCtx), prepared.model, prepared.body)
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			imageTiming.End(fmt.Errorf("image upstream HTTP status %d", status), zap.Int("http_status", status))
			// Gemini native errors are converted to the public image API envelope.
			geminiImageError(c, status, "api_error", extractGeminiImageError(responseBody))
			return
		}
		items, summary, err := collectGeminiImageItems(responseBody, prepared.outputPrefix, prepared.extended, len(images))
		if summary != nil {
			summaries = append(summaries, summary)
		}
		imageTiming.End(err, zap.Int("http_status", status), zap.Int("image_count", len(items)))
		if err != nil {
			geminiImageError(c, http.StatusBadGateway, "api_error", err.Error())
			return
		}
		images = append(images, items...)
		if service.IsAsyncImageTaskExecution(c.Request.Context()) {
			passthrough := h.openAIGatewayService.IsImageUpstreamResponsePassthroughEnabledForAccount(context.WithoutCancel(c.Request.Context()), c.GetInt64(opsAccountIDKey))
			for _, item := range items {
				passthroughItems = append(passthroughItems, passthrough || item["file_uri"] != "")
			}
		}
	}
	if passthroughItems != nil {
		c.Set(imageTaskPassthroughItemsKey, passthroughItems)
	}
	response := map[string]any{"created": time.Now().Unix(), "data": images}
	if len(summaries) != 0 {
		response["gemini"] = summaries
	}
	imageResponse, err := json.Marshal(response)
	if err != nil {
		geminiImageError(c, http.StatusBadGateway, "api_error", "invalid Gemini image response")
		return
	}
	// Native child responses already supplied these images to the shared capture.
	// Avoid observing the public envelope a second time, preserving even identical outputs.
	finishCapture()
	h.openAIGatewayService.WriteGeneratedImageResponse(c, http.StatusOK, "application/json", imageResponse)
}

func readImageRequestBody(c *gin.Context) ([]byte, error) {
	if c == nil || c.Request == nil || c.Request.Body == nil {
		return nil, fmt.Errorf("request body is empty")
	}
	body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("request body is empty")
	}
	return body, nil
}

func geminiImageContents(req *service.OpenAIImagesRequest) (json.RawMessage, error) {
	parts := make([]map[string]any, 0, len(req.Uploads)+len(req.InputImageURLs)+2)
	if req.Prompt != "" {
		parts = append(parts, map[string]any{"text": req.Prompt})
	}
	firstImage := len(parts)
	var encoder service.ImageUploadEncoder
	appendImage := func(upload *service.OpenAIImagesUpload, raw string) error {
		var inline map[string]string
		if upload != nil {
			// Browsers and multipart writers often send the generic MIME type.
			// Let the encoder inspect the file header in that case.
			if strings.EqualFold(upload.ContentType, "application/octet-stream") {
				upload.ContentType = ""
			}
			dataURL, err := encoder.DataURL(*upload)
			if err != nil {
				return err
			}
			// MIME parameter values may themselves contain ";base64,".
			separator := strings.LastIndex(dataURL, ";base64,")
			if separator < len("data:") || !strings.HasPrefix(strings.ToLower(dataURL[:separator]), "data:image/") {
				return fmt.Errorf("image upload must have an image MIME type")
			}
			inline = map[string]string{"mimeType": dataURL[len("data:"):separator], "data": dataURL[separator+len(";base64,"):]}
		} else {
			var ok bool
			inline, ok = geminiInlineDataURL(raw)
			if !ok {
				return fmt.Errorf("invalid input image: expected a base64 image data URL or supported public URL")
			}
		}
		parts = append(parts, map[string]any{"inlineData": inline})
		return nil
	}
	for i := range req.Uploads {
		if err := appendImage(&req.Uploads[i], ""); err != nil {
			return nil, err
		}
	}
	for _, raw := range req.InputImageURLs {
		if err := appendImage(nil, raw); err != nil {
			return nil, err
		}
	}
	if req.HasMask {
		if len(parts) == firstImage {
			return nil, fmt.Errorf("mask requires a base image")
		}
		parts[firstImage]["imageMetadata"] = map[string]string{"referenceType": "BASE_IMAGE"}
		if err := appendImage(req.MaskUpload, req.MaskImageURL); err != nil {
			return nil, err
		}
		parts[len(parts)-1]["imageMetadata"] = map[string]string{"referenceType": "MASK"}
	}
	if req.MarkupUpload != nil || req.MarkupImageURL != "" {
		if err := appendImage(req.MarkupUpload, req.MarkupImageURL); err != nil {
			return nil, err
		}
	}
	return json.Marshal([]map[string]any{{"role": "user", "parts": parts}})
}

func geminiInlineDataURL(raw string) (map[string]string, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(raw), "data:") {
		return nil, false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "data" {
		return nil, false
	}
	comma := strings.Index(raw, ",")
	if comma < 0 {
		return nil, false
	}
	header := raw[len("data:"):comma]
	if !strings.HasSuffix(strings.ToLower(header), ";base64") {
		return nil, false
	}
	mimeType := header[:len(header)-len(";base64")]
	if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		return nil, false
	}
	data := strings.TrimSpace(raw[comma+1:])
	if _, err := base64.StdEncoding.DecodeString(data); err != nil || data == "" {
		return nil, false
	}
	return map[string]string{"mimeType": mimeType, "data": data}, true
}

func geminiAspectRatio(req *service.OpenAIImagesRequest) string {
	ratio := strings.TrimSpace(req.AspectRatio)
	if ratio != "" {
		return ratio
	}
	size := strings.ToLower(strings.TrimSpace(req.Size))
	var width, height int
	if _, err := fmt.Sscanf(size, "%dx%d", &width, &height); err != nil || width <= 0 || height <= 0 {
		return ""
	}
	r := float64(width) / float64(height)
	switch {
	case r > 1.7:
		return "16:9"
	case r > 1.25:
		return "3:2"
	case r < 0.6:
		return "9:16"
	case r < 0.8:
		return "2:3"
	default:
		return "1:1"
	}
}

type geminiCompatibilityImageKey struct{}

func (h *GatewayHandler) forwardGeminiImage(c *gin.Context, ctx context.Context, model string, body []byte) (int, []byte) {
	recorder := httptest.NewRecorder()
	child, _ := gin.CreateTestContext(recorder)
	child.Keys = c.Keys
	child.Request = c.Request.Clone(ctx)
	child.Request = child.Request.WithContext(context.WithValue(child.Request.Context(), geminiCompatibilityImageKey{}, true))
	child.Request.Body = httputil.NewPrereadBody(body)
	child.Request.ContentLength = int64(len(body))
	child.Request.GetBody = func() (io.ReadCloser, error) { return httputil.NewPrereadBody(body), nil }
	child.Request.Header.Set("Content-Type", "application/json")
	child.Request.Header.Del("Content-Length")
	child.Request.URL.Path = "/v1beta/models/" + model + ":generateContent"
	child.Params = gin.Params{{Key: "modelAction", Value: "/" + model + ":generateContent"}}
	child.Set(string(middleware2.ContextKeyForcePlatform), service.PlatformGemini)
	child.Request = child.Request.WithContext(context.WithValue(child.Request.Context(), ctxkey.ForcePlatform, service.PlatformGemini))
	h.GeminiV1BetaModels(child)
	return recorder.Code, recorder.Body.Bytes()
}

func extractGeminiImageError(body []byte) string {
	for _, path := range []string{"error.message", "message"} {
		if message := strings.TrimSpace(gjson.GetBytes(body, path).String()); message != "" {
			return message
		}
	}
	return "Gemini image generation failed"
}

func geminiImageError(c *gin.Context, status int, errorType, message string) {
	c.JSON(status, gin.H{"error": gin.H{"type": errorType, "message": message}})
}
