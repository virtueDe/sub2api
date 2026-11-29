package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const mediaResultTransferMessage = "Could not save the generated media to the configured storage"

type requiredMediaResultTransferKey struct{}

func (s *OpenAIGatewayService) MediaResultTransferEnabled(ctx context.Context, apiKey *APIKey) bool {
	if s == nil || s.settingService == nil || apiKey == nil || apiKey.GroupID == nil || *apiKey.GroupID <= 0 {
		return false
	}
	settings := s.settingService.getGatewayForwardingSettingsCached(ctx)
	return settings.mediaResultTransferEnabled && slices.Contains(settings.mediaResultTransferGroupIDs, *apiKey.GroupID)
}

func WithRequiredMediaResultTransfer(ctx context.Context) context.Context {
	return context.WithValue(ctx, requiredMediaResultTransferKey{}, true)
}

func requiredMediaResultTransfer(ctx context.Context) bool {
	required, _ := ctx.Value(requiredMediaResultTransferKey{}).(bool)
	return required
}

func (s *OpenAIGatewayService) transferSyncImages(c *gin.Context) bool {
	ctx := c.Request.Context()
	return !IsAsyncImageTaskExecution(ctx) && s.MediaResultTransferEnabled(ctx, getAPIKeyFromContext(c))
}

func (s *OpenAIGatewayService) mediaResultUploader() *ImageResultUploader {
	if s == nil || s.imageResponseUploader == nil {
		return nil
	}
	if dynamic, ok := s.imageResponseUploader.storage.(*dynamicImageStorage); ok {
		uploader, _ := dynamic.settingService.resolve()
		return uploader
	}
	return s.imageResponseUploader
}

// WriteGeneratedImageResponse is shared by the OpenAI-compatible response paths.
// Callers measure usage from the original payload, even if storage fails.
func (s *OpenAIGatewayService) WriteGeneratedImageResponse(c *gin.Context, status int, contentType string, body []byte) {
	if s.transferSyncImages(c) {
		ctx := c.Request.Context()
		rewritten, err := s.mediaResultUploader().transferImageResult(ctx, "image-api_"+uuid.NewString(), body)
		c.Writer.Header().Del("Content-Length")
		if err != nil {
			logger.FromContext(ctx).Warn("media_result_transfer.image_failed", zap.Error(err))
			writeGrokMediaErrorResponse(c, http.StatusBadGateway, "api_error", mediaResultTransferMessage, "media_result_transfer_failed")
			return
		}
		body = rewritten
	}
	c.Data(status, contentType, body)
}

