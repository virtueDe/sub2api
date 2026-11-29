package handler

import (
	"bytes"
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
	parseTiming := imagetiming.Start(c.Request.Context(), "request_parse")
	parsed, err := h.openAIGatewayService.ParseGeminiImagesRequest(c, body)
	parseTiming.End(err)
	if err != nil {
		if middleware2.RejectRequestBodyMemoryOverload(c, err) {
			return
		}
		geminiImageError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if !parsed.ExplicitModel {
		parsed.Model = "gemini-2.5-flash-image"
	}
	parsed.Model = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(parsed.Model), "models/"), "Models/")
	if !service.IsGeminiImageGenerationModel(parsed.Model) {
		geminiImageError(c, http.StatusBadRequest, "invalid_request_error", "images endpoint requires a Gemini image model")
		return
	}
	if strings.TrimSpace(parsed.Prompt) == "" {
		geminiImageError(c, http.StatusBadRequest, "invalid_request_error", "prompt is required")
		return
	}
	buildTiming := imagetiming.Start(c.Request.Context(), "prepare_image_request")
	convertCtx, releaseConvert := httputil.WithRequestBodyMemoryScope(c.Request.Context())
	defer releaseConvert()
	if err := httputil.ReserveImageWorkingMemory(convertCtx, len(body), 8); err != nil {
		middleware2.RejectRequestBodyMemoryOverload(c, err)
		return
	}
	nativeBody, err := buildGeminiImageRequest(parsed)
	buildTiming.End(err)
	if err != nil {
		geminiImageError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	count := parsed.N
	if count <= 0 {
		count = 1
	}
	if count > 4 {
		count = 4
	}
	if count > 1 {
		queue := &imageGenerationUsageQueue{}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), imageGenerationUsageQueueKey{}, queue))
		defer queue.flush()
	}
	images := make([]map[string]string, 0, count)
	var passthroughItems []bool
	for i := 0; i < count; i++ {
		imageCtx := imagetiming.WithFields(c.Request.Context(), zap.Int("image_index", i))
		imageTiming := imagetiming.Start(imageCtx, "generate_image")
		status, responseBody := h.forwardGeminiImage(c, imageTiming.Context(imageCtx), parsed.Model, nativeBody)
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			imageTiming.End(fmt.Errorf("image upstream HTTP status %d", status), zap.Int("http_status", status))
			// Gemini native errors are converted to the public image API envelope.
			geminiImageError(c, status, "api_error", extractGeminiImageError(responseBody))
			return
		}
		items, err := geminiImageItems(responseBody)
		imageTiming.End(err, zap.Int("http_status", status), zap.Int("image_count", len(items)))
		if err != nil {
			geminiImageError(c, http.StatusBadGateway, "api_error", err.Error())
			return
		}
		images = append(images, items...)
		if service.IsAsyncImageTaskExecution(c.Request.Context()) {
			passthrough := h.openAIGatewayService.IsImageUpstreamResponsePassthroughEnabledForAccount(context.WithoutCancel(c.Request.Context()), c.GetInt64(opsAccountIDKey))
			for range items {
				passthroughItems = append(passthroughItems, passthrough)
			}
		}
	}
	if passthroughItems != nil {
		c.Set(imageTaskPassthroughItemsKey, passthroughItems)
	}
	imageResponse, _ := json.Marshal(map[string]any{"created": time.Now().Unix(), "data": images})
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

