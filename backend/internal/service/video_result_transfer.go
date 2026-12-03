package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	generatedVideoLimit     = 256 << 20
	videoTransferCaptureKey = "media_result_transfer_content"
)

type generatedVideoSlot struct {
	urlPath     string
	base64Paths []string
	source      string
}

func generatedVideoSlots(body []byte) []generatedVideoSlot {
	var slots []generatedVideoSlot
	add := func(container, field string) {
		if container != "" {
			container += "."
		}
		urlPath := container + field
		var base64Paths []string
		source := ""
		for _, name := range []string{"b64_json", "video_base64", "video_b64", "base64"} {
			path := container + name
			if raw := gjson.GetBytes(body, path).String(); raw != "" {
				source = firstNonEmpty(source, raw)
				base64Paths = append(base64Paths, path)
			}
		}
		source = firstNonEmpty(source, gjson.GetBytes(body, urlPath).String())
		if source != "" {
			slots = append(slots, generatedVideoSlot{urlPath, base64Paths, source})
		}
	}
	rootField := "url"
	if !gjson.GetBytes(body, rootField).Exists() && gjson.GetBytes(body, "video_url").Exists() {
		rootField = "video_url"
	}
	add("", rootField)
	if rootField == "url" {
		if raw := gjson.GetBytes(body, "video_url").String(); raw != "" {
			slots = append(slots, generatedVideoSlot{urlPath: "video_url", source: raw})
		}
	}
	add("video", "url")
	add("content", "video_url")
	add("output", "video_url")
	add("output.results", "video_url")
	add("metadata", "video_url")
	for _, path := range []string{"data", "output", "output.results", "data.task_result.videos", "videos"} {
		if items := gjson.GetBytes(body, path); items.IsArray() {
			for i := range items.Array() {
				itemPath := fmt.Sprintf("%s.%d", path, i)
				field := "url"
				if gjson.GetBytes(body, itemPath+".video_url").Exists() {
					field = "video_url"
				}
				add(itemPath, field)
			}
		}
	}
	return slots
}

func (s *OpenAIGatewayService) transferVideoResult(c *gin.Context, account *Account, endpoint GrokMediaEndpoint, body []byte, taskID string) ([]byte, string, error) {
	ctx := c.Request.Context()
	apiKey := getAPIKeyFromContext(c)
	if !s.MediaResultTransferEnabled(ctx, apiKey) || !gjson.ValidBytes(body) {
		return body, "", nil
	}
	status := firstNonEmpty(gjson.GetBytes(body, "status").String(), gjson.GetBytes(body, "output.task_status").String(), gjson.GetBytes(body, "data.task_status").String())
	switch strings.ToLower(status) {
	case "", "done", "completed", "succeed", "succeeded", "success":
	default:
		return body, "", nil
	}
	slots := generatedVideoSlots(body)
	contentOnly := endpoint.IsVideoAPIPassthrough() || endpoint.VideoProvider() == PlatformSora || endpoint == GrokMediaEndpointVideoStatus
	if len(slots) == 0 && contentOnly && status != "" && taskID != "" {
		slots = []generatedVideoSlot{{urlPath: "url"}}
		if endpoint == GrokMediaEndpointVideoStatus {
			slots[0].urlPath = "video.url"
		}
	}
	if len(slots) == 0 {
		return body, "", nil
	}
	uploader := s.mediaResultUploader()
	if uploader == nil || uploader.storage == nil {
		return nil, "", errors.New("media result storage is unavailable")
	}
	linksBySource := make(map[string]string, len(slots))
	primaryURL := ""
	for _, slot := range slots {
		target := linksBySource[slot.source]
		if target == "" {
			fetch := func(ctx context.Context) ([]byte, string, error) {
				if contentOnly && (slot.source == "" || isVideoAPIContentEndpoint(slot.source) ||
					isVideoAPIPassthroughContentLink(slot.source, taskID) || isGrokMediaVideoContentURL(slot.source, taskID)) {
					return s.fetchGeneratedVideoContent(ctx, account, endpoint, taskID)
				}
				return uploader.fetchGeneratedVideo(ctx, slot.source)
			}
			contentID := fmt.Sprintf("%d:%d:%s:%s", apiKey.ID, account.ID, taskID, slot.urlPath)
			if taskID == "" {
				sum := sha256.Sum256([]byte(slot.source))
				contentID = fmt.Sprintf("%s:%x", contentID, sum)
			}
			var err error
			target, err = s.saveGeneratedVideo(ctx, uploader, contentID, fetch)
			if err != nil {
				return nil, "", fmt.Errorf("save generated video %s: %w", slot.urlPath, err)
			}
			linksBySource[slot.source] = target
		}
		primaryURL = firstNonEmpty(primaryURL, target)
		var err error
		body, err = sjson.SetBytes(body, slot.urlPath, target)
		if err != nil {
			return nil, "", err
		}
		for _, field := range slot.base64Paths {
			body, err = sjson.DeleteBytes(body, field)
			if err != nil {
				return nil, "", err
			}
		}
	}
	return body, primaryURL, nil
}