func (u *ImageResultUploader) transferImageResult(ctx context.Context, id string, body []byte) ([]byte, error) {
	if u == nil || u.storage == nil {
		return nil, errors.New("media result storage is unavailable")
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("parse generated images: %w", err)
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(response["data"], &items); err != nil {
		return nil, fmt.Errorf("parse generated image items: %w", err)
	}
	if len(items) == 0 {
		return body, nil
	}
	for i, item := range items {
		var source string
		_ = json.Unmarshal(item["b64_json"], &source)
		if source == "" {
			_ = json.Unmarshal(item["url"], &source)
		}
		target, err := u.storeGeneratedImage(ctx, id, i, source)
		if err != nil {
			return nil, fmt.Errorf("save generated image %d: %w", i+1, err)
		}
		item["url"], _ = json.Marshal(target)
		delete(item, "b64_json")
	}
	response["data"], _ = json.Marshal(items)
	return json.Marshal(response)
}

func (u *ImageResultUploader) storeGeneratedImage(ctx context.Context, id string, index int, source string) (string, error) {
	if u == nil || u.storage == nil {
		return "", errors.New("media result storage is unavailable")
	}
	ctx, release := httputil.WithRequestBodyMemoryScope(ctx)
	defer release()
	source = strings.TrimSpace(source)
	var data []byte
	var err error
	switch {
	case strings.HasPrefix(strings.ToLower(source), "data:"):
		data, _, err = u.decodeImageDataURL(source)
	case strings.Contains(source, "://"):
		if err = validateMediaDownloadURL(source); err == nil {
			data, _, err = u.download(ctx, source)
			var requestErr *url.Error
			if errors.As(err, &requestErr) {
				err = fmt.Errorf("download generated image: %w", requestErr.Err)
			}
		}
	default:
		data, err = decodeMediaBase64(ctx, source, u.maxDownloadBytes)
	}
	if err != nil {
		return "", err
	}
	contentType := detectedImageContentType(data)
	if contentType == "" {
		return "", errors.New("generated image has an unsupported format")
	}
	return u.storage.Save(ctx, u.buildKey(id, index, contentType), contentType, data)
}

func validateMediaDownloadURL(rawURL string) error {
	target, err := url.Parse(rawURL)
	if err != nil || target == nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" ||
		target.User != nil || isBlockedImageDownloadHost(target.Hostname()) {
		return errors.New("invalid upstream media download URL")
	}
	return nil
}

func decodeMediaBase64(ctx context.Context, source string, limit int64) ([]byte, error) {
	source = strings.TrimSpace(source)
	encoding := base64.StdEncoding
	if !strings.HasSuffix(source, "=") {
		encoding = base64.RawStdEncoding
	}
	if source == "" || int64(encoding.DecodedLen(len(source))) > limit {
		return nil, errors.New("generated media base64 is empty or exceeds the storage limit")
	}
	data, err := httputil.ReadLimitedBodyWithBudget(ctx, base64.NewDecoder(encoding, strings.NewReader(source)), int64(encoding.DecodedLen(len(source))), limit)
	if err != nil {
		return nil, fmt.Errorf("decode generated media base64: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("invalid generated media base64")
	}
	return data, nil
}

func (s *OpenAIGatewayService) transferImageStreamEvent(c *gin.Context, body []byte) ([]byte, error) {
	source := firstNonEmpty(gjson.GetBytes(body, "b64_json").String(), gjson.GetBytes(body, "url").String())
	if source == "" {
		return body, nil
	}
	target, err := s.mediaResultUploader().storeGeneratedImage(c.Request.Context(), "image-stream_"+uuid.NewString(), 0, source)
	if err != nil {
		logger.FromContext(c.Request.Context()).Warn("media_result_transfer.image_stream_failed", zap.Error(err))
		return nil, err
	}
	body, err = sjson.SetBytes(body, "url", target)
	if err != nil {
		return nil, err
	}
	return sjson.DeleteBytes(body, "b64_json")
}

type geminiImageTransferKey struct{}

type geminiImageTransfer struct {
	uploader *ImageResultUploader
	id       string
	index    int
}

func (s *OpenAIGatewayService) EnableNativeGeminiImageTransfer(c *gin.Context) {
	if s.MediaResultTransferEnabled(c.Request.Context(), getAPIKeyFromContext(c)) {
		transfer := &geminiImageTransfer{uploader: s.mediaResultUploader(), id: "gemini_" + uuid.NewString()}
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), geminiImageTransferKey{}, transfer))
	}
}

func transferNativeGeminiImages(c *gin.Context, body []byte) ([]byte, error) {
	ctx := c.Request.Context()
	transfer, _ := ctx.Value(geminiImageTransferKey{}).(*geminiImageTransfer)
	if transfer == nil {
		return body, nil
	}
	for i, candidate := range gjson.GetBytes(body, "candidates").Array() {
		for j, part := range candidate.Get("content.parts").Array() {
			for _, field := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
				media := part.Get(field)
				mimeType := firstNonEmpty(media.Get("mimeType").String(), media.Get("mime_type").String())
				if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
					continue
				}
				source := firstNonEmpty(media.Get("data").String(), media.Get("fileUri").String(), media.Get("file_uri").String())
				target, err := transfer.uploader.storeGeneratedImage(ctx, transfer.id, transfer.index, source)
				if err != nil {
					logger.FromContext(ctx).Warn("media_result_transfer.gemini_image_failed", zap.Error(err))
					return nil, err
				}
				transfer.index++
				path := fmt.Sprintf("candidates.%d.content.parts.%d.", i, j)
				body, err = sjson.DeleteBytes(body, path+field)
				if err == nil {
					body, err = sjson.SetBytes(body, path+"fileData", map[string]string{"mimeType": mimeType, "fileUri": target})
				}
				if err != nil {
					return nil, err
				}
				break
			}
		}
	}
	return body, nil
}