func buildGeminiImageRequest(req *service.OpenAIImagesRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("image request is required")
	}
	parts := []map[string]any{{"text": req.Prompt}}
	var encoder service.ImageUploadEncoder
	for _, upload := range req.Uploads {
		if upload.Size() == 0 {
			continue
		}
		dataURL, err := encoder.DataURL(upload)
		if err != nil {
			return nil, err
		}
		// MIME parameter values may themselves contain ";base64,". The
		// generated payload contains no semicolons, so its delimiter is last.
		separator := strings.LastIndex(dataURL, ";base64,")
		if separator < len("data:") {
			return nil, fmt.Errorf("image upload has an invalid data URL")
		}
		mimeType := strings.TrimPrefix(dataURL[:separator], "data:")
		encoded := dataURL[separator+len(";base64,"):]
		if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
			return nil, fmt.Errorf("image upload must have an image MIME type")
		}
		parts = append(parts, map[string]any{"inlineData": map[string]string{
			"mimeType": mimeType,
			"data":     encoded,
		}})
	}
	for _, raw := range req.InputImageURLs {
		inline, ok := geminiInlineDataURL(raw)
		if !ok {
			// Gemini cannot consume arbitrary HTTP URLs as inlineData. Ignore
			// unsupported optional references so mixed-client payloads remain
			// compatible; multipart uploads remain the reliable edit input.
			continue
		}
		parts = append(parts, map[string]any{"inlineData": inline})
	}
	config := map[string]any{"responseModalities": []string{"IMAGE"}}
	if ratio := geminiAspectRatio(req); ratio != "" {
		config["imageConfig"] = map[string]string{"aspectRatio": ratio}
	}
	payload := map[string]any{
		"contents":         []map[string]any{{"role": "user", "parts": parts}},
		"generationConfig": config,
	}
	return json.Marshal(payload)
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
	mimeType := strings.TrimSuffix(header, ";base64")
	if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		return nil, false
	}
	data := strings.TrimSpace(raw[comma+1:])
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return nil, false
	}
	return map[string]string{"mimeType": mimeType, "data": data}, true
}

func geminiAspectRatio(req *service.OpenAIImagesRequest) string {
	ratio := strings.TrimSpace(req.AspectRatio)
	if ratio != "" {
		return ratio
	}
	size := strings.TrimSpace(req.Size)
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
	child.Request.Body = io.NopCloser(bytes.NewReader(body))
	child.Request.URL.Path = "/v1beta/models/" + model + ":generateContent"
	child.Params = gin.Params{{Key: "modelAction", Value: "/" + model + ":generateContent"}}
	child.Set(string(middleware2.ContextKeyForcePlatform), service.PlatformGemini)
	child.Request = child.Request.WithContext(context.WithValue(child.Request.Context(), ctxkey.ForcePlatform, service.PlatformGemini))
	h.GeminiV1BetaModels(child)
	return recorder.Code, recorder.Body.Bytes()
}

func geminiImageItems(body []byte) ([]map[string]string, error) {
	data := make([]map[string]string, 0)
	var imageError error
	gjson.GetBytes(body, "candidates").ForEach(func(_, candidate gjson.Result) bool {
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			inline := part.Get("inlineData")
			if !inline.Exists() {
				inline = part.Get("inline_data")
			}
			value := strings.TrimSpace(inline.Get("data").String())
			if value != "" {
				data = append(data, map[string]string{"b64_json": value})
				return true
			}
			file := part.Get("fileData")
			if !file.Exists() {
				file = part.Get("file_data")
			}
			mimeType := file.Get("mimeType")
			if !mimeType.Exists() {
				mimeType = file.Get("mime_type")
			}
			uri := file.Get("fileUri")
			if !uri.Exists() {
				uri = file.Get("file_uri")
			}
			if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType.String())), "image/") {
				return true
			}
			// Only expose URLs clients can download. Gemini's gs:// file handles
			// require credentials and are not public image URLs.
			imageURL := strings.TrimSpace(uri.String())
			parsed, err := url.Parse(imageURL)
			if uri.Type != gjson.String || err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
				imageError = fmt.Errorf("upstream image file requires a public HTTP(S) URL")
				return false
			}
			data = append(data, map[string]string{"url": imageURL})
			return true
		})
		return imageError == nil
	})
	if imageError != nil {
		return nil, imageError
	}
	if len(data) == 0 {
		//nolint:staticcheck // Preserve the public Gemini product name in the API error.
		return nil, fmt.Errorf("Gemini returned no image data")
	}
	return data, nil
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