func (s *OpenAIGatewayService) saveGeneratedVideo(ctx context.Context, uploader *ImageResultUploader, contentID string, fetch func(context.Context) ([]byte, string, error)) (string, error) {
	policy, _ := uploader.storage.(ImageStorageCachePolicy)
	namespace := uploader.prefix
	if policy != nil {
		namespace = policy.CacheNamespace()
	}
	key := fmt.Sprintf("generated-video:%x", sha256.Sum256([]byte(namespace+"\x00"+contentID)))
	var cache ImageURLProxyCache
	if s.imageURLProxy != nil && policy != nil {
		cache = s.imageURLProxy.cache
	}
	result, err, _ := s.generatedVideoTransfers.Do(key, func() (any, error) {
		if cache != nil {
			if link, err := cache.Get(ctx, key); err == nil && link != "" && policy.ValidateCachedURL(ctx, link) {
				return link, nil
			}
		}
		ctx, release := httputil.WithRequestBodyMemoryScope(ctx)
		defer release()
		data, contentType, err := fetch(ctx)
		if err != nil {
			return "", err
		}
		mimeType, extension, err := generatedVideoType(data, contentType)
		if err != nil {
			return "", err
		}
		objectKey := fmt.Sprintf("%svideos/%x%s", uploader.prefix, sha256.Sum256([]byte(contentID)), extension)
		link, err := uploader.storage.Save(ctx, objectKey, mimeType, data)
		if err != nil {
			return "", err
		}
		if cache != nil {
			if ttl := policy.CacheTTL(link, 7*24*time.Hour); ttl > 0 {
				if err := cache.Set(ctx, key, link, ttl); err != nil {
					logger.FromContext(ctx).Warn("media_result_transfer.video_cache_failed", zap.Error(err))
				}
			}
		}
		return link, nil
	})
	if err != nil {
		return "", err
	}
	link, ok := result.(string)
	if !ok {
		return "", errors.New("invalid generated video transfer result")
	}
	return link, nil
}

func (u *ImageResultUploader) fetchGeneratedVideo(ctx context.Context, source string) ([]byte, string, error) {
	if strings.HasPrefix(strings.ToLower(source), "data:") {
		header, encoded, ok := strings.Cut(source[len("data:"):], ",")
		mediaType, base64Encoded := strings.CutSuffix(strings.ToLower(header), ";base64")
		if !ok || !base64Encoded || !strings.HasPrefix(mediaType, "video/") {
			return nil, "", errors.New("invalid video data URL")
		}
		data, err := decodeMediaBase64(ctx, encoded, generatedVideoLimit)
		return data, mediaType, err
	}
	if !strings.Contains(source, "://") {
		data, err := decodeMediaBase64(ctx, source, generatedVideoLimit)
		return data, "", err
	}
	if err := validateMediaDownloadURL(source); err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, "", errors.New("invalid upstream video request")
	}
	resp, err := u.httpClient.Do(req)
	if err != nil {
		// The URL can carry a signed token. Keep it out of the response and logs.
		return nil, "", errors.New("upstream video download failed")
	}
	defer func() { _ = resp.Body.Close() }()
	return readGeneratedVideo(ctx, resp)
}

func readGeneratedVideo(ctx context.Context, resp *http.Response) ([]byte, string, error) {
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("upstream video download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > generatedVideoLimit {
		return nil, "", errors.New("generated video exceeds the storage limit")
	}
	data, err := httputil.ReadLimitedBodyWithBudget(ctx, resp.Body, resp.ContentLength, generatedVideoLimit)
	if err != nil {
		return nil, "", fmt.Errorf("read upstream video: %w", err)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func generatedVideoType(data []byte, declared string) (string, string, error) {
	declared, _, _ = mime.ParseMediaType(declared)
	switch {
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		if string(data[8:12]) == "qt  " || declared == "video/quicktime" {
			return "video/quicktime", ".mov", nil
		}
		if brand := string(data[8:12]); brand != "avif" && brand != "avis" && brand != "heic" && brand != "mif1" {
			return "video/mp4", ".mp4", nil
		}
	case len(data) >= 8 && string(data[:4]) == "\x1a\x45\xdf\xa3":
		if declared == "video/x-matroska" {
			return declared, ".mkv", nil
		}
		return "video/webm", ".webm", nil
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "AVI ":
		return "video/x-msvideo", ".avi", nil
	}
	return "", "", errors.New("generated video has an unsupported format")
}

type generatedVideoContent struct {
	data        []byte
	contentType string
}

func (s *OpenAIGatewayService) fetchGeneratedVideoContent(ctx context.Context, account *Account, endpoint GrokMediaEndpoint, taskID string) ([]byte, string, error) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	var content generatedVideoContent
	c.Set(videoTransferCaptureKey, &content)
	var err error
	switch {
	case endpoint.IsVideoAPIPassthrough():
		_, err = s.forwardVideoAPIPassthrough(ctx, c, account, endpoint, taskID, nil, "", true)
	case endpoint.VideoProvider() == PlatformSora:
		_, err = s.ForwardVideoProvider(ctx, c, account, "sora_content", taskID, nil, "")
	case endpoint == GrokMediaEndpointVideoStatus:
		_, err = s.ForwardGrokMedia(ctx, c, account, GrokMediaEndpointVideoContent, taskID, nil, "")
	}
	if err != nil {
		return nil, "", err
	}
	if len(content.data) == 0 {
		return nil, "", errors.New("upstream video content is empty")
	}
	return content.data, content.contentType, nil
}