func writeNativeGeminiImageResponse(c *gin.Context, status int, contentType string, body []byte) {
	body, err := transferNativeGeminiImages(c, body)
	if err != nil {
		c.Writer.Header().Del("Content-Length")
		c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{
			"code": http.StatusBadGateway, "status": "UNAVAILABLE", "message": mediaResultTransferMessage,
		}})
		return
	}
	if transfer, _ := c.Request.Context().Value(geminiImageTransferKey{}).(*geminiImageTransfer); transfer != nil {
		c.Writer.Header().Del("Content-Length")
	}
	c.Data(status, contentType, body)
}

type responsesImageTransfer struct {
	ctx      context.Context
	uploader *ImageResultUploader
	id       string
	links    map[[32]byte]string
}

func (s *OpenAIGatewayService) newResponsesImageTransfer(c *gin.Context) *responsesImageTransfer {
	if !s.transferSyncImages(c) {
		return nil
	}
	return &responsesImageTransfer{
		ctx: c.Request.Context(), uploader: s.mediaResultUploader(), id: "response_" + uuid.NewString(),
		links: make(map[[32]byte]string),
	}
}

func (t *responsesImageTransfer) rewrite(body []byte) ([]byte, error) {
	if t == nil {
		return body, nil
	}
	if gjson.GetBytes(body, "type").String() == "response.image_generation_call.partial_image" {
		return sjson.DeleteBytes(body, "partial_image_b64")
	}

	var paths []string
	for _, path := range []string{"output", "response.output"} {
		for i, item := range gjson.GetBytes(body, path).Array() {
			if item.Get("type").String() == "image_generation_call" {
				paths = append(paths, fmt.Sprintf("%s.%d", path, i))
			}
		}
	}
	if gjson.GetBytes(body, "item.type").String() == "image_generation_call" {
		paths = append(paths, "item")
	}
	for _, path := range paths {
		source := firstNonEmpty(gjson.GetBytes(body, path+".result").String(), gjson.GetBytes(body, path+".url").String())
		if source == "" {
			continue
		}
		digest := sha256.Sum256([]byte(source))
		link := t.links[digest]
		if link == "" {
			var err error
			link, err = t.uploader.storeGeneratedImage(t.ctx, t.id, len(t.links), source)
			if err != nil {
				logger.FromContext(t.ctx).Warn("media_result_transfer.responses_image_failed", zap.Error(err))
				return nil, err
			}
			t.links[digest] = link
		}
		var err error
		body, err = sjson.SetBytes(body, path+".result", link)
		if err != nil {
			return nil, err
		}
		if gjson.GetBytes(body, path+".url").Exists() {
			body, err = sjson.SetBytes(body, path+".url", link)
			if err != nil {
				return nil, err
			}
		}
	}
	return body, nil
}

func (s *OpenAIGatewayService) prepareResponsesImageTransfer(c *gin.Context, body []byte, isJSON bool) ([]byte, error) {
	transfer := s.newResponsesImageTransfer(c)
	if transfer == nil {
		return body, nil
	}
	if isJSON {
		return transfer.rewrite(body)
	}
	lines := strings.Split(string(body), "\n")
	for i, line := range lines {
		if payload, ok := extractOpenAISSEDataLine(line); ok && gjson.Valid(payload) {
			rewritten, err := transfer.rewrite([]byte(payload))
			if err != nil {
				return nil, err
			}
			lines[i] = "data: " + string(rewritten)
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}
